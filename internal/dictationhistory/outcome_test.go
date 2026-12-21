// [INPUT] Private synthetic v1 records, damaged files and concurrent callbacks.
// [OUTPUT] Compatibility, retention and identity checks.
// [POS] Optional settlement storage regression tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package dictationhistory

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestOutcomeDoesNotChangeV1OrInvalidateManualSnapshot(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root, Options{})
	testutil.NoError(t, err)
	start := time.Now()
	r := Record{ID: "original", StartedAt: start, CreatedAt: start, EndedAt: start, TranscriptState: TranscriptUnavailable}
	testutil.NoError(t, store.Save(r, &WAV{SampleRate: 16000, Samples: []int16{1, 2}}))
	snapshot, err := store.Get(r.ID)
	testutil.NoError(t, err)
	dir := filepath.Join(root, r.ID)
	path := filepath.Join(dir, outcomeName)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	primary := filepath.Join(dir, "record.json")
	before, err := os.ReadFile(primary)
	testutil.NoError(t, err)
	patch := Outcome{Delivery: DeliveryBlocked, Detail: DetailSelectionChanged}
	if err := store.UpdateOutcome(r.ID, start.Add(time.Nanosecond), patch); !errors.Is(err, ErrOutcomeConflict) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			o := patch
			if i%2 == 0 {
				o = Outcome{Reason: ReasonTextNotRetained}
			}
			if err := store.UpdateOutcome(r.ID, start, o); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	first, err := os.Stat(path)
	testutil.NoError(t, err)
	testutil.NoError(t, store.UpdateOutcome(r.ID, start, patch))
	if err := store.UpdateOutcome(r.ID, start, Outcome{Delivery: DeliveryUnverified}); !errors.Is(err, ErrOutcomeConflict) {
		t.Fatal(err)
	}
	last, err := os.Stat(path)
	testutil.NoError(t, err)
	if !os.SameFile(first, last) || last.Mode().Perm() != 0600 || last.Size() > 1024 {
		t.Fatal(last)
	}
	after, err := os.ReadFile(primary)
	testutil.NoError(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("receipt rewrote v1")
	}
	var legacy struct {
		Version int
		Record  struct {
			ID              string
			StartedAt       time.Time       `json:"started_at"`
			EndedAt         time.Time       `json:"ended_at"`
			CreatedAt       time.Time       `json:"created_at"`
			TranscriptState TranscriptState `json:"transcript_state"`
			AudioSampleRate int             `json:"audio_sample_rate"`
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(after))
	decoder.DisallowUnknownFields()
	testutil.NoError(t, decoder.Decode(&legacy))
	if legacy.Version != 1 || legacy.Record.ID != r.ID || legacy.Record.AudioSampleRate != 16000 {
		t.Fatal(legacy)
	}
	testutil.NoError(t, store.UpdateTranscriptIfCurrent(t.Context(), snapshot, "新版", TranscriptSourceManual, "model", "plugin"))
	reopened, err := Open(root, Options{})
	testutil.NoError(t, err)
	saved, err := reopened.Get(r.ID)
	patch.Reason = ReasonTextNotRetained
	if err != nil || saved.Outcome != patch || saved.Transcript != "新版" {
		t.Fatal(saved, err)
	}
	testutil.NoError(t, reopened.Delete(r.ID))
	if err := reopened.UpdateOutcome(r.ID, start, patch); !errors.Is(err, ErrRecordNotFound) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestOutcomeInvalidFileNeverHidesPrimary(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root, Options{})
	testutil.NoError(t, err)
	start := time.Now().UTC()
	r := Record{ID: "item", StartedAt: start, Transcript: "正文", Outcome: Outcome{Delivery: DeliveryUnverified}}
	testutil.NoError(t, store.Save(r, nil))
	testutil.NoError(t, store.Save(Record{ID: "old", Transcript: "old"}, nil))
	path := filepath.Join(root, r.ID, outcomeName)
	data, err := os.ReadFile(path)
	testutil.NoError(t, err)
	raw := string(data)
	if strings.Contains(raw, r.Transcript) {
		t.Fatal("transcript copied to outcome")
	}
	assertReadable := func() {
		t.Helper()
		rows, _, err := store.ListPage(nil, 30)
		if err != nil || len(rows) != 2 {
			t.Fatal(rows, err)
		}
		for _, row := range rows {
			if row.Outcome != (Outcome{}) || row.Transcript == "" {
				t.Fatal(row)
			}
		}
	}
	for _, bad := range []string{"{", "null", raw + "{}", raw + strings.Repeat(" ", 1024),
		strings.Replace(raw, "\"version\":1", "\"version\":2", 1), strings.Replace(raw, "item", "wrong", 1),
		strings.Replace(raw, start.Format(time.RFC3339Nano), "2001-01-01T00:00:00Z", 1),
		strings.Replace(raw, "sent_unverified", "unknown", 1),
		strings.Replace(raw, "{", `{"reason":"arbitrary",`, 1),
		strings.Replace(raw, "{", `{"version":1,`, 1),
		strings.Replace(raw, "{", `{"detail":"selection_changed",`, 1),
		strings.Replace(raw, "{", `{"reason":null,`, 1),
		strings.Replace(raw, "{", `{"extra":"secret",`, 1)} {
		testutil.NoError(t, os.WriteFile(path, []byte(bad), 0600))
		assertReadable()
		if err := store.UpdateOutcome(r.ID, start, Outcome{Reason: ReasonFailed}); err == nil {
			t.Fatal("overwrote invalid metadata")
		}
	}
	testutil.NoError(t, os.Remove(path))
	assertReadable()
	target := filepath.Join(t.TempDir(), "external")
	testutil.NoError(t, os.WriteFile(target, data, 0600))
	testutil.NoError(t, os.Symlink(target, path))
	assertReadable()
	if err := store.UpdateOutcome(r.ID, start, Outcome{Reason: ReasonFailed}); err == nil {
		t.Fatal("patched symlink")
	}
	testutil.NoError(t, store.Delete(r.ID))
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, data) {
		t.Fatal(err)
	}
}

func TestOptionalOutcomeFailureAndRetention(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root, Options{MaxEntries: 1, MaxAudioBytes: 1})
	testutil.NoError(t, err)
	r := Record{ID: "first", StartedAt: time.Now().Add(-time.Second), Outcome: Outcome{Reason: ReasonInterrupted}}
	testutil.NoError(t, store.Save(r, &WAV{SampleRate: 8000, Samples: []int16{1}}))
	got, err := store.Get(r.ID)
	if err != nil || got.HasAudio() || got.Outcome != r.Outcome {
		t.Fatal(got, err)
	}
	if err := store.Save(Record{ID: "second", Transcript: "保留", Outcome: Outcome{Reason: "invalid"}}, nil); !errors.Is(err, ErrOutcomeNotSaved) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, r.ID, outcomeName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	got, err = store.Get("second")
	if err != nil || got.Transcript != "保留" || got.Outcome != (Outcome{}) {
		t.Fatal(got, err)
	}
}

func TestOnlyAcceptedObservationClearsIMEWarning(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	testutil.NoError(t, err)
	for _, manual := range []bool{false, true} {
		id, err := NewID()
		testutil.NoError(t, err)
		o := Outcome{Delivery: DeliveryIMEUnobserved}
		r := Record{ID: id, StartedAt: time.Now(), Outcome: o}
		testutil.NoError(t, s.Save(r, nil))
		if manual {
			testutil.NoError(t, s.UpdateTranscript(id, "手动", TranscriptSourceManual))
		}
		err = s.UpdateTranscript(id, "观察", TranscriptSourceObservedEditor)
		if manual != errors.Is(err, ErrTranscriptConflict) || !manual && err != nil {
			t.Fatal(err)
		}
		testutil.NoError(t, s.UpdateOutcome(id, r.StartedAt, o))
		testutil.NoError(t, s.UpdateTranscript(id, "换稿", TranscriptSourceManual))
		got, err := s.Get(id)
		if err != nil || (got.Outcome == o) != manual {
			t.Fatal(got, err)
		}
	}
}

func TestPageDoesNotProbeNextBodyOrOutcome(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, Options{})
	testutil.NoError(t, err)
	start := time.Now()
	for i, id := range []string{"one", "two"} {
		testutil.NoError(t, s.Save(Record{ID: id, StartedAt: start.Add(-time.Duration(i) * time.Second), Outcome: Outcome{Reason: ReasonFailed}}, nil))
	}
	testutil.NoError(t, os.WriteFile(filepath.Join(root, "two", "record.json"), []byte("invalid"), 0600))
	rows, next, err := s.ListPage(nil, 1)
	if err != nil || len(rows) != 1 || next == nil || rows[0].Outcome.Reason != ReasonFailed {
		t.Fatal(rows, next, err)
	}
	if _, _, err = s.ListPage(next, 1); err == nil {
		t.Fatal("primary error hidden")
	}
}
