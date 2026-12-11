package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/audiosession"
)

const pcmWAVHeaderSize = 44

var errInterruptedRecordingNotExportable = errors.New("interrupted recording is not exportable")

type interruptedRecordingSnapshot struct {
	sampleRate int
	samples    []int16
}

func hasRetainedInterruptedRecording(recording *audiosession.ReceiverPCM) bool {
	return recording != nil && recording.Status == audiosession.PCMHistoryComplete && len(recording.Samples) > 0
}

// snapshotInterruptedRecording is called on the MyGo owner thread, where the
// shell replaces or clears the retained recording. The export worker owns this
// copy, so replacing the shell's recording can safely release its samples.
func snapshotInterruptedRecording(recording *audiosession.ReceiverPCM) (*interruptedRecordingSnapshot, bool) {
	if !hasRetainedInterruptedRecording(recording) {
		return nil, false
	}
	return &interruptedRecordingSnapshot{
		sampleRate: recording.SampleRate,
		samples:    append([]int16(nil), recording.Samples...),
	}, true
}

func (s *shell) saveInterruptedRecording(parent *mygo.Window) {
	if s == nil || s.closing || s.interruptedRecordingSavePending {
		return
	}
	retained := s.interruptedRecording
	snapshot, ok := snapshotInterruptedRecording(retained)
	if !ok {
		return
	}
	s.interruptedRecordingSavePending = true
	s.updateTrayMenu()

	go func() {
		defer clear(snapshot.samples)
		saved, err := exportInterruptedRecording(snapshot, func() (string, error) {
			return mygo.Dialog.Save(interruptedRecordingSaveOptions(parent))
		}, writePCM16WAVFile)

		mygo.RunOnMain(func() {
			if s.closing {
				s.interruptedRecordingSavePending = false
				return
			}
			hasRecording := s.finishInterruptedRecordingSave(retained, saved)
			if err != nil && hasRecording && !s.closing {
				go mygo.Dialog.Error("无法存储录音", "所选文件未写入。菜单栏若仍有中断录音，可重试保存。")
			}
		})
	}()
}

func (s *shell) finishInterruptedRecordingSave(recording *audiosession.ReceiverPCM, saved bool) bool {
	if saved && s.interruptedRecording == recording {
		s.replaceInterruptedRecording(nil)
	}
	s.interruptedRecordingSavePending = false
	s.invalidateDeviceView()
	return hasRetainedInterruptedRecording(s.interruptedRecording)
}

func interruptedRecordingSaveOptions(parent *mygo.Window) mygo.SaveDialogOptions {
	defaultPath := "MiMac 上次中断录音.wav"
	if documents, err := mygo.App.Path(mygo.PathDocuments); err == nil && documents != "" {
		defaultPath = filepath.Join(documents, defaultPath)
	}
	return mygo.SaveDialogOptions{
		Parent:            parent,
		Title:             "存储上次中断的录音",
		DefaultPath:       defaultPath,
		ButtonLabel:       "存储录音",
		NameFieldLabel:    "文件名：",
		Filters:           []mygo.FileFilter{{Name: "PCM WAV 音频", Extensions: []string{"wav"}}},
		CreateDirectories: true,
	}
}

func exportInterruptedRecording(
	snapshot *interruptedRecordingSnapshot,
	choose func() (string, error),
	write func(string, [pcmWAVHeaderSize]byte, []int16) error,
) (bool, error) {
	if snapshot == nil || len(snapshot.samples) == 0 || choose == nil || write == nil {
		return false, errInterruptedRecordingNotExportable
	}
	header, err := pcm16WAVHeader(snapshot.sampleRate, uint64(len(snapshot.samples)))
	if err != nil {
		return false, err
	}
	path, err := choose()
	if err != nil {
		return false, err
	}
	if path == "" {
		return false, nil
	}
	if !strings.EqualFold(filepath.Ext(path), ".wav") {
		return false, errors.New("choose a .wav destination for PCM audio")
	}
	if err := write(path, header, snapshot.samples); err != nil {
		return false, err
	}
	return true, nil
}

func pcm16WAVHeader(sampleRate int, sampleCount uint64) ([pcmWAVHeaderSize]byte, error) {
	var header [pcmWAVHeaderSize]byte
	if sampleRate <= 0 || uint64(sampleRate) > uint64(^uint32(0))/2 {
		return header, fmt.Errorf("PCM WAV sample rate %d is invalid", sampleRate)
	}
	const maxDataBytes = uint64(^uint32(0)) - 36
	if sampleCount == 0 || sampleCount > maxDataBytes/2 {
		return header, errors.New("PCM WAV sample count is empty or too large")
	}
	dataBytes := uint32(sampleCount * 2)
	byteRate := uint32(uint64(sampleRate) * 2)

	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], dataBytes+36)
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1) // WAVE_FORMAT_PCM
	binary.LittleEndian.PutUint16(header[22:24], 1) // mono
	binary.LittleEndian.PutUint32(header[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(header[28:32], byteRate)
	binary.LittleEndian.PutUint16(header[32:34], 2)  // block align
	binary.LittleEndian.PutUint16(header[34:36], 16) // signed 16-bit samples
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], dataBytes)
	return header, nil
}

func writePCM16WAVFile(path string, header [pcmWAVHeaderSize]byte, samples []int16) error {
	if path == "" {
		return errors.New("PCM WAV destination is empty")
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".mimac-interrupted-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary PCM WAV: %w", err)
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set temporary PCM WAV permissions: %w", err)
	}
	if err := writePCM16WAV(temporary, header, samples); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write PCM WAV: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync PCM WAV: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close PCM WAV: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace selected PCM WAV: %w", err)
	}
	removeTemporary = false
	return nil
}

func writePCM16WAV(writer io.Writer, header [pcmWAVHeaderSize]byte, samples []int16) error {
	if err := writeAll(writer, header[:]); err != nil {
		return err
	}
	const chunkSamples = 32 * 1024
	buffer := make([]byte, chunkSamples*2)
	for len(samples) > 0 {
		count := min(len(samples), chunkSamples)
		chunk := samples[:count]
		for index, sample := range chunk {
			binary.LittleEndian.PutUint16(buffer[index*2:index*2+2], uint16(sample))
		}
		if err := writeAll(writer, buffer[:count*2]); err != nil {
			return err
		}
		samples = samples[count:]
	}
	return nil
}
