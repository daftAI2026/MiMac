// [INPUT] History records and local files.
// [OUTPUT] v1 metadata and revision-safe optional outcomes.
// [POS] Dictation history store.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	switch source {
	case TranscriptSourceFallback, TranscriptSourceEditorCommit, TranscriptSourceObservedEditor:
		return previous == "" || previous == TranscriptSourceEditorCommit || previous == TranscriptSourceObservedEditor
	default:
		return true
	}
}

// Revision identifies a snapshot without exposing the history directory to
// callers. Store writes replace files atomically. Keep both identities so an
// equal-length recording or a same-text edit cannot inherit a pending job.
type Revision struct{ metadata, audio os.FileInfo }

func sameFileVersion(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (v Revision) Matches(other Revision) bool {
	return sameFileVersion(v.metadata, other.metadata) && sameFileVersion(v.audio, other.audio)
}

// Record is keyed by a persistent ID allocated for one accepted press. A
// record's ID remains the join key for its transcript and optional WAV.
type Record struct {
	Outcome              Outcome          `json:"-"`
	Revision             Revision         `json:"-"`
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
	AudioBytes           int64            `json:"-"` // Non-persisted size of the validated regular file, including the header.
	AudioIncomplete      bool             `json:"-"`
}

func (r Record) sameOriginal(other Record) bool {
	if !r.Revision.Matches(other.Revision) {
		return false
	}
	r.Revision, other.Revision = Revision{}, Revision{}
	r.Outcome, other.Outcome = Outcome{}, Outcome{}
	return r == other
}

func (r Record) HasAudio() bool { return r.AudioBytes != 0 }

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
	if (original != nil && !record.sameOriginal(*original)) || !source.CanReplace(record.TranscriptSource) {
		return ErrTranscriptConflict
	}
	record.Transcript = text
	record.TranscriptState = TranscriptAvailable
	record.TranscriptSource = source
	record.TranscriptRecognizer = recognizer
	record.TranscriptPluginID = pluginID
	dir := filepath.Join(s.root, id)
	if err := writeRecordAtomic(ctx, dir, record); err != nil {
		return err
	}
	// Only an accepted editor observation can resolve a pending IME warning.
	// Keep an independent reason, and never revive the warning on a later edit.
	if record.Outcome.Delivery == DeliveryIMEUnobserved && record.editorConfirmed() {
		record.Outcome.Delivery = ""
		if err := writeOutcome(dir, record); err != nil {
			return ErrOutcomeNotSaved
		}
	}
	return nil
}

func (r Record) editorConfirmed() bool {
	return r.TranscriptSource == TranscriptSourceEditorCommit || r.TranscriptSource == TranscriptSourceObservedEditor
}

func (s *Store) readRecordLocked(id string) (Record, error) {
	r, err := s.readPrimaryLocked(id)
	if err == nil {
		r.Outcome, _ = readOutcome(filepath.Join(s.root, id), r)
	}
	return r, err
}

func (s *Store) readPrimaryLocked(id string) (Record, error) {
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
	record.Revision.metadata = info
	audioInfo, audioErr := os.Lstat(filepath.Join(dir, "audio.wav"))
	if errors.Is(audioErr, os.ErrNotExist) {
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
		record.Revision.audio = audioInfo
		record.AudioBytes = audioInfo.Size()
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
	return true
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

func encodeRecord(record Record) ([]byte, error) {
	data, err := json.MarshalIndent(recordFile{Version: storeVersion, Record: record}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("dictationhistory: encode record: %w", err)
	}
	if len(data) >= maxRecordBytes {
		return nil, ErrInvalidRecord
	}
	return append(data, '\n'), nil
}

func writeRecordExclusive(dir string, record Record) error {
	data, err := encodeRecord(record)
	if err != nil {
		return err
	}
	return writeFileExclusive(filepath.Join(dir, "record.json"), data)
}

func writeRecordAtomic(ctx context.Context, dir string, record Record) error {
	if _, err := normalizeRecord(record, record.CreatedAt); err != nil {
		return err
	}
	data, err := encodeRecord(record)
	if err != nil {
		return err
	}
	if err := writeAtomicFile(ctx, filepath.Join(dir, "record.json"), data); err != nil {
		return fmt.Errorf("dictationhistory: update record metadata: %w", err)
	}
	return nil
}
