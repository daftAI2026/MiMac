package dictationhistory

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSavePersistsPrivateRecordAndWAVAcrossOpen(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := mustNewID(t)
	started := time.Date(2026, 11, 30, 2, 3, 4, 0, time.UTC)
	wantSamples := []int16{1, -2, 32767, -32768}
	if err := store.Save(Record{
		ID: id, StartedAt: started, EndedAt: started.Add(time.Second),
		ToolID: "apple-speech", ToolName: "Apple Speech",
		Transcript: "测试句子", TranscriptState: TranscriptAvailable,
		TranscriptSource: TranscriptSourceProvider,
	}, &WAV{SampleRate: 16000, Samples: wantSamples}); err != nil {
		t.Fatal(err)
	}

	assertMode(t, root, 0o700)
	assertMode(t, filepath.Join(root, id), 0o700)
	assertMode(t, filepath.Join(root, id, "record.json"), 0o600)
	assertMode(t, filepath.Join(root, id, "audio.wav"), 0o600)

	reopened, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	record, err := reopened.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if record.Transcript != "测试句子" || record.TranscriptState != TranscriptAvailable || record.TranscriptSource != TranscriptSourceProvider {
		t.Fatalf("reopened transcript = %+v", record)
	}
	if record.ToolID != "apple-speech" || record.ToolName != "Apple Speech" || !record.HasAudio || record.AudioSampleRate != 16000 {
		t.Fatalf("reopened metadata = %+v", record)
	}
	if record.AudioIncomplete {
		t.Fatal("complete WAV was marked incomplete")
	}
	data, sampleRate, err := reopened.ReadWAV(id)
	if err != nil {
		t.Fatal(err)
	}
	if sampleRate != 16000 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		t.Fatalf("WAV header/sample rate = %q/%d", data[:12], sampleRate)
	}
	gotSamples := make([]int16, len(wantSamples))
	for index := range gotSamples {
		gotSamples[index] = int16(binary.LittleEndian.Uint16(data[44+index*2 : 46+index*2]))
	}
	if !reflect.DeepEqual(gotSamples, wantSamples) {
		t.Fatalf("WAV samples = %v, want %v", gotSamples, wantSamples)
	}
	path, err := reopened.AudioPath(id)
	if err != nil || path != filepath.Join(root, id, "audio.wav") {
		t.Fatalf("AudioPath = %q, %v", path, err)
	}
}

func TestIncompleteWAVMarkerSurvivesUpdatesAndRetention(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := mustNewID(t)
	if err := store.Save(Record{ID: id, TranscriptState: TranscriptUnavailable}, &WAV{
		SampleRate: 16000,
		Samples:    []int16{14, -28, 56},
		Incomplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, id, incompleteWAVName)
	assertMode(t, marker, 0o600)
	reopened, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	record, err := reopened.Get(id)
	if err != nil || !record.HasAudio || !record.AudioIncomplete {
		t.Fatalf("incomplete audio state after reopen = %+v, %v", record, err)
	}
	if err := reopened.UpdateTranscript(id, "局部输入", TranscriptSourceUserLocal); err != nil {
		t.Fatal(err)
	}
	record, err = reopened.Get(id)
	if err != nil || !record.AudioIncomplete || record.Transcript != "局部输入" {
		t.Fatalf("transcript update erased incomplete audio state: %+v, %v", record, err)
	}
	trimmed, err := Open(root, Options{MaxAudioBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	record, err = trimmed.Get(id)
	if err != nil || record.HasAudio || record.AudioIncomplete {
		t.Fatalf("audio retention trim left stale incomplete state: %+v, %v", record, err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("audio retention trim left marker: %v", err)
	}
}

func TestOpenAudioWAVReturnsOwnedStreamAtBeginning(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := mustNewID(t)
	if err := store.Save(Record{ID: id, TranscriptState: TranscriptUnavailable}, &WAV{
		SampleRate: 16000,
		Samples:    []int16{0, 0, 0, 0},
	}); err != nil {
		t.Fatal(err)
	}

	stream, err := store.OpenAudioWAV(id)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	position, err := stream.Seek(0, io.SeekCurrent)
	if err != nil || position != 0 {
		t.Fatalf("stream position = %d, %v; want beginning", position, err)
	}
	header := make([]byte, 12)
	if _, err := io.ReadFull(stream, header); err != nil {
		t.Fatal(err)
	}
	if string(header[:4]) != "RIFF" || string(header[8:12]) != "WAVE" {
		t.Fatalf("stream header = %q", header)
	}
	if got, want := stream.Name(), filepath.Join(root, id, "audio.wav"); got != want {
		t.Fatalf("stream path = %q, want %q", got, want)
	}
}

func TestTranscriptStatesRemainDistinctWithoutAudio(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "history"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		state TranscriptState
	}{
		{name: "input method result unobserved", state: TranscriptUnobservedInputMethod},
		{name: "no final text", state: TranscriptUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := mustNewID(t)
			if err := store.Save(Record{ID: id, TranscriptState: test.state}, nil); err != nil {
				t.Fatal(err)
			}
			got, err := store.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			if got.TranscriptState != test.state || got.Transcript != "" || got.HasAudio {
				t.Fatalf("state was not retained distinctly: %+v", got)
			}
			if _, _, err := store.ReadWAV(id); !errors.Is(err, ErrAudioNotFound) {
				t.Fatalf("ReadWAV error = %v, want ErrAudioNotFound", err)
			}
		})
	}
}

func TestUpdateTranscriptOnlyUpdatesExistingRecord(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := mustNewID(t)
	if err := store.Save(Record{ID: id, TranscriptState: TranscriptUnobservedInputMethod}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTranscript(id, "回读文本", TranscriptSourceEditorCommit); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Transcript != "回读文本" || got.TranscriptState != TranscriptAvailable || got.TranscriptSource != TranscriptSourceEditorCommit {
		t.Fatalf("updated transcript = %+v", got)
	}
	if err := store.Delete(id); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTranscript(id, "迟到回执", TranscriptSourceUserLocal); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("update after deletion = %v, want ErrRecordNotFound", err)
	}
	if _, err := os.Stat(filepath.Join(root, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted record was revived: stat error %v", err)
	}
}

func TestObservedEditorSourceDoesNotMasqueradeAsProviderFinal(t *testing.T) {
	if !TranscriptSourceObservedEditor.CanReplace("") ||
		TranscriptSourceObservedEditor.CanReplace(TranscriptSourceProvider) ||
		!TranscriptSourceProvider.CanReplace(TranscriptSourceObservedEditor) {
		t.Fatal("observed editor text must remain distinct from provider finals and allow a later provider final to replace it")
	}
}

func TestMaximumTranscriptFitsMetadataReadLimit(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := mustNewID(t)
	// JSON escapes ampersands as six-byte sequences; this expands beyond the
	// old 64 KiB file cap while staying within the documented text limit.
	transcript := strings.Repeat("&", maxTranscriptBytes/6)
	if len(transcript) > maxTranscriptBytes {
		t.Fatal("test transcript exceeded the public transcript limit")
	}
	if err := store.Save(Record{ID: id, Transcript: transcript, TranscriptState: TranscriptAvailable}, nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, id, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= 64<<10 || info.Size() > maxRecordBytes {
		t.Fatalf("encoded metadata size = %d; expected (64 KiB, %d]", info.Size(), maxRecordBytes)
	}
	reopened, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Transcript != transcript {
		t.Fatalf("reopened transcript length = %d, want %d", len(got.Transcript), len(transcript))
	}
}

func TestRetentionDeletesOldRowsAndTrimsAudioFirst(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	ids := []string{mustNewID(t), mustNewID(t), mustNewID(t)}
	for index, id := range ids {
		started := base.Add(time.Duration(index) * time.Minute)
		if err := store.Save(Record{ID: id, StartedAt: started, EndedAt: started.Add(time.Second), Transcript: "文字", TranscriptState: TranscriptAvailable}, &WAV{SampleRate: 16000, Samples: []int16{int16(index + 1)}}); err != nil {
			t.Fatal(err)
		}
	}

	// Opening with a policy applies it to existing records. The oldest row is
	// removed by MaxEntries; then the next oldest WAV is trimmed to the byte cap.
	trimmed, err := Open(root, Options{MaxEntries: 2, MaxAudioBytes: wavHeaderBytes + 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := trimmed.Get(ids[0]); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("oldest row survived MaxEntries: %v", err)
	}
	oldestKept, err := trimmed.Get(ids[1])
	if err != nil {
		t.Fatal(err)
	}
	if oldestKept.Transcript != "文字" || oldestKept.HasAudio {
		t.Fatalf("audio cap should retain transcript and remove oldest WAV: %+v", oldestKept)
	}
	newest, err := trimmed.Get(ids[2])
	if err != nil {
		t.Fatal(err)
	}
	if !newest.HasAudio {
		t.Fatalf("newest WAV should remain within cap: %+v", newest)
	}
	if _, err := trimmed.AudioPath(ids[1]); !errors.Is(err, ErrAudioNotFound) {
		t.Fatalf("trimmed audio path error = %v", err)
	}
}

func TestOpenCleansOnlyIncompleteStagingDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := mustNewID(t)
	if err := store.Save(Record{ID: id, TranscriptState: TranscriptUnavailable}, nil); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, ".pending-old")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "audio.wav"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleStageAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(root, ".pending-live")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	staleMetadata := filepath.Join(root, ".record-"+id+"-crash.tmp")
	if err := os.WriteFile(staleMetadata, []byte("partial metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleMetadata, old, old); err != nil {
		t.Fatal(err)
	}
	store, err = Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging directory remains: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("live staging directory was removed: %v", err)
	}
	if _, err := os.Stat(staleMetadata); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale metadata temp remains: %v", err)
	}
	if records, err := store.List(); err != nil || len(records) != 1 {
		t.Fatalf("records after staging cleanup = %v, %v", records, err)
	}
}

func TestRejectsInvalidIDsAndOversizedPCM(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "history"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(Record{ID: "../outside", TranscriptState: TranscriptUnavailable}, nil); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("path traversal ID error = %v", err)
	}
	if err := store.Save(Record{ID: mustNewID(t), TranscriptState: TranscriptUnavailable}, &WAV{SampleRate: 0, Samples: []int16{1}}); !errors.Is(err, ErrInvalidWAV) {
		t.Fatalf("invalid sample rate error = %v", err)
	}
	if err := store.Save(Record{ID: mustNewID(t), TranscriptState: TranscriptUnavailable}, &WAV{SampleRate: 16000, Samples: make([]int16, MaxSamples+1)}); !errors.Is(err, ErrInvalidWAV) {
		t.Fatalf("oversized PCM error = %v", err)
	}
}

func TestNewIDProducesUniqueSafeIDs(t *testing.T) {
	one := mustNewID(t)
	two := mustNewID(t)
	if one == two || !validID(one) || len(one) != 36 {
		t.Fatalf("IDs are not unique UUID-style values: %q %q", one, two)
	}
}

func mustNewID(t *testing.T) string {
	t.Helper()
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != want {
		t.Fatalf("mode for %s = %#o, want %#o", path, mode, want)
	}
}

func TestManualProtectsAgainstLateFinal(t *testing.T) {
	s, err := Open(t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Save(Record{ID: "manual", ToolName: "原工具"}, &WAV{SampleRate: 8000, Samples: []int16{1, 2}, Incomplete: true}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"第一次", "第二次"} {
		if err = s.UpdateTranscriptWithPlugin("manual", text, TranscriptSourceManual, "模型", "localasr/model"); err != nil {
			t.Fatal(err)
		}
	}
	for _, source := range []TranscriptSource{TranscriptSourceProvider, TranscriptSourceIMECapture, TranscriptSourceFallback, TranscriptSourceObservedEditor} {
		if err = s.UpdateTranscript("manual", "迟到", source); err == nil {
			t.Errorf("silent skip/overwrite %s", source)
		}
	}
	r, err := s.Get("manual")
	if err != nil || r.Transcript != "第二次" || r.TranscriptPluginID != "localasr/model" || r.ToolName != "原工具" || !r.AudioIncomplete || !r.HasAudio {
		t.Fatalf("%+v %v", r, err)
	}
}
