package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"mimac.local/mimac/internal/audiosession"
)

func TestHasRetainedInterruptedRecordingOnlyCompleteNonempty(t *testing.T) {
	tests := []struct {
		name      string
		recording *audiosession.ReceiverPCM
		want      bool
	}{
		{name: "nil"},
		{
			name: "complete",
			recording: &audiosession.ReceiverPCM{
				Status: audiosession.PCMHistoryComplete, Samples: []int16{1},
			},
			want: true,
		},
		{
			name: "empty",
			recording: &audiosession.ReceiverPCM{
				Status: audiosession.PCMHistoryComplete,
			},
		},
		{
			name: "overflow",
			recording: &audiosession.ReceiverPCM{
				Status: audiosession.PCMHistoryOverflow, Samples: []int16{1},
			},
		},
		{
			name: "source incomplete",
			recording: &audiosession.ReceiverPCM{
				Status: audiosession.PCMHistorySourceIncomplete, Samples: []int16{1},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := hasRetainedInterruptedRecording(test.recording); got != test.want {
				t.Fatalf("hasRetainedInterruptedRecording() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestSnapshotInterruptedRecordingOwnsSamples(t *testing.T) {
	recording := &audiosession.ReceiverPCM{
		SampleRate: 16000, Status: audiosession.PCMHistoryComplete, Samples: []int16{11, -12},
	}
	snapshot, ok := snapshotInterruptedRecording(recording)
	if !ok {
		t.Fatal("complete recording was not exportable")
	}
	recording.Samples[0] = 99
	if snapshot.sampleRate != 16000 || !reflect.DeepEqual(snapshot.samples, []int16{11, -12}) {
		t.Fatalf("snapshot changed with source: rate=%d samples=%v", snapshot.sampleRate, snapshot.samples)
	}
}

func TestPCM16WAVHeaderDescribesMonoLittleEndianPCM(t *testing.T) {
	header, err := pcm16WAVHeader(16000, 3)
	if err != nil {
		t.Fatal(err)
	}
	if string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" || string(header[12:16]) != "fmt " || string(header[36:40]) != "data" {
		t.Fatalf("WAV chunk identifiers are invalid: %q %q %q %q", header[0:4], header[8:12], header[12:16], header[36:40])
	}
	checks := []struct {
		name string
		got  uint32
		want uint32
	}{
		{"RIFF size", binary.LittleEndian.Uint32(header[4:8]), 42},
		{"format size", binary.LittleEndian.Uint32(header[16:20]), 16},
		{"sample rate", binary.LittleEndian.Uint32(header[24:28]), 16000},
		{"byte rate", binary.LittleEndian.Uint32(header[28:32]), 32000},
		{"data size", binary.LittleEndian.Uint32(header[40:44]), 6},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("%s = %d, want %d", check.name, check.got, check.want)
		}
	}
	if format := binary.LittleEndian.Uint16(header[20:22]); format != 1 {
		t.Errorf("format = %d, want PCM format 1", format)
	}
	if channels := binary.LittleEndian.Uint16(header[22:24]); channels != 1 {
		t.Errorf("channels = %d, want mono", channels)
	}
	if align := binary.LittleEndian.Uint16(header[32:34]); align != 2 {
		t.Errorf("block align = %d, want 2", align)
	}
	if bits := binary.LittleEndian.Uint16(header[34:36]); bits != 16 {
		t.Errorf("sample bits = %d, want 16", bits)
	}
}

func TestPCM16WAVHeaderRejectsInvalidFormatSizes(t *testing.T) {
	for _, rate := range []int{0, -1} {
		if _, err := pcm16WAVHeader(rate, 1); err == nil {
			t.Errorf("sample rate %d was accepted", rate)
		}
	}
	tooManySamples := (uint64(^uint32(0))-36)/2 + 1
	if _, err := pcm16WAVHeader(16000, tooManySamples); err == nil {
		t.Fatal("sample count too large for RIFF was accepted")
	}
}

func TestWritePCM16WAVEncodesSignedSamplesLittleEndian(t *testing.T) {
	header, err := pcm16WAVHeader(16000, 3)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := writePCM16WAV(&output, header, []int16{-1, 0, 0x1234}); err != nil {
		t.Fatal(err)
	}
	data := output.Bytes()
	if !bytes.Equal(data[:pcmWAVHeaderSize], header[:]) {
		t.Fatal("writer changed the WAV header")
	}
	wantSamples := []byte{0xff, 0xff, 0x00, 0x00, 0x34, 0x12}
	if !bytes.Equal(data[pcmWAVHeaderSize:], wantSamples) {
		t.Fatalf("sample bytes = %x, want %x", data[pcmWAVHeaderSize:], wantSamples)
	}
}

func TestWritePCM16WAVFileUsesPrivateAtomicTemporary(t *testing.T) {
	header, err := pcm16WAVHeader(16000, 2)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	path := filepath.Join(directory, "interrupted.wav")
	if err := writePCM16WAVFile(path, header, []int16{7, -8}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != pcmWAVHeaderSize+4 || !bytes.Equal(data[:pcmWAVHeaderSize], header[:]) {
		t.Fatalf("written WAV length/header = %d/%x", len(data), data[:min(len(data), pcmWAVHeaderSize)])
	}
	if !bytes.Equal(data[pcmWAVHeaderSize:], []byte{7, 0, 0xf8, 0xff}) {
		t.Fatalf("written sample bytes = %x", data[pcmWAVHeaderSize:])
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("WAV mode = %o, want 600", got)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "interrupted.wav" {
		t.Fatalf("temporary file was not removed: %v", entries)
	}
}

func TestExportInterruptedRecordingCancellationAndFailureKeepRetryPossible(t *testing.T) {
	snapshot := &interruptedRecordingSnapshot{sampleRate: 16000, samples: []int16{1, 2}}
	writeCalls := 0
	write := func(string, [pcmWAVHeaderSize]byte, []int16) error {
		writeCalls++
		return nil
	}

	saved, err := exportInterruptedRecording(snapshot, func() (string, error) { return "", nil }, write)
	if err != nil || saved || writeCalls != 0 {
		t.Fatalf("cancel result = saved:%t err:%v writes:%d", saved, err, writeCalls)
	}
	for _, path := range []string{"/tmp/recording", "/tmp/recording.mp3"} {
		saved, err = exportInterruptedRecording(snapshot, func() (string, error) { return path, nil }, write)
		if err == nil || saved || writeCalls != 0 {
			t.Fatalf("unconfirmed WAV extension %q: saved:%t err:%v writes:%d", path, saved, err, writeCalls)
		}
	}
	writeErr := errors.New("disk write failed")
	saved, err = exportInterruptedRecording(snapshot, func() (string, error) { return "/tmp/recording.wav", nil }, func(string, [pcmWAVHeaderSize]byte, []int16) error {
		return writeErr
	})
	if saved || !errors.Is(err, writeErr) {
		t.Fatalf("write failure result = saved:%t err:%v", saved, err)
	}
	if writeCalls != 0 {
		t.Fatalf("failed writes invoked success writer %d times", writeCalls)
	}
	chooseErr := errors.New("save panel failed")
	saved, err = exportInterruptedRecording(snapshot, func() (string, error) { return "", chooseErr }, write)
	if saved || !errors.Is(err, chooseErr) || writeCalls != 0 {
		t.Fatalf("save panel failure result = saved:%t err:%v writes:%d", saved, err, writeCalls)
	}

	var chosen string
	saved, err = exportInterruptedRecording(snapshot, func() (string, error) { return "/tmp/recording.WAV", nil }, func(path string, header [pcmWAVHeaderSize]byte, samples []int16) error {
		chosen = path
		if binary.LittleEndian.Uint32(header[24:28]) != 16000 || !reflect.DeepEqual(samples, snapshot.samples) {
			t.Errorf("writer got header rate/samples = %d/%v", binary.LittleEndian.Uint32(header[24:28]), samples)
		}
		return nil
	})
	if err != nil || !saved || chosen != "/tmp/recording.WAV" {
		t.Fatalf("success result = saved:%t path:%q err:%v", saved, chosen, err)
	}
	chooseCalled := false
	if saved, err := exportInterruptedRecording(
		&interruptedRecordingSnapshot{sampleRate: 0, samples: []int16{1}},
		func() (string, error) {
			chooseCalled = true
			return "/tmp/unused.wav", nil
		},
		write,
	); saved || err == nil || chooseCalled {
		t.Fatalf("invalid PCM opened save panel: saved:%t err:%v chooseCalled:%t", saved, err, chooseCalled)
	}
}

func TestFinishInterruptedRecordingSaveOnlyClearsMatchingSuccess(t *testing.T) {
	old := &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, Samples: []int16{3, 4}}
	s := &shell{interruptedRecording: old, interruptedRecordingSavePending: true}
	if retained := s.finishInterruptedRecordingSave(old, false); !retained {
		t.Fatal("cancel or failure dropped the retryable recording")
	}
	if s.interruptedRecording != old || s.interruptedRecordingSavePending || !reflect.DeepEqual(old.Samples, []int16{3, 4}) {
		t.Fatalf("failed save changed retained recording: state=%+v samples=%v", s.interruptedRecording, old.Samples)
	}

	s.interruptedRecordingSavePending = true
	if retained := s.finishInterruptedRecordingSave(old, true); retained {
		t.Fatal("successful save retained the exported recording")
	}
	if s.interruptedRecording != nil || s.interruptedRecordingSavePending || len(old.Samples) != 0 {
		t.Fatalf("successful save did not release matching recording: ptr=%p pending=%t samples=%v", s.interruptedRecording, s.interruptedRecordingSavePending, old.Samples)
	}

	newer := &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, Samples: []int16{9}}
	s.interruptedRecording = newer
	s.interruptedRecordingSavePending = true
	if retained := s.finishInterruptedRecordingSave(old, true); !retained {
		t.Fatal("stale save cleared the newer retained recording")
	}
	if s.interruptedRecording != newer || !reflect.DeepEqual(newer.Samples, []int16{9}) {
		t.Fatalf("new recording changed after stale save: ptr=%p samples=%v", s.interruptedRecording, newer.Samples)
	}
}
