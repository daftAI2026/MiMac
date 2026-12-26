// [INPUT] Isolated dictation history stores and queued press completions.
// [OUTPUT] Primary storage failure reporting, recovery, and queue continuation.
// [POS] Host history storage error regression.
package main

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/dictationhistory"
)

func TestHistoryStorageFailureDoesNotLeavePartialRecordAndQueueContinues(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}

	originalID, err := dictationhistory.NewID()
	if err != nil {
		t.Fatal(err)
	}
	originalOutcome := dictationhistory.Outcome{
		Reason: dictationhistory.ReasonInterrupted, Delivery: dictationhistory.DeliveryUnverified,
	}
	originalSamples := []int16{17, -31, 59}
	if err := store.Save(dictationhistory.Record{
		ID: originalID, StartedAt: time.Now().UTC().Add(-time.Second),
		Transcript: "已有记录", TranscriptState: dictationhistory.TranscriptAvailable,
		TranscriptSource: dictationhistory.TranscriptSourceProvider, Outcome: originalOutcome,
	}, &dictationhistory.WAV{SampleRate: 16000, Samples: originalSamples, Incomplete: true}); err != nil {
		t.Fatal(err)
	}

	s := &shell{}
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(apply func()) { apply() }
	s.preferencesState.value = defaultHostPreferences()

	failedPress := queueHistoryStorageTestPress(t, s, "本次应失败")
	if historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("failed record was not enqueued")
	}

	// Make Store.Save fail deterministically after enqueue and before execution.
	movedRoot := root + ".moved"
	if err := os.Rename(root, movedRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, []byte("regular file blocks store root"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(root); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("replacement store root is not a regular file: info=%v err=%v", info, err)
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	if s.historyError != "听写记录未能保存更改" {
		t.Fatalf("primary save failure notification = %q", s.historyError)
	}
	if historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("failed job remained queued")
	}

	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(movedRoot, root); err != nil {
		t.Fatal(err)
	}
	reopened, err := dictationhistory.Open(root, dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.List()
	if err != nil || len(rows) != 1 || rows[0].ID != originalID {
		t.Fatalf("rows after failed save = %+v, %v; want only original record", rows, err)
	}
	assertHistoryStorageTestRecord(t, reopened, originalID, "已有记录", originalOutcome, originalSamples, true)
	if _, err := reopened.Get(failedPress.id); !errors.Is(err, dictationhistory.ErrRecordNotFound) {
		t.Fatalf("failed record lookup = %v, want ErrRecordNotFound", err)
	}
	if _, err := os.Stat(filepath.Join(root, failedPress.id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed record directory remains: %v", err)
	}
	for _, entry := range mustReadHistoryStorageTestDir(t, root) {
		if strings.HasPrefix(entry.Name(), ".pending-") || strings.HasPrefix(entry.Name(), ".record-") {
			t.Fatalf("failed save left staging attachment %q", entry.Name())
		}
	}

	// The same queue and store must accept and persist a later successful save.
	successPress := queueHistoryStorageTestPress(t, s, "后续写入成功")
	if historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("queue did not accept the successful control after the failed save")
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	if historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("successful control remained queued")
	}

	reopened, err = dictationhistory.Open(root, dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rows, err = reopened.List()
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows after successful control = %+v, %v; want original and successful press", rows, err)
	}
	assertHistoryStorageTestRecord(t, reopened, originalID, "已有记录", originalOutcome, originalSamples, true)
	assertHistoryStorageTestRecord(t, reopened, successPress.id, "后续写入成功",
		dictationhistory.Outcome{Reason: dictationhistory.ReasonFailed, Delivery: dictationhistory.DeliveryBlocked},
		[]int16{101, -203, 307}, false)
	if _, err := reopened.Get(failedPress.id); !errors.Is(err, dictationhistory.ErrRecordNotFound) {
		t.Fatalf("failed record appeared after later success: %v", err)
	}
}

func queueHistoryStorageTestPress(t *testing.T, s *shell, text string) *historyPress {
	t.Helper()
	id, err := dictationhistory.NewID()
	if err != nil {
		t.Fatal(err)
	}
	press := &historyPress{
		id: id, start: time.Now().UTC(), text: true, audio: true,
		textEpoch: s.historyTextEpoch, audioEpoch: s.historyAudioEpoch,
		pendingFinal: dictationFinal{text: text, source: dictationhistory.TranscriptSourceProvider},
		pendingOutcome: dictationhistory.Outcome{
			Reason: dictationhistory.ReasonFailed, Delivery: dictationhistory.DeliveryBlocked,
		},
	}
	samples := []int16{101, -203, 307}
	s.storeHistoryCompletion(press, audiosession.Completion{
		Recording: &audiosession.ReceiverPCM{
			SampleRate: 16000, Status: audiosession.PCMHistoryComplete, Samples: samples,
		},
	})
	if !press.saved {
		t.Fatal("completed press was not accepted by history storage")
	}
	return press
}

func assertHistoryStorageTestRecord(
	t *testing.T,
	store *dictationhistory.Store,
	id, transcript string,
	outcome dictationhistory.Outcome,
	samples []int16,
	incomplete bool,
) {
	t.Helper()
	record, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if record.Transcript != transcript || record.Outcome != outcome || !record.HasAudio() || record.AudioIncomplete != incomplete {
		t.Fatalf("stored record = %+v", record)
	}
	wav, rate, err := store.ReadWAV(id)
	if err != nil || rate != 16000 || len(wav) != pcmWAVHeaderSize+2*len(samples) {
		t.Fatalf("stored WAV len=%d rate=%d err=%v", len(wav), rate, err)
	}
	for i, want := range samples {
		got := int16(binary.LittleEndian.Uint16(wav[pcmWAVHeaderSize+2*i:]))
		if got != want {
			t.Fatalf("WAV sample %d = %d, want %d", i, got, want)
		}
	}
}

func mustReadHistoryStorageTestDir(t *testing.T, path string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}
