// [INPUT] History records and local files.
// [OUTPUT] Private records, recordings, optional outcomes and recoverable deletion.
// [POS] Dictation history store.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
// Package dictationhistory stores one private, durable record per accepted
// dictation press. It performs file I/O only from its caller; callers should
// invoke writes away from audio callbacks and other real-time paths.
package dictationhistory

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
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
	// MaxPCMBytes bounds a stored mono PCM attachment independently of the
	// live receiver's smaller session buffer.
	MaxPCMBytes = 40 << 20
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
	indexVersion os.FileInfo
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
// It finishes interrupted deletions, cleans stale staging files, repairs the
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
	if err := cleanupStaging(s.root, false); err != nil {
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
	return s.saveWithAudioWriter(record, wav, writeWAVExclusive)
}

func (s *Store) saveWithAudioWriter(record Record, wav *WAV, writeAudio func(string, [wavHeaderBytes]byte, []int16) error) error {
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
		record.AudioBytes = int64(wavHeaderBytes + 2*len(wav.Samples))
		record.AudioIncomplete = wav.Incomplete
	} else {
		record.AudioSampleRate = 0
		record.AudioBytes = 0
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
		if err := writeAudio(stageDir, header, wav.Samples); err != nil {
			return err
		}
		if wav.Incomplete {
			if err := writeFileExclusive(filepath.Join(stageDir, incompleteWAVName), nil); err != nil {
				return fmt.Errorf("dictationhistory: mark incomplete WAV: %w", err)
			}
		}
	}
	var outcomeErr error
	if record.Outcome != (Outcome{}) {
		data, err := encodeOutcome(record)
		path := filepath.Join(stageDir, outcomeName)
		if err == nil {
			err = writeFileExclusive(path, data)
		}
		if err != nil {
			_ = os.Remove(path)
			outcomeErr = ErrOutcomeNotSaved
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
	return outcomeErr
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

// Recording pairs a validated file with the same metadata used to open it.
// The caller owns File and may read it off the serial store worker.
type Recording struct {
	Record
	File *os.File
}

func (s *Store) OpenRecording(id string) (*Recording, error) {
	if s == nil {
		return nil, errors.New("dictationhistory: nil store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, err := s.readRecordLocked(id)
	if err != nil {
		return nil, err
	}
	if !record.HasAudio() {
		return nil, ErrAudioNotFound
	}
	f, info, err := openPrivateRegular(filepath.Join(s.root, id, "audio.wav"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrAudioNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("dictationhistory: open WAV stream: %w", err)
	}
	var header [wavHeaderBytes]byte
	_, readErr := f.ReadAt(header[:], 0)
	if rate, err := validateWAVHeader(header[:], info.Size()); readErr != nil || err != nil ||
		rate != record.AudioSampleRate || !sameFileVersion(info, record.Revision.audio) {
		_ = f.Close()
		return nil, ErrInvalidWAV
	}
	return &Recording{record, f}, nil
}

// ReadWAV checks the bytes again because the file may have changed since open.
// It makes one allocation bounded by MaxPCMBytes plus the WAV header; streaming
// callers can read Recording.File directly to avoid that snapshot allocation.
func (r *Recording) ReadWAV() ([]byte, error) {
	if r.AudioBytes < wavHeaderBytes || r.AudioBytes > MaxPCMBytes+wavHeaderBytes {
		return nil, ErrInvalidWAV
	}
	data := make([]byte, r.AudioBytes)
	if _, err := r.File.ReadAt(data, 0); err != nil {
		return nil, fmt.Errorf("dictationhistory: read WAV: %w", err)
	}
	if info, err := r.File.Stat(); err != nil || !sameFileVersion(info, r.Revision.audio) || info.Size() != r.AudioBytes {
		return nil, ErrInvalidWAV
	}
	if rate, err := validateWAVHeader(data, r.AudioBytes); err != nil || rate != r.AudioSampleRate {
		return nil, ErrInvalidWAV
	}
	return data, nil
}

func (s *Store) ReadWAV(id string) ([]byte, int, error) {
	r, err := s.OpenRecording(id)
	if err != nil {
		return nil, 0, err
	}
	defer r.File.Close()
	data, err := r.ReadWAV()
	if err != nil {
		return nil, 0, err
	}
	return data, r.AudioSampleRate, nil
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
	r, err := s.OpenRecording(id)
	if err != nil {
		return nil, err
	}
	return r.File, nil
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
	if err := s.removeRecordDirectoryLocked(dir); err != nil {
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
	// listLocked is newest first with a stable ID tie-breaker. Both
	// retention limits remove a suffix in that same order.
	keep := len(records)
	cutoff := now.Add(-s.opts.MaxAge)
	for keep > 0 && ((s.opts.MaxEntries > 0 && keep > s.opts.MaxEntries) ||
		(s.opts.MaxAge > 0 && records[keep-1].StartedAt.Before(cutoff))) {
		keep--
		if err := s.deleteRecordLocked(records[keep]); err != nil {
			return err
		}
	}
	if s.opts.MaxAudioBytes > 0 {
		kept := records[:keep]
		var total int64
		for _, record := range kept {
			total += record.AudioBytes
		}
		for i := len(kept) - 1; i >= 0 && total > s.opts.MaxAudioBytes; i-- {
			record := kept[i]
			if !record.HasAudio() {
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
			if !info.Mode().IsRegular() || !sameFileVersion(info, record.Revision.audio) {
				return ErrInvalidWAV
			}
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("dictationhistory: remove expired WAV: %w", err)
			}
			if err := os.Remove(filepath.Join(s.root, record.ID, incompleteWAVName)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("dictationhistory: remove incomplete WAV marker: %w", err)
			}
			total -= info.Size()
			record.AudioSampleRate = 0
			record.AudioBytes = 0
			record.AudioIncomplete = false
			if err := writeRecordAtomic(context.Background(), filepath.Join(s.root, record.ID), record); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Join(s.root, record.ID)); err != nil {
				return err
			}
		}
	}
	if keep < len(records) {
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
	if err := s.removeRecordDirectoryLocked(dir); err != nil {
		return fmt.Errorf("dictationhistory: remove record for retention: %w", err)
	}
	if err := removeIndexKey(s.root, record.StartedAt, id); err != nil {
		return err
	}
	s.invalidateIndexNames()
	return nil
}

const deletingPrefix = ".deleting-"

// Both explicit deletion and whole-record retention stop exposing the entire
// row in one rename. Never remove a child while the original ID is visible.
// A crash after the rename leaves only private cleanup and index repair for
// Open. A unique destination lets a later record reuse the original ID safely.
func (s *Store) removeRecordDirectoryLocked(dir string) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	retired := filepath.Join(s.root, deletingPrefix+hex.EncodeToString(nonce[:]))
	if err := os.Rename(dir, retired); err != nil {
		return err
	}
	if err := syncDirectory(s.root); err != nil {
		return err
	}
	return os.RemoveAll(retired)
}

func deletionDirectory(name string) bool {
	suffix, ok := strings.CutPrefix(name, deletingPrefix)
	if !ok || len(suffix) != 32 {
		return false
	}
	_, err := hex.DecodeString(suffix)
	return err == nil
}

// Current staging lives at the store root. During backfill, remove only
// old regular metadata temp files from legacy record directories.
func cleanupStaging(dir string, legacy bool) error {
	entries, err := os.ReadDir(dir)
	if legacy && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dictationhistory: scan staging directory: %w", err)
	}
	now := time.Now()
	removed := false
	for _, entry := range entries {
		name := entry.Name()
		metadata := strings.HasPrefix(name, ".record-") && strings.HasSuffix(name, ".tmp")
		deleting := !legacy && deletionDirectory(name)
		if !deleting && !metadata && (legacy || !strings.HasPrefix(name, ".pending-")) {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("dictationhistory: inspect staging entry: %w", err)
		}
		if deleting {
			if !info.IsDir() {
				continue
			}
		} else if (legacy && !info.Mode().IsRegular()) || !stale(info.ModTime(), now) {
			continue
		}
		path := filepath.Join(dir, name)
		if info.IsDir() {
			err = os.RemoveAll(path)
		} else {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("dictationhistory: remove retired or stale entry: %w", err)
		}
		removed = true
	}
	if removed {
		return syncDirectory(dir)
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

func writeAtomicFile(ctx context.Context, path string, data []byte) error {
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
	if err := ctx.Err(); err != nil {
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
	if err := writeWAVContents(f, header, samples); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("dictationhistory: sync WAV: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("dictationhistory: close WAV: %w", err)
	}
	return nil
}

func writeWAVContents(w io.Writer, header [wavHeaderBytes]byte, samples []int16) error {
	if err := writeAll(w, header[:]); err != nil {
		return fmt.Errorf("dictationhistory: write WAV header: %w", err)
	}
	const chunkSamples = 32 * 1024
	buffer := make([]byte, chunkSamples*2)
	for len(samples) > 0 {
		count := min(len(samples), chunkSamples)
		for index, sample := range samples[:count] {
			binary.LittleEndian.PutUint16(buffer[index*2:index*2+2], uint16(sample))
		}
		if err := writeAll(w, buffer[:count*2]); err != nil {
			return fmt.Errorf("dictationhistory: write WAV samples: %w", err)
		}
		samples = samples[count:]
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
