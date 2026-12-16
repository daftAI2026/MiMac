package dictationhistory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type TranscriptState string

const (
	TranscriptAvailable             TranscriptState = "available"
	TranscriptUnobservedInputMethod TranscriptState = "unobserved_input_method"
	TranscriptUnavailable           TranscriptState = "unavailable"
)

// TranscriptSource records how the stored final transcript was obtained.
// Provider names may be more specific than the built-in values.
type TranscriptSource string

const (
	TranscriptSourceProvider       TranscriptSource = "provider"
	TranscriptSourceUserLocal      TranscriptSource = "user_local" // legacy automatic or manual Apple transcription
	TranscriptSourceFallback       TranscriptSource = "fallback"
	TranscriptSourceManual         TranscriptSource = "manual"
	TranscriptSourceEditorCommit   TranscriptSource = "editor_commit"
	TranscriptSourceObservedEditor TranscriptSource = "observed_editor"
	TranscriptSourceIMECapture     TranscriptSource = "ime_capture"
)

var ErrTranscriptConflict = errors.New("dictationhistory: transcript superseded")

// CanReplace keeps a late editor observation from replacing a transcript
// obtained from a provider or local re-transcription. The editor can confirm
// a shorter prefix; editor observations may refine only another observation.
func (source TranscriptSource) CanReplace(previous TranscriptSource) bool {
	if previous == TranscriptSourceManual {
		return source == TranscriptSourceManual
	}
	if source == TranscriptSourceFallback {
		return previous == "" || previous == TranscriptSourceEditorCommit || previous == TranscriptSourceObservedEditor
	}
	if source != TranscriptSourceEditorCommit && source != TranscriptSourceObservedEditor {
		return true
	}
	return previous == "" || previous == TranscriptSourceEditorCommit || previous == TranscriptSourceObservedEditor
}

// Record is keyed by a persistent ID allocated for one accepted press. A
// record's ID remains the join key for its transcript and optional WAV.
type Record struct {
	ID                   string           `json:"id"`
	StartedAt            time.Time        `json:"started_at"`
	EndedAt              time.Time        `json:"ended_at"`
	CreatedAt            time.Time        `json:"created_at"`
	ToolID               string           `json:"tool_id,omitempty"`
	ToolName             string           `json:"tool_name,omitempty"`
	Transcript           string           `json:"transcript,omitempty"`
	TranscriptState      TranscriptState  `json:"transcript_state"`
	TranscriptSource     TranscriptSource `json:"transcript_source,omitempty"`
	TranscriptRecognizer string           `json:"transcript_recognizer,omitempty"`
	TranscriptPluginID   string           `json:"transcript_plugin_id,omitempty"`
	AudioSampleRate      int              `json:"audio_sample_rate,omitempty"`
	HasAudio             bool             `json:"-"`
	AudioIncomplete      bool             `json:"-"`
}

type recordFile struct {
	Version int    `json:"version"`
	Record  Record `json:"record"`
}

// UpdateTranscript updates only an existing row. It never creates or revives
// a deleted record, so a delayed local transcription cannot restore a row the
// user removed from history.
func (s *Store) UpdateTranscript(id, text string, source TranscriptSource) error {
	return s.UpdateTranscriptWithRecognizer(id, text, source, "")
}

func (s *Store) UpdateTranscriptWithRecognizer(id, text string, source TranscriptSource, recognizer string) error {
	return s.UpdateTranscriptWithPlugin(id, text, source, recognizer, "")
}

func (s *Store) UpdateTranscriptWithPlugin(id, text string, source TranscriptSource, recognizer, pluginID string) error {
	return s.updateTranscript(context.Background(), nil, id, text, source, recognizer, pluginID)
}

// UpdateTranscriptIfCurrent checks the snapshot under the same lock as the
// atomic update. Cancellation remains effective until the final rename.
func (s *Store) UpdateTranscriptIfCurrent(ctx context.Context, original Record, text string, source TranscriptSource, recognizer, pluginID string) error {
	return s.updateTranscript(ctx, &original, original.ID, text, source, recognizer, pluginID)
}

func (s *Store) updateTranscript(ctx context.Context, original *Record, id, text string, source TranscriptSource, recognizer, pluginID string) error {
	if s == nil {
		return errors.New("dictationhistory: nil store")
	}
	if strings.TrimSpace(text) == "" || len(text) > maxTranscriptBytes || source == "" || !validSource(source) || !validLabel(recognizer) || !validLabel(pluginID) {
		return fmt.Errorf("%w: transcript or source", ErrInvalidRecord)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.readRecordLocked(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if (original != nil && record != *original) || !source.CanReplace(record.TranscriptSource) {
		return ErrTranscriptConflict
	}
	record.Transcript = text
	record.TranscriptState = TranscriptAvailable
	record.TranscriptSource = source
	record.TranscriptRecognizer = recognizer
	record.TranscriptPluginID = pluginID
	return writeRecordAtomic(ctx, filepath.Join(s.root, id), record)
}

func (s *Store) readRecordLocked(id string) (Record, error) {
	if !validID(id) {
		return Record{}, fmt.Errorf("%w: ID", ErrInvalidRecord)
	}
	dir := filepath.Join(s.root, id)
	dirInfo, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, ErrRecordNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("dictationhistory: inspect record: %w", err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return Record{}, fmt.Errorf("dictationhistory: record path is not a directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return Record{}, fmt.Errorf("dictationhistory: protect record directory: %w", err)
	}
	path := filepath.Join(dir, "record.json")
	f, info, err := openPrivateRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, ErrRecordNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("dictationhistory: open record metadata: %w", err)
	}
	defer f.Close()
	if info.Size() <= 0 || info.Size() > maxRecordBytes {
		return Record{}, ErrInvalidRecord
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return Record{}, fmt.Errorf("dictationhistory: read record metadata: %w", err)
	}
	if int64(len(data)) != info.Size() {
		return Record{}, ErrInvalidRecord
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var document recordFile
	if err := decoder.Decode(&document); err != nil {
		return Record{}, fmt.Errorf("dictationhistory: decode record metadata: %w", err)
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || document.Version != storeVersion {
		return Record{}, ErrInvalidRecord
	}
	record, err := normalizeRecord(document.Record, document.Record.CreatedAt)
	if err != nil || record.ID != id {
		return Record{}, ErrInvalidRecord
	}
	audioInfo, audioErr := os.Lstat(filepath.Join(dir, "audio.wav"))
	if errors.Is(audioErr, os.ErrNotExist) {
		record.HasAudio = false
		record.AudioSampleRate = 0
		record.AudioIncomplete = false
	} else if audioErr != nil {
		return Record{}, fmt.Errorf("dictationhistory: inspect record WAV: %w", audioErr)
	} else {
		if !audioInfo.Mode().IsRegular() || audioInfo.Mode()&os.ModeSymlink != 0 || audioInfo.Size() < wavHeaderBytes || audioInfo.Size() > MaxPCMBytes+wavHeaderBytes {
			return Record{}, ErrInvalidWAV
		}
		if record.AudioSampleRate <= 0 {
			return Record{}, ErrInvalidWAV
		}
		markerInfo, markerErr := os.Lstat(filepath.Join(dir, incompleteWAVName))
		if errors.Is(markerErr, os.ErrNotExist) {
			record.AudioIncomplete = false
		} else if markerErr != nil {
			return Record{}, fmt.Errorf("dictationhistory: inspect incomplete WAV marker: %w", markerErr)
		} else {
			if !markerInfo.Mode().IsRegular() || markerInfo.Mode()&os.ModeSymlink != 0 || markerInfo.Size() != 0 {
				return Record{}, ErrInvalidWAV
			}
			record.AudioIncomplete = true
		}
		record.HasAudio = true
	}
	return record, nil
}

func normalizeRecord(record Record, now time.Time) (Record, error) {
	if !validID(record.ID) || len(record.Transcript) > maxTranscriptBytes || !validLabel(record.ToolID) || !validLabel(record.ToolName) || !validSource(record.TranscriptSource) || !validLabel(record.TranscriptRecognizer) || !validLabel(record.TranscriptPluginID) {
		return Record{}, ErrInvalidRecord
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now
	}
	if record.CreatedAt.IsZero() {
		return Record{}, ErrInvalidRecord
	}
	record.CreatedAt = record.CreatedAt.UTC()
	if record.StartedAt.IsZero() {
		record.StartedAt = record.CreatedAt
	}
	if record.EndedAt.IsZero() {
		record.EndedAt = record.CreatedAt
	}
	record.StartedAt = record.StartedAt.UTC()
	record.EndedAt = record.EndedAt.UTC()
	if record.EndedAt.Before(record.StartedAt) {
		return Record{}, ErrInvalidRecord
	}
	if record.TranscriptState == "" {
		if record.Transcript != "" {
			record.TranscriptState = TranscriptAvailable
		} else {
			record.TranscriptState = TranscriptUnavailable
		}
	}
	switch record.TranscriptState {
	case TranscriptAvailable:
		if strings.TrimSpace(record.Transcript) == "" {
			return Record{}, ErrInvalidRecord
		}
	case TranscriptUnobservedInputMethod, TranscriptUnavailable:
		if record.Transcript != "" || record.TranscriptSource != "" || record.TranscriptRecognizer != "" || record.TranscriptPluginID != "" {
			return Record{}, ErrInvalidRecord
		}
	default:
		return Record{}, ErrInvalidRecord
	}
	return record, nil
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return id != "." && id != ".."
}

func validLabel(value string) bool {
	if len(value) > maxSourceBytes {
		return false
	}
	for _, r := range value {
		if r == 0 || r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validSource(source TranscriptSource) bool {
	return len(source) <= maxSourceBytes && validLabel(string(source))
}

func writeRecordExclusive(dir string, record Record) error {
	document := recordFile{Version: storeVersion, Record: record}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("dictationhistory: encode record: %w", err)
	}
	if len(data) > maxRecordBytes {
		return ErrInvalidRecord
	}
	return writeFileExclusive(filepath.Join(dir, "record.json"), append(data, '\n'))
}

func writeRecordAtomic(ctx context.Context, dir string, record Record) error {
	if _, err := normalizeRecord(record, record.CreatedAt); err != nil {
		return err
	}
	document := recordFile{Version: storeVersion, Record: record}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("dictationhistory: encode updated record: %w", err)
	}
	if len(data) > maxRecordBytes {
		return ErrInvalidRecord
	}
	if err := writeAtomicFile(ctx, filepath.Join(dir, "record.json"), append(data, '\n')); err != nil {
		return fmt.Errorf("dictationhistory: update record metadata: %w", err)
	}
	return nil
}
