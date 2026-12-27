package dictationhistory

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestTwentyMinute16kWAVSurvivesReopenAndDelete(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	testutil.NoError(t, err)
	id := mustNewID(t)

	const sampleRate = 16_000
	samples := make([]int16, 20*60*sampleRate)
	for index := range samples {
		samples[index] = int16(index)
	}
	wantDigest := digestPCMSamples(samples)
	testutil.NoError(t, store.Save(Record{ID: id, TranscriptState: TranscriptUnavailable}, &WAV{
		SampleRate: sampleRate,
		Samples:    samples,
	}))
	samples = nil
	runtime.GC()

	reopened, err := Open(root, Options{})
	testutil.NoError(t, err)
	recording, err := reopened.OpenRecording(id)
	testutil.NoError(t, err)
	if recording.AudioSampleRate != sampleRate || recording.AudioBytes != wavHeaderBytes+2*20*60*sampleRate {
		t.Fatalf("reopened 20-minute WAV metadata = rate %d, bytes %d", recording.AudioSampleRate, recording.AudioBytes)
	}
	data, err := recording.ReadWAV()
	testutil.NoError(t, err)
	testutil.NoError(t, recording.File.Close())
	if len(data) != int(recording.AudioBytes) || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		t.Fatalf("reopened WAV header/size = %q/%d", data[:min(len(data), 12)], len(data))
	}
	if got := sha256.Sum256(data[wavHeaderBytes:]); got != wantDigest {
		t.Fatal("reopened 20-minute WAV PCM differs from the saved samples")
	}

	testutil.NoError(t, reopened.Delete(id))
	if _, err := os.Lstat(filepath.Join(root, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted record directory stat error = %v", err)
	}
	reopened, err = Open(root, Options{})
	testutil.NoError(t, err)
	if _, err := reopened.Get(id); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("deleted record after reopen = %v, want ErrRecordNotFound", err)
	}
}

func TestMaximumPCMBytesIsInclusiveAndRejectsOneSampleOver(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	testutil.NoError(t, err)

	const sampleRate = 8_000
	maxID := mustNewID(t)
	samples := make([]int16, MaxSamples)
	testutil.NoError(t, store.Save(Record{ID: maxID, TranscriptState: TranscriptUnavailable}, &WAV{
		SampleRate: sampleRate,
		Samples:    samples,
	}))
	samples = nil
	runtime.GC()

	reopened, err := Open(root, Options{})
	testutil.NoError(t, err)
	record, err := reopened.Get(maxID)
	testutil.NoError(t, err)
	if !record.HasAudio() || record.AudioBytes != MaxPCMBytes+wavHeaderBytes || record.AudioSampleRate != sampleRate {
		t.Fatalf("maximum-size WAV metadata = %+v", record)
	}
	stream, err := reopened.OpenAudioWAV(maxID)
	testutil.NoError(t, err)
	var header [wavHeaderBytes]byte
	_, err = io.ReadFull(stream, header[:])
	testutil.NoError(t, err)
	testutil.NoError(t, stream.Close())
	if got := binary.LittleEndian.Uint32(header[40:44]); got != MaxPCMBytes {
		t.Fatalf("maximum-size WAV data bytes = %d, want %d", got, MaxPCMBytes)
	}

	overID := mustNewID(t)
	tooMany := make([]int16, MaxSamples+1)
	if err := reopened.Save(Record{ID: overID, TranscriptState: TranscriptUnavailable}, &WAV{
		SampleRate: sampleRate,
		Samples:    tooMany,
	}); !errors.Is(err, ErrInvalidWAV) {
		t.Fatalf("PCM one sample over limit error = %v, want ErrInvalidWAV", err)
	}
	if _, err := reopened.Get(overID); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("oversized PCM created a record: %v", err)
	}
}

func TestWAVWriteFailureDoesNotCommitPartialRecord(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	testutil.NoError(t, err)
	id := mustNewID(t)
	wantErr := errors.New("injected WAV write failure")
	writeErr := store.saveWithAudioWriter(Record{ID: id, TranscriptState: TranscriptUnavailable}, &WAV{
		SampleRate: 16_000,
		Samples:    []int16{1, 2, 3, 4},
	}, func(_ string, header [wavHeaderBytes]byte, samples []int16) error {
		return writeWAVContents(&failAfterWriter{remaining: wavHeaderBytes + 1, err: wantErr}, header, samples)
	})
	if !errors.Is(writeErr, wantErr) {
		t.Fatalf("Save write failure = %v, want injected error", writeErr)
	}
	if _, err := store.Get(id); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("failed audio write left a record: %v", err)
	}
	entries, err := os.ReadDir(root)
	testutil.NoError(t, err)
	for _, entry := range entries {
		if entry.Name() == id || strings.HasPrefix(entry.Name(), ".pending-") {
			t.Fatalf("failed audio write left staged entry %q", entry.Name())
		}
	}
}

type failAfterWriter struct {
	remaining int
	err       error
}

func (w *failAfterWriter) Write(data []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, w.err
	}
	if len(data) <= w.remaining {
		w.remaining -= len(data)
		return len(data), nil
	}
	n := w.remaining
	w.remaining = 0
	return n, w.err
}

func digestPCMSamples(samples []int16) [32]byte {
	hasher := sha256.New()
	buffer := make([]byte, 64*1024)
	for start := 0; start < len(samples); {
		count := min(len(samples)-start, len(buffer)/2)
		for index, sample := range samples[start : start+count] {
			binary.LittleEndian.PutUint16(buffer[index*2:index*2+2], uint16(sample))
		}
		_, _ = hasher.Write(buffer[:count*2])
		start += count
	}
	var digest [32]byte
	copy(digest[:], hasher.Sum(nil))
	return digest
}
