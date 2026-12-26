// [INPUT] Stored history rows, their original WAV versions and temporary manual results.
// [OUTPUT] Page-only retention, receipt merge and stale-row protection regressions.
// [POS] History manual retranscription lifecycle.
package main

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
)

func temporaryHistoryFixture(t *testing.T, id string) (*dictationhistory.Store, dictationhistory.Record) {
	t.Helper()
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	original := dictationhistory.Record{
		ID: id, StartedAt: time.Date(2026, 12, 26, 9, 10, 11, 0, time.Local),
		ToolName: "Fixture", Transcript: "已保存原稿", TranscriptSource: dictationhistory.TranscriptSourceProvider,
	}
	if err := store.Save(original, &dictationhistory.WAV{SampleRate: 8000, Samples: []int16{11, 22, 33}}); err != nil {
		t.Fatal(err)
	}
	original, err = store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return store, original
}

func TestManualHistoryPageOnlyCommitCanRepeatAndClearsOnExit(t *testing.T) {
	store, original := temporaryHistoryFixture(t, "page-only")
	s := &shell{page: pageHistory}
	s.historyRows = []historyPanelEntry{historyRow(original)}
	s.historyJobs = newHistoryJobQueue()
	tasks := make(chan func(), 2)
	post := func(fn func()) { tasks <- fn }
	s.audioPost = post

	commit := func(text string) {
		t.Helper()
		job := &manualHistoryJob{
			recordID: original.ID, storeRevision: original.Revision, textEpoch: s.historyTextEpoch,
			ctx: context.Background(), cancel: func() {},
		}
		s.manual = job
		s.recordedWorkers++
		s.commitManualHistory(job, original, recordedProvider{name: "Fixture ASR"}, text, post)
		runHistoryJobForTest(t, s.historyJobs, store)
		runHostTask(t, tasks)
	}

	commit("本页临时稿一")
	row := s.historyRows[0]
	if !row.temporary || row.Text != "本页临时稿一" || row.savedTranscript() != original.Transcript || !row.RecordingAvailable {
		t.Fatalf("temporary row = %+v", row)
	}
	v := ui.NewTester(func(c *ui.Context) {
		historyEntryCard(c, appAppearance(false, 0), nil, historyPanelActions{}, row, false, false)
	}, 720, 180)
	if !v.HasText("仅本页") {
		t.Fatalf("page-only label missing: %v", v.Texts())
	}

	commit("本页临时稿二")
	row = s.historyRows[0]
	if !row.temporary || row.Text != "本页临时稿二" || row.savedTranscript() != original.Transcript {
		t.Fatalf("repeat did not replace only the page draft: %+v", row)
	}
	stored, err := store.Get(original.ID)
	if err != nil || stored.ID != original.ID || stored.Transcript != original.Transcript ||
		!stored.Revision.Matches(original.Revision) || !stored.HasAudio() {
		t.Fatalf("temporary result changed the original row: %+v, %v", stored, err)
	}

	s.closeHistoryPage()
	if len(s.historyRows) != 0 {
		t.Fatal("temporary text survived leaving the history page")
	}
}

func TestTemporaryHistoryReceiptMergeRequiresOriginalVersion(t *testing.T) {
	store, original := temporaryHistoryFixture(t, "receipt")
	current := historyRow(original)
	current.temporary = true
	current.storedText = original.Transcript
	current.Text = "只在页面显示的稿"
	current.manual = true
	current.retranscribedBy = "Fixture ASR（仅本页）"
	current.TranscriptSource = "手动重转写（仅本页）"

	if err := store.UpdateOutcome(original.ID, original.StartedAt, dictationhistory.Outcome{Delivery: dictationhistory.DeliveryAvailable}); err != nil {
		t.Fatal(err)
	}
	receiptRecord, err := store.Get(original.ID)
	if err != nil || !receiptRecord.Revision.Matches(original.Revision) {
		t.Fatalf("receipt changed original version: %+v, %v", receiptRecord, err)
	}
	s := &shell{page: pageHistory}
	s.historyRows = []historyPanelEntry{current}
	s.mergeHistoryRow(historyRow(receiptRecord))
	merged := s.historyRows[0]
	if !merged.temporary || merged.Text != current.Text || merged.savedTranscript() != original.Transcript ||
		merged.outcome.Delivery != dictationhistory.DeliveryAvailable || !merged.manual {
		t.Fatalf("same-version receipt discarded page draft or receipt: %+v", merged)
	}

	if err := store.UpdateTranscript(original.ID, "新的持久稿", dictationhistory.TranscriptSourceManual); err != nil {
		t.Fatal(err)
	}
	changedRecord, err := store.Get(original.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.mergeHistoryRow(historyRow(changedRecord))
	changed := s.historyRows[0]
	if changed.temporary || changed.Text != "新的持久稿" {
		t.Fatalf("page draft survived a real stored version change: %+v", changed)
	}

	other := historyRow(receiptRecord)
	other.ID = "other-row"
	if got := preserveTemporaryHistoryRow(current, other); got.temporary || got.ID != other.ID {
		t.Fatalf("page draft crossed record IDs: %+v", got)
	}
}

func TestManualHistoryCompletionCannotRestoreDeletedRow(t *testing.T) {
	store, original := temporaryHistoryFixture(t, "deleted")
	s := &shell{page: pageHistory}
	s.historyRows = []historyPanelEntry{historyRow(original)}
	s.historyJobs = newHistoryJobQueue()
	tasks := make(chan func(), 1)
	post := func(fn func()) { tasks <- fn }
	job := &manualHistoryJob{
		recordID: original.ID, storeRevision: original.Revision, ctx: context.Background(), cancel: func() {},
	}
	s.manual = job
	s.recordedWorkers = 1
	s.commitManualHistory(job, original, recordedProvider{name: "Fixture ASR"}, "late temporary draft", post)
	runHistoryJobForTest(t, s.historyJobs, store)

	if err := store.Delete(original.ID); err != nil {
		t.Fatal(err)
	}
	s.historyRows = nil // The delete result reached the page before the queued completion.
	runHostTask(t, tasks)
	if len(s.historyRows) != 0 || s.manual != nil || s.recordedWorkers != 0 {
		t.Fatalf("late result restored a deleted row: rows=%+v manual=%v workers=%d", s.historyRows, s.manual, s.recordedWorkers)
	}
}
