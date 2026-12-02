// Package dictationhistory stores one private, durable record per accepted
// dictation press. It performs file I/O only from its caller; callers should
// invoke writes away from audio callbacks and other real-time paths.
package dictationhistory

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxPCMBytes matches the receiver's bounded 16 MiB PCM history.
	MaxPCMBytes = 16 << 20
	// MaxSamples is the largest mono int16 session the store accepts.
	MaxSamples         = MaxPCMBytes / 2
	maxTranscriptBytes = 1 << 20
	// JSON may expand a transcript to six bytes per character when escaping.
	maxRecordBytes    = 6*maxTranscriptBytes + (64 << 10)
	maxSourceBytes    = 256
	wavHeaderBytes    = 44
	storeVersion      = 1
	staleStageAge     = 24 * time.Hour
	incompleteWAVName = "audio.incomplete"
)

var (
	ErrInvalidRecord  = errors.New("dictationhistory: invalid record")
	ErrRecordExists   = errors.New("dictationhistory: record already exists")
	ErrRecordNotFound = errors.New("dictationhistory: record not found")
	ErrAudioNotFound  = errors.New("dictationhistory: audio not found")
	ErrInvalidWAV     = errors.New("dictationhistory: invalid WAV")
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

// CanReplace keeps a late editor observation from replacing a transcript
// obtained from a provider or local re-transcription. The editor can confirm
// a shorter prefix; editor observations may refine only another observation.
func (source TranscriptSource) CanReplace(previous TranscriptSource) bool {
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
	AudioSampleRate      int              `json:"audio_sample_rate,omitempty"`
	HasAudio             bool             `json:"-"`
	AudioIncomplete      bool             `json:"-"`
}

// WAV describes the source PCM for one completed session. The store writes a
// standard mono, signed 16-bit PCM WAV file. A nil *WAV means audio is omitted.
type WAV struct {
	SampleRate int
	Samples    []int16
	Incomplete bool
}

// Options controls opt-in retention. Zero values keep records and audio until
// the user deletes them. Age and entry limits remove whole oldest records;
// MaxAudioBytes removes old WAV attachments while retaining their text rows.
type Options struct {
	MaxAge        time.Duration
	MaxEntries    int
	MaxAudioBytes int64
}

type Store struct {
	root         string
	opts         Options
	mu           sync.Mutex
	indexNames   []string
	indexModTime time.Time
}

type recordFile struct {
	Version int    `json:"version"`
	Record  Record `json:"record"`
}

// NewID returns a random UUIDv4 suitable for allocating when a physical press
// is accepted. Keep the value with that press through asynchronous completion.
func NewID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("dictationhistory: generate record ID: %w", err)
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(id[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

// Open creates or opens a store at root and enforces private directory modes.
// It cleans only root-level staging files older than a day, repairs the small
// filename ordering index, then applies the supplied retention policy.
func Open(root string, opts Options) (*Store, error) {
	if strings.TrimSpace(root) == "" || opts.MaxAge < 0 || opts.MaxEntries < 0 || opts.MaxAudioBytes < 0 {
		return nil, fmt.Errorf("dictationhistory: invalid store options or root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("dictationhistory: resolve root: %w", err)
	}
	abs = filepath.Clean(abs)
	if abs == string(filepath.Separator) {
		return nil, fmt.Errorf("dictationhistory: filesystem root cannot be a history store")
	}
	if err := ensurePrivateDirectory(abs); err != nil {
		return nil, fmt.Errorf("dictationhistory: prepare store: %w", err)
	}
	s := &Store{root: abs, opts: opts}
	if err := s.cleanupStagingLocked(); err != nil {
		return nil, err
	}
	if err := s.ensureIndexLocked(); err != nil {
		return nil, err
	}
	if err := s.applyRetentionLocked(time.Now()); err != nil {
		return nil, err
	}
	return s, nil
}

// Save atomically creates a record directory containing metadata and, when
// supplied, its WAV. The ID must have been allocated for this accepted press.
func (s *Store) Save(record Record, wav *WAV) error {
	if s == nil {
		return errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRootLocked(); err != nil {
		return err
	}
	now := time.Now().UTC()
	record, err := normalizeRecord(record, now)
	if err != nil {
		return err
	}
	var header [wavHeaderBytes]byte
	if wav != nil {
		header, err = wavHeader(wav.SampleRate, len(wav.Samples))
		if err != nil {
			return err
		}
		record.AudioSampleRate = wav.SampleRate
		record.HasAudio = true
		record.AudioIncomplete = wav.Incomplete
	} else {
		record.AudioSampleRate = 0
		record.HasAudio = false
		record.AudioIncomplete = false
	}

	finalDir := filepath.Join(s.root, record.ID)
	if _, err := os.Lstat(finalDir); err == nil {
		return ErrRecordExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("dictationhistory: inspect record destination: %w", err)
	}
	stageDir, err := os.MkdirTemp(s.root, ".pending-*")
	if err != nil {
		return fmt.Errorf("dictationhistory: create staging directory: %w", err)
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stageDir)
		}
	}()
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return fmt.Errorf("dictationhistory: protect staging directory: %w", err)
	}
	if err := writeRecordExclusive(stageDir, record); err != nil {
		return err
	}
	if wav != nil {
		if err := writeWAVExclusive(stageDir, header, wav.Samples); err != nil {
			return err
		}
		if wav.Incomplete {
			if err := writeFileExclusive(filepath.Join(stageDir, incompleteWAVName), nil); err != nil {
				return fmt.Errorf("dictationhistory: mark incomplete WAV: %w", err)
			}
		}
	}
	if err := syncDirectory(stageDir); err != nil {
		return fmt.Errorf("dictationhistory: sync staged record: %w", err)
	}
	if err := os.Rename(stageDir, finalDir); err != nil {
		if _, statErr := os.Lstat(finalDir); statErr == nil {
			return ErrRecordExists
		}
		return fmt.Errorf("dictationhistory: commit record: %w", err)
	}
	keepStage = true
	if err := syncDirectory(s.root); err != nil {
		return fmt.Errorf("dictationhistory: sync store after record commit: %w", err)
	}
	if err := createIndexKey(filepath.Join(s.root, historyIndexDirectory), record.StartedAt, record.ID, true); err != nil {
		return fmt.Errorf("dictationhistory: record saved but index update failed: %w", err)
	}
	s.invalidateIndexNames()
	if err := s.applyRetentionLocked(now); err != nil {
		return fmt.Errorf("dictationhistory: record saved but retention failed: %w", err)
	}
	return nil
}

func (s *Store) List() ([]Record, error) {
	if s == nil {
		return nil, errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked()
}

func (s *Store) Get(id string) (Record, error) {
	if s == nil {
		return Record{}, errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readRecordLocked(id)
}

// ReadWAV returns a validated WAV byte slice and its sample rate. It is meant
// for background playback/transcription work, not an audio callback.
func (s *Store) ReadWAV(id string) (data []byte, sampleRate int, err error) {
	if s == nil {
		return nil, 0, errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.readRecordLocked(id); err != nil {
		return nil, 0, err
	}
	path := filepath.Join(s.root, id, "audio.wav")
	f, info, err := openPrivateRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, ErrAudioNotFound
	}
	if err != nil {
		return nil, 0, fmt.Errorf("dictationhistory: open WAV: %w", err)
	}
	defer f.Close()
	if info.Size() < wavHeaderBytes || info.Size() > MaxPCMBytes+wavHeaderBytes {
		return nil, 0, ErrInvalidWAV
	}
	data, err = io.ReadAll(io.LimitReader(f, MaxPCMBytes+wavHeaderBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("dictationhistory: read WAV: %w", err)
	}
	if int64(len(data)) != info.Size() {
		return nil, 0, ErrInvalidWAV
	}
	sampleRate, err = validateWAV(data)
	if err != nil {
		return nil, 0, err
	}
	return data, sampleRate, nil
}

// AudioPath returns the private WAV path for use by a controlled local
// playback component. It returns ErrAudioNotFound when the row has no audio.
func (s *Store) AudioPath(id string) (string, error) {
	if s == nil {
		return "", errors.New("dictationhistory: nil store")
	}
	f, err := s.OpenAudioWAV(id)
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("dictationhistory: close WAV: %w", err)
	}
	return path, nil
}

// OpenAudioWAV opens one record's private, validated PCM WAV and returns the
// file handle at its beginning. The caller owns the handle; a streaming audio
// player can close it when playback stops. Keeping the handle open also makes
// deletion safe while a player is retiring on the same private record.
func (s *Store) OpenAudioWAV(id string) (*os.File, error) {
	if s == nil {
		return nil, errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.readRecordLocked(id)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(s.root, id, "audio.wav")
	f, info, err := openPrivateRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrAudioNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("dictationhistory: open WAV stream: %w", err)
	}
	closeOnError := true
	defer func() {
		if closeOnError {
			_ = f.Close()
		}
	}()
	if info.Size() < wavHeaderBytes || info.Size() > MaxPCMBytes+wavHeaderBytes {
		return nil, ErrInvalidWAV
	}
	var header [wavHeaderBytes]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return nil, ErrInvalidWAV
	}
	rate, err := validateWAVHeader(header[:], info.Size())
	if err != nil || rate != record.AudioSampleRate {
		return nil, ErrInvalidWAV
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("dictationhistory: rewind WAV stream: %w", err)
	}
	closeOnError = false
	return f, nil
}

// UpdateTranscript updates only an existing row. It never creates or revives
// a deleted record, so a delayed local transcription cannot restore a row the
// user removed from history.
func (s *Store) UpdateTranscript(id, text string, source TranscriptSource) error {
	return s.UpdateTranscriptWithRecognizer(id, text, source, "")
}

func (s *Store) UpdateTranscriptWithRecognizer(id, text string, source TranscriptSource, recognizer string) error {
	if s == nil {
		return errors.New("dictationhistory: nil store")
	}
	if strings.TrimSpace(text) == "" || len(text) > maxTranscriptBytes || source == "" || !validSource(source) || !validLabel(recognizer) {
		return fmt.Errorf("%w: transcript or source", ErrInvalidRecord)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.readRecordLocked(id)
	if err != nil {
		return err
	}
	if !source.CanReplace(record.TranscriptSource) {
		return nil
	}
	record.Transcript = text
	record.TranscriptState = TranscriptAvailable
	record.TranscriptSource = source
	record.TranscriptRecognizer = recognizer
	return writeRecordAtomic(filepath.Join(s.root, id), record)
}

// Delete removes a complete record, including its optional audio attachment.
func (s *Store) Delete(id string) error {
	if s == nil {
		return errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validID(id) {
		return fmt.Errorf("%w: ID", ErrInvalidRecord)
	}
	dir := filepath.Join(s.root, id)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return ErrRecordNotFound
	}
	if err != nil {
		return fmt.Errorf("dictationhistory: inspect record for deletion: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("dictationhistory: record path is not a directory")
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("dictationhistory: delete record: %w", err)
	}
	if err := syncDirectory(s.root); err != nil {
		return err
	}
	if err := removeIndexKeysForID(s.root, id); err != nil {
		return err
	}
	s.invalidateIndexNames()
	return nil
}

func (s *Store) applyRetentionLocked(now time.Time) error {
	if s.opts.MaxAge == 0 && s.opts.MaxEntries == 0 && s.opts.MaxAudioBytes == 0 {
		return nil
	}
	records, err := s.listLocked()
	if err != nil {
		return err
	}
	oldestFirst := append([]Record(nil), records...)
	sort.Slice(oldestFirst, func(i, j int) bool {
		if oldestFirst[i].StartedAt.Equal(oldestFirst[j].StartedAt) {
			return oldestFirst[i].ID < oldestFirst[j].ID
		}
		return oldestFirst[i].StartedAt.Before(oldestFirst[j].StartedAt)
	})
	kept := make([]Record, 0, len(oldestFirst))
	cutoff := now.Add(-s.opts.MaxAge)
	removedRecords := false
	for _, record := range oldestFirst {
		if s.opts.MaxAge > 0 && record.StartedAt.Before(cutoff) {
			if err := s.deleteRecordLocked(record); err != nil {
				return err
			}
			removedRecords = true
			continue
		}
		kept = append(kept, record)
	}
	if s.opts.MaxEntries > 0 && len(kept) > s.opts.MaxEntries {
		remove := len(kept) - s.opts.MaxEntries
		for _, record := range kept[:remove] {
			if err := s.deleteRecordLocked(record); err != nil {
				return err
			}
			removedRecords = true
		}
		kept = kept[remove:]
	}
	if s.opts.MaxAudioBytes > 0 {
		var total int64
		for _, record := range kept {
			if !record.HasAudio {
				continue
			}
			info, err := os.Lstat(filepath.Join(s.root, record.ID, "audio.wav"))
			if err != nil {
				return fmt.Errorf("dictationhistory: stat WAV for retention: %w", err)
			}
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return ErrInvalidWAV
			}
			total += info.Size()
		}
		for _, record := range kept {
			if total <= s.opts.MaxAudioBytes {
				break
			}
			if !record.HasAudio {
				continue
			}
			path := filepath.Join(s.root, record.ID, "audio.wav")
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("dictationhistory: inspect WAV for retention: %w", err)
			}
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("dictationhistory: remove expired WAV: %w", err)
			}
			if err := os.Remove(filepath.Join(s.root, record.ID, incompleteWAVName)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("dictationhistory: remove incomplete WAV marker: %w", err)
			}
			total -= info.Size()
			record.AudioSampleRate = 0
			record.HasAudio = false
			record.AudioIncomplete = false
			if err := writeRecordAtomic(filepath.Join(s.root, record.ID), record); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Join(s.root, record.ID)); err != nil {
				return err
			}
		}
	}
	if removedRecords {
		if err := syncDirectory(s.root); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) listLocked() ([]Record, error) {
	if err := s.ensureRootLocked(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("dictationhistory: list store: %w", err)
	}
	records := make([]Record, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".pending-") || !validID(name) {
			continue
		}
		info, err := os.Lstat(filepath.Join(s.root, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("dictationhistory: inspect record directory: %w", err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("dictationhistory: record path %q is not a private directory", name)
		}
		record, err := s.readRecordLocked(name)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].StartedAt.Equal(records[j].StartedAt) {
			return records[i].ID > records[j].ID
		}
		return records[i].StartedAt.After(records[j].StartedAt)
	})
	return records, nil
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

func (s *Store) deleteRecordLocked(record Record) error {
	id := record.ID
	dir := filepath.Join(s.root, id)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dictationhistory: inspect record for retention: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("dictationhistory: invalid record directory during retention")
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("dictationhistory: remove record for retention: %w", err)
	}
	if err := removeIndexKey(s.root, record.StartedAt, id); err != nil {
		return err
	}
	s.invalidateIndexNames()
	return nil
}

func (s *Store) cleanupStagingLocked() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("dictationhistory: scan staging directory: %w", err)
	}
	removed := false
	now := time.Now()
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".pending-") || (strings.HasPrefix(name, ".record-") && strings.HasSuffix(name, ".tmp")) {
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("dictationhistory: inspect staging entry: %w", err)
			}
			if !stale(info.ModTime(), now) {
				continue
			}
			path := filepath.Join(s.root, name)
			if info.Mode()&os.ModeSymlink != 0 {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("dictationhistory: remove stale staging link: %w", err)
				}
			} else if info.IsDir() {
				if err := os.RemoveAll(path); err != nil {
					return fmt.Errorf("dictationhistory: remove stale staging directory: %w", err)
				}
			} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("dictationhistory: remove stale staging file: %w", err)
			}
			removed = true
		}
	}
	if removed {
		return syncDirectory(s.root)
	}
	return nil
}

func stale(modifiedAt, now time.Time) bool {
	return now.Sub(modifiedAt) > staleStageAge
}

func (s *Store) ensureRootLocked() error {
	info, err := os.Lstat(s.root)
	if err != nil {
		return fmt.Errorf("dictationhistory: inspect store root: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("dictationhistory: store root is not a directory")
	}
	if err := os.Chmod(s.root, 0o700); err != nil {
		return fmt.Errorf("dictationhistory: protect store root: %w", err)
	}
	return nil
}

func normalizeRecord(record Record, now time.Time) (Record, error) {
	if !validID(record.ID) || len(record.Transcript) > maxTranscriptBytes || !validLabel(record.ToolID) || !validLabel(record.ToolName) || !validSource(record.TranscriptSource) || !validLabel(record.TranscriptRecognizer) {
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
		if record.Transcript != "" || record.TranscriptSource != "" || record.TranscriptRecognizer != "" {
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

func ensurePrivateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("path is not a directory")
	}
	return os.Chmod(path, 0o700)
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

func writeRecordAtomic(dir string, record Record) error {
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
	if err := writeAtomicFile(filepath.Join(dir, "record.json"), append(data, '\n')); err != nil {
		return fmt.Errorf("dictationhistory: update record metadata: %w", err)
	}
	return nil
}

func writeFileExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("dictationhistory: create private file: %w", err)
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("dictationhistory: set private file mode: %w", err)
	}
	if err := writeAll(f, data); err != nil {
		return fmt.Errorf("dictationhistory: write private file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("dictationhistory: sync private file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("dictationhistory: close private file: %w", err)
	}
	return nil
}

func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	root := filepath.Dir(dir)
	name := filepath.Base(dir)
	temporary, err := os.CreateTemp(root, ".record-"+name+"-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	keep := false
	defer func() {
		_ = temporary.Close()
		if !keep {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return err
	}
	if err := writeAll(temporary, data); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	keep = true
	if err := syncDirectory(dir); err != nil {
		return err
	}
	return syncDirectory(root)
}

func writeWAVExclusive(dir string, header [wavHeaderBytes]byte, samples []int16) error {
	path := filepath.Join(dir, "audio.wav")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("dictationhistory: create WAV: %w", err)
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("dictationhistory: protect WAV: %w", err)
	}
	if err := writeAll(f, header[:]); err != nil {
		return fmt.Errorf("dictationhistory: write WAV header: %w", err)
	}
	const chunkSamples = 32 * 1024
	buffer := make([]byte, chunkSamples*2)
	for len(samples) > 0 {
		count := min(len(samples), chunkSamples)
		for index, sample := range samples[:count] {
			binary.LittleEndian.PutUint16(buffer[index*2:index*2+2], uint16(sample))
		}
		if err := writeAll(f, buffer[:count*2]); err != nil {
			return fmt.Errorf("dictationhistory: write WAV samples: %w", err)
		}
		samples = samples[count:]
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("dictationhistory: sync WAV: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("dictationhistory: close WAV: %w", err)
	}
	return nil
}

func wavHeader(sampleRate, sampleCount int) ([wavHeaderBytes]byte, error) {
	var header [wavHeaderBytes]byte
	if sampleRate <= 0 || uint64(sampleRate) > uint64(^uint32(0))/2 || sampleCount <= 0 || sampleCount > MaxSamples {
		return header, fmt.Errorf("%w: PCM format or length", ErrInvalidWAV)
	}
	dataBytes := uint64(sampleCount) * 2
	if dataBytes > uint64(^uint32(0))-36 {
		return header, fmt.Errorf("%w: WAV is too large", ErrInvalidWAV)
	}
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], uint32(dataBytes+36))
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 1)
	binary.LittleEndian.PutUint32(header[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(header[28:32], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(header[32:34], 2)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], uint32(dataBytes))
	return header, nil
}

func validateWAV(data []byte) (int, error) {
	if len(data) < wavHeaderBytes || len(data) > MaxPCMBytes+wavHeaderBytes {
		return 0, ErrInvalidWAV
	}
	return validateWAVHeader(data[:wavHeaderBytes], int64(len(data)))
}

func validateWAVHeader(header []byte, totalSize int64) (int, error) {
	if len(header) < wavHeaderBytes || totalSize < wavHeaderBytes || totalSize > MaxPCMBytes+wavHeaderBytes ||
		string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" || string(header[12:16]) != "fmt " ||
		binary.LittleEndian.Uint32(header[4:8]) != uint32(totalSize-8) || binary.LittleEndian.Uint32(header[16:20]) != 16 ||
		binary.LittleEndian.Uint16(header[20:22]) != 1 || binary.LittleEndian.Uint16(header[22:24]) != 1 ||
		binary.LittleEndian.Uint16(header[32:34]) != 2 || binary.LittleEndian.Uint16(header[34:36]) != 16 ||
		string(header[36:40]) != "data" || binary.LittleEndian.Uint32(header[40:44]) != uint32(totalSize-wavHeaderBytes) {
		return 0, ErrInvalidWAV
	}
	rate := binary.LittleEndian.Uint32(header[24:28])
	dataBytes := binary.LittleEndian.Uint32(header[40:44])
	if rate == 0 || uint64(rate) > uint64(^uint32(0))/2 || binary.LittleEndian.Uint32(header[28:32]) != rate*2 || dataBytes == 0 || dataBytes%2 != 0 {
		return 0, ErrInvalidWAV
	}
	return int(rate), nil
}

func openPrivateRegular(path string) (*os.File, os.FileInfo, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return nil, nil, errors.New("path is not a regular file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	after, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !os.SameFile(before, after) || !after.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("file changed during open")
	}
	return f, after, nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	return errors.Join(syncErr, closeErr)
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
