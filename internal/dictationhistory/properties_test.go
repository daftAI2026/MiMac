package dictationhistory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestWAVReadersAgreeWithRecord(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	testutil.NoError(t, err)
	if err = s.Save(Record{ID: "voice"}, &WAV{SampleRate: 16000, Samples: []int16{-1, 1}}); err != nil {
		t.Fatal(err)
	}
	for _, rate := range []int{8000, 16000, 44100, 48000} {
		h, err := wavHeader(rate, 2)
		testutil.NoError(t, err)
		if err = os.WriteFile(filepath.Join(s.root, "voice", "audio.wav"), append(h[:], 1, 2, 3, 4), 0600); err != nil {
			t.Fatal(err)
		}
		data, got, readErr := s.ReadWAV("voice")
		file, openErr := s.OpenAudioWAV("voice")
		if file != nil {
			file.Close()
		}
		if rate == 16000 {
			if readErr != nil || openErr != nil || got != rate || len(data) != len(h)+4 {
				t.Fatalf("valid WAV: %d %v %v", got, readErr, openErr)
			}
		} else if !errors.Is(readErr, ErrInvalidWAV) || !errors.Is(openErr, ErrInvalidWAV) || data != nil || got != 0 {
			t.Errorf("metadata=16000, WAV=%d: read=%v open=%v", rate, readErr, openErr)
		}
	}
}

func TestRepairPartialRowsPreservesUnrelatedHistory(t *testing.T) {
	root := t.TempDir()
	seedSyntheticRows(t, root, "row", 3, time.Unix(1700000000, 0), "sample")
	for n := 0; n <= 3; n++ {
		id := string(rune('A' + n))
		testutil.NoError(t, os.Mkdir(filepath.Join(root, id), 0700))
		testutil.NoError(t, os.MkdirAll(filepath.Join(root, historyIndexDirectory), 0700))
		for i := 0; i < n; i++ {
			testutil.NoError(t, createIndexKey(filepath.Join(root, historyIndexDirectory), time.Unix(int64(i), 0), id, false))
		}
	}
	for range 2 {
		s, err := Open(root, Options{})
		testutil.NoError(t, err)
		rows, next, err := s.ListPage(nil, 5)
		if err != nil || next != nil || len(rows) != 3 || rows[0].ID != "row-0000" || rows[1].ID != "row-0001" || rows[2].ID != "row-0002" {
			t.Fatalf("unexpected page: %v, %v, %v", rows, next, err)
		}
		keys, err := os.ReadDir(filepath.Join(root, historyIndexDirectory))
		if err != nil || len(keys) != 3 {
			t.Fatalf("index has %d keys: %v", len(keys), err)
		}
	}
}

func TestPinnedRecordingAndCommitUseTheSameSnapshot(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	testutil.NoError(t, err)
	testutil.NoError(t, s.Save(Record{ID: "voice", Transcript: "first"}, &WAV{SampleRate: 16000, Samples: []int16{1, 2}}))
	original, err := s.Get("voice")
	testutil.NoError(t, err)
	r, err := s.OpenRecording("voice")
	testutil.NoError(t, err)
	defer r.File.Close()
	path := r.File.Name()
	info, err := os.Stat(path)
	testutil.NoError(t, err)
	data, err := os.ReadFile(path)
	testutil.NoError(t, err)
	data[len(data)-1] ^= 1
	testutil.NoError(t, os.WriteFile(path+".tmp", data, 0600))
	testutil.NoError(t, os.Chtimes(path+".tmp", info.ModTime(), info.ModTime()))
	testutil.NoError(t, os.Rename(path+".tmp", path))
	pinned, err := r.ReadWAV()
	testutil.NoError(t, err)
	if pinned[len(pinned)-1] != 0 {
		t.Fatal("open handle followed replacement")
	}
	if err := s.UpdateTranscriptIfCurrent(t.Context(), original, "late", TranscriptSourceManual, "", ""); !errors.Is(err, ErrTranscriptConflict) {
		t.Fatalf("stale commit: %v", err)
	}
	current, err := s.Get("voice")
	testutil.NoError(t, err)
	if current.Transcript != "first" || current.Revision.Matches(original.Revision) {
		t.Fatal("replacement inherited stale job")
	}
	testutil.NoError(t, s.UpdateTranscriptIfCurrent(t.Context(), current, "fresh", TranscriptSourceManual, "", ""))
}

func TestIndexReplacementWithSameTimestampInvalidatesPages(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, Options{})
	testutil.NoError(t, err)
	testutil.NoError(t, s.Save(Record{ID: "a"}, nil))
	path := filepath.Join(root, historyIndexDirectory)
	stamp := time.Unix(1700000000, 0)
	testutil.NoError(t, os.Chtimes(path, stamp, stamp))
	_, _, err = s.ListPage(nil, 10)
	testutil.NoError(t, err)
	testutil.NoError(t, os.Rename(path, filepath.Join(root, ".old")))
	other, err := Open(root, Options{})
	testutil.NoError(t, err)
	testutil.NoError(t, other.Save(Record{ID: "b"}, nil))
	testutil.NoError(t, os.Chtimes(path, stamp, stamp))
	rows, _, err := s.ListPage(nil, 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("stale index: %+v %v", rows, err)
	}
}
