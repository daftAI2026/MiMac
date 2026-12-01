package dictationhistory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	historyIndexDirectory = ".index"
	historyIndexSuffix    = "!row"
	indexTimeDigits       = 29 // biased Unix seconds (20) followed by nanoseconds (9)
	maxHistoryPageSize    = 10_000
)

// Cursor is an exclusive keyset boundary for ListPage. Records are ordered by
// StartedAt descending, then ID descending.
type Cursor struct {
	StartedAt time.Time
	ID        string
}

var ErrInvalidCursor = errors.New("dictationhistory: invalid page cursor")

// indexKeyName stores only ordering data in a sortable filename. Record JSON
// and WAV files remain the source of truth; the index file itself is empty.
func indexKeyName(startedAt time.Time, id string) string {
	seconds := uint64(startedAt.UTC().Unix()) ^ (uint64(1) << 63)
	return fmt.Sprintf("%020d%09d!%s%s", seconds, startedAt.UTC().Nanosecond(), id, historyIndexSuffix)
}

func parseIndexKey(name string) (Cursor, bool) {
	if len(name) <= indexTimeDigits+1+len(historyIndexSuffix) ||
		name[indexTimeDigits] != '!' || !strings.HasSuffix(name, historyIndexSuffix) {
		return Cursor{}, false
	}
	secondsValue, err := strconv.ParseUint(name[:20], 10, 64)
	if err != nil {
		return Cursor{}, false
	}
	nanosValue, err := strconv.ParseUint(name[20:indexTimeDigits], 10, 32)
	if err != nil || nanosValue >= 1_000_000_000 {
		return Cursor{}, false
	}
	id := name[indexTimeDigits+1 : len(name)-len(historyIndexSuffix)]
	if !validID(id) {
		return Cursor{}, false
	}
	seconds := int64(secondsValue ^ (uint64(1) << 63))
	return Cursor{StartedAt: time.Unix(seconds, int64(nanosValue)).UTC(), ID: id}, true
}

// ensureIndexLocked repairs missing or stale ordering keys. Existing stores
// are backfilled once by reading only records that have no index key. Normal
// opens enumerate directory names and do not read every record body or WAV.
func (s *Store) ensureIndexLocked() error {
	indexRoot := filepath.Join(s.root, historyIndexDirectory)
	if err := ensurePrivateDirectory(indexRoot); err != nil {
		return fmt.Errorf("dictationhistory: prepare history index: %w", err)
	}

	// Read the index first and records second. Save commits the record directory
	// before creating its key, so this order cannot mistake a concurrent save's
	// new key for an orphan.
	indexEntries, err := os.ReadDir(indexRoot)
	if err != nil {
		return fmt.Errorf("dictationhistory: list history index: %w", err)
	}
	rootEntries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("dictationhistory: list store records for index: %w", err)
	}
	recordIDs := make(map[string]struct{}, len(rootEntries))
	for _, entry := range rootEntries {
		id := entry.Name()
		if !validID(id) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("dictationhistory: record path %q is not a private directory", id)
		}
		if !entry.IsDir() {
			info, err := entry.Info()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("dictationhistory: inspect record directory for index: %w", err)
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("dictationhistory: record path %q is not a private directory", id)
			}
		}
		recordIDs[id] = struct{}{}
	}

	keysByID := make(map[string][]string, len(indexEntries))
	changed := false
	for _, entry := range indexEntries {
		name := entry.Name()
		cursor, ok := parseIndexKey(name)
		if !ok {
			if strings.HasSuffix(name, historyIndexSuffix) {
				if err := os.Remove(filepath.Join(indexRoot, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("dictationhistory: remove malformed history index key: %w", err)
				}
				changed = true
			}
			continue
		}
		if _, exists := recordIDs[cursor.ID]; !exists {
			if err := os.Remove(filepath.Join(indexRoot, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("dictationhistory: remove stale history index key: %w", err)
			}
			changed = true
			continue
		}
		keysByID[cursor.ID] = append(keysByID[cursor.ID], name)
	}

	for id := range recordIDs {
		keys := keysByID[id]
		if len(keys) == 1 {
			continue
		}
		if err := s.cleanupLegacyRecordStagingLocked(id); err != nil {
			return err
		}
		record, err := s.readRecordLocked(id)
		if errors.Is(err, ErrRecordNotFound) || errors.Is(err, os.ErrNotExist) {
			if err := removeIndexKeysForID(s.root, id); err != nil {
				return err
			}
			changed = true
			continue
		}
		if err != nil {
			return fmt.Errorf("dictationhistory: backfill history index for %s: %w", id, err)
		}
		for _, name := range keys {
			if err := os.Remove(filepath.Join(indexRoot, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("dictationhistory: remove duplicate history index key: %w", err)
			}
			changed = true
		}
		if err := createIndexKey(indexRoot, record.StartedAt, id, false); err != nil {
			return fmt.Errorf("dictationhistory: backfill history index key: %w", err)
		}
		changed = true
	}
	if changed {
		if err := syncDirectory(indexRoot); err != nil {
			return fmt.Errorf("dictationhistory: sync history index repair: %w", err)
		}
		s.invalidateIndexNames()
	}
	return nil
}

func (s *Store) invalidateIndexNames() {
	s.indexNames = nil
	s.indexModTime = time.Time{}
}

// orderedIndexNamesLocked reuses the sorted filename list while the index
// directory is unchanged. The before/after mtime check avoids caching a list
// that raced another Store's atomic index update.
func (s *Store) orderedIndexNamesLocked() ([]string, error) {
	indexRoot := filepath.Join(s.root, historyIndexDirectory)
	for attempt := 0; attempt < 3; attempt++ {
		before, err := os.Lstat(indexRoot)
		if err != nil {
			return nil, fmt.Errorf("dictationhistory: inspect history index directory: %w", err)
		}
		if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("dictationhistory: history index is not a directory")
		}
		if s.indexNames != nil && before.ModTime().Equal(s.indexModTime) {
			return s.indexNames, nil
		}
		entries, err := os.ReadDir(indexRoot)
		if err != nil {
			return nil, fmt.Errorf("dictationhistory: list history index: %w", err)
		}
		after, err := os.Lstat(indexRoot)
		if err != nil {
			return nil, fmt.Errorf("dictationhistory: restat history index directory: %w", err)
		}
		if !after.IsDir() || after.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("dictationhistory: history index is not a directory")
		}
		if !before.ModTime().Equal(after.ModTime()) {
			continue
		}
		names := make([]string, len(entries))
		for i := range entries {
			names[i] = entries[i].Name()
		}
		s.indexNames = names
		s.indexModTime = after.ModTime()
		return s.indexNames, nil
	}
	return nil, errors.New("dictationhistory: history index changed while listing")
}

// cleanupLegacyRecordStagingLocked handles temp metadata files left by the
// former per-record writer during one-time index backfill. New updates stage
// at the store root, so normal opens never enumerate every record directory.
func (s *Store) cleanupLegacyRecordStagingLocked(id string) error {
	dir := filepath.Join(s.root, id)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dictationhistory: scan legacy record staging: %w", err)
	}
	now := time.Now()
	removed := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".record-") || !strings.HasSuffix(entry.Name(), ".tmp") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("dictationhistory: inspect legacy record staging: %w", err)
		}
		if !info.Mode().IsRegular() || !stale(info.ModTime(), now) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("dictationhistory: remove legacy record staging: %w", err)
		}
		removed = true
	}
	if removed {
		if err := syncDirectory(dir); err != nil {
			return fmt.Errorf("dictationhistory: sync legacy record cleanup: %w", err)
		}
	}
	return nil
}

func createIndexKey(indexRoot string, startedAt time.Time, id string, syncDirectoryNow bool) error {
	path := filepath.Join(indexRoot, indexKeyName(startedAt, id))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	if syncDirectoryNow {
		return syncDirectory(indexRoot)
	}
	return nil
}

func removeIndexKey(root string, startedAt time.Time, id string) error {
	indexRoot := filepath.Join(root, historyIndexDirectory)
	err := os.Remove(filepath.Join(indexRoot, indexKeyName(startedAt, id)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("dictationhistory: remove history index key: %w", err)
	}
	if err == nil {
		if err := syncDirectory(indexRoot); err != nil {
			return fmt.Errorf("dictationhistory: sync history index deletion: %w", err)
		}
	}
	return nil
}

// ListPage loads at most limit+1 record bodies. Index directory names are
// already ordered, so later pages read only their own record JSON and WAV
// metadata; they never reload prior records or read WAV contents.
func (s *Store) ListPage(before *Cursor, limit int) ([]Record, *Cursor, error) {
	if s == nil {
		return nil, nil, errors.New("dictationhistory: nil store")
	}
	if limit <= 0 {
		return nil, nil, fmt.Errorf("%w: page limit", ErrInvalidRecord)
	}
	if limit > maxHistoryPageSize {
		return nil, nil, fmt.Errorf("%w: page limit exceeds %d", ErrInvalidRecord, maxHistoryPageSize)
	}
	if before != nil && (before.StartedAt.IsZero() || !validID(before.ID)) {
		return nil, nil, ErrInvalidCursor
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listPageLocked(before, limit, 0)
}

func (s *Store) listPageLocked(before *Cursor, limit, retries int) ([]Record, *Cursor, error) {
	if retries > 1 {
		return nil, nil, errors.New("dictationhistory: history ordering changed while listing")
	}
	if err := s.ensureRootLocked(); err != nil {
		return nil, nil, err
	}
	indexRoot := filepath.Join(s.root, historyIndexDirectory)
	names, err := s.orderedIndexNamesLocked()
	if err != nil {
		return nil, nil, err
	}
	cursorKey := ""
	if before != nil {
		cursorKey = indexKeyName(before.StartedAt, before.ID)
	}
	end := len(names)
	if cursorKey != "" {
		end = sort.Search(len(names), func(i int) bool { return names[i] >= cursorKey })
	}
	page := make([]Record, 0, limit+1)
	for i := end - 1; i >= 0 && len(page) < limit+1; i-- {
		name := names[i]
		key, ok := parseIndexKey(name)
		if !ok || (cursorKey != "" && name >= cursorKey) {
			continue
		}
		record, err := s.readRecordLocked(key.ID)
		if errors.Is(err, ErrRecordNotFound) {
			if err := os.Remove(filepath.Join(indexRoot, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, nil, fmt.Errorf("dictationhistory: remove missing record index: %w", err)
			}
			if err := syncDirectory(indexRoot); err != nil {
				return nil, nil, fmt.Errorf("dictationhistory: sync missing record index cleanup: %w", err)
			}
			s.invalidateIndexNames()
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		actualKey := indexKeyName(record.StartedAt, record.ID)
		if actualKey != name {
			if err := createIndexKey(indexRoot, record.StartedAt, record.ID, true); err != nil {
				return nil, nil, fmt.Errorf("dictationhistory: repair changed record index: %w", err)
			}
			if err := os.Remove(filepath.Join(indexRoot, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, nil, fmt.Errorf("dictationhistory: remove obsolete record index: %w", err)
			}
			if err := syncDirectory(indexRoot); err != nil {
				return nil, nil, fmt.Errorf("dictationhistory: sync repaired record index: %w", err)
			}
			s.invalidateIndexNames()
			return s.listPageLocked(before, limit, retries+1)
		}
		page = append(page, record)
	}
	if len(page) <= limit {
		return page, nil, nil
	}
	page = page[:limit]
	last := page[len(page)-1]
	return page, &Cursor{StartedAt: last.StartedAt, ID: last.ID}, nil
}

func removeIndexKeysForID(root, id string) error {
	indexRoot := filepath.Join(root, historyIndexDirectory)
	entries, err := os.ReadDir(indexRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("dictationhistory: scan index while deleting record: %w", err)
	}
	removed := false
	for _, entry := range entries {
		key, ok := parseIndexKey(entry.Name())
		if !ok || key.ID != id {
			continue
		}
		if err := os.Remove(filepath.Join(indexRoot, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("dictationhistory: remove deleted record index: %w", err)
		}
		removed = true
	}
	if removed {
		if err := syncDirectory(indexRoot); err != nil {
			return fmt.Errorf("dictationhistory: sync deleted record index: %w", err)
		}
	}
	return nil
}
