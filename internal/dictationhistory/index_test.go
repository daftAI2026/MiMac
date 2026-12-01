package dictationhistory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIndexKeyPreservesIDLexicalOrderWhenOneIDPrefixesAnother(t *testing.T) {
	started := time.Date(2026, 12, 1, 1, 2, 3, 4, time.UTC)
	ids := []string{"A", "a", "a-1", "a0", "a_1"}
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = indexKeyName(started, id)
	}
	for i := 1; i < len(ids); i++ {
		if !(keys[i-1] < keys[i]) {
			t.Fatalf("index keys do not preserve ID order: %q should sort before %q", ids[i-1], ids[i])
		}
		parsed, ok := parseIndexKey(keys[i])
		if !ok || parsed.ID != ids[i] || !parsed.StartedAt.Equal(started) {
			t.Fatalf("parseIndexKey(%q) = %+v, %t", keys[i], parsed, ok)
		}
	}
}

func TestListPageUsesStableDescendingStartedAtAndIDCursor(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 1, 4, 5, 6, 7, time.UTC)
	for _, record := range []Record{
		{ID: "a", StartedAt: started, Transcript: "a", TranscriptState: TranscriptAvailable},
		{ID: "a-1", StartedAt: started, Transcript: "a-1", TranscriptState: TranscriptAvailable},
		{ID: "older", StartedAt: started.Add(-time.Second), Transcript: "older", TranscriptState: TranscriptAvailable},
	} {
		if err := store.Save(record, nil); err != nil {
			t.Fatal(err)
		}
	}

	first, cursor, err := store.ListPage(nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].ID != "a-1" || cursor == nil || cursor.ID != "a-1" {
		t.Fatalf("first page/cursor = %+v / %+v", first, cursor)
	}
	second, cursor, err := store.ListPage(cursor, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].ID != "a" || cursor == nil || cursor.ID != "a" {
		t.Fatalf("second page/cursor = %+v / %+v", second, cursor)
	}
	third, cursor, err := store.ListPage(cursor, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 1 || third[0].ID != "older" || cursor != nil {
		t.Fatalf("third page/cursor = %+v / %+v", third, cursor)
	}
}

func TestOpenBackfillsOnlyMissingIndexAndKeepsRecordJSONUntouched(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("backfill-%d", i)
		if err := store.Save(Record{ID: id, StartedAt: time.Unix(int64(i), 0).UTC(), Transcript: "保留正文", TranscriptState: TranscriptAvailable}, nil); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := filepath.Glob(filepath.Join(root, historyIndexDirectory, "*"+historyIndexSuffix))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 5 {
		t.Fatalf("index key count = %d, want 5", len(paths))
	}
	wantJSON := make(map[string][]byte, 5)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("backfill-%d", i)
		path := filepath.Join(root, id, "record.json")
		wantJSON[id], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(root, Options{}); err != nil {
		t.Fatal(err)
	}
	paths, err = filepath.Glob(filepath.Join(root, historyIndexDirectory, "*"+historyIndexSuffix))
	if err != nil || len(paths) != 5 {
		t.Fatalf("backfilled index keys = %d, %v; want 5", len(paths), err)
	}
	for id, want := range wantJSON {
		got, err := os.ReadFile(filepath.Join(root, id, "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("Open rewrote source record JSON for %s", id)
		}
	}
}

func TestLegacyIndexBackfillCleansStalePerRecordMetadataTemp(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 1, 7, 8, 9, 0, time.UTC)
	if err := store.Save(Record{ID: "legacy-row", StartedAt: started, Transcript: "text", TranscriptState: TranscriptAvailable}, nil); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(root, historyIndexDirectory, indexKeyName(started, "legacy-row"))
	if err := os.Remove(indexPath); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(root, "legacy-row", ".record-interrupted.tmp")
	if err := os.WriteFile(stale, []byte("partial old update"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleStageAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy stale metadata temp remains after backfill: %v", err)
	}
	if _, err := os.Stat(indexPath); err != nil {
		t.Fatalf("legacy index was not rebuilt: %v", err)
	}
}

func TestOpenAndFirstPageDoNotReadUnrequestedRecordBodies(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	store, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("row-%d", i)
		if err := store.Save(Record{ID: id, StartedAt: base.Add(time.Duration(-i) * time.Second), Transcript: "text", TranscriptState: TranscriptAvailable}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "row-5", "record.json"), []byte("corrupt but outside first page"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err = Open(root, Options{})
	if err != nil {
		t.Fatalf("Open read an indexed record body: %v", err)
	}
	page, cursor, err := store.ListPage(nil, 2)
	if err != nil {
		t.Fatalf("first page read an unrequested record body: %v", err)
	}
	if len(page) != 2 || page[0].ID != "row-0" || page[1].ID != "row-1" || cursor == nil {
		t.Fatalf("first page/cursor = %+v / %+v", page, cursor)
	}
}

func TestListPageReflectsOtherStoreSavesAndDeletes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	first, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Save(Record{ID: "newer", StartedAt: time.Now().UTC(), Transcript: "new", TranscriptState: TranscriptAvailable}, nil); err != nil {
		t.Fatal(err)
	}
	page, _, err := second.ListPage(nil, 5)
	if err != nil || len(page) != 1 || page[0].ID != "newer" {
		t.Fatalf("second store after save = %+v, %v", page, err)
	}
	if err := first.Delete("newer"); err != nil {
		t.Fatal(err)
	}
	page, cursor, err := second.ListPage(nil, 5)
	if err != nil || len(page) != 0 || cursor != nil {
		t.Fatalf("second store after delete = %+v, %+v, %v", page, cursor, err)
	}
}

func TestListPageRejectsInvalidCursorAndOversizedLimit(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "history"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ListPage(&Cursor{StartedAt: time.Now(), ID: "../bad"}, 1); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("invalid cursor error = %v", err)
	}
	if _, _, err := store.ListPage(nil, maxHistoryPageSize+1); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("oversized page error = %v", err)
	}
}

func TestListPageHandlesMoreThanOneThousandSyntheticRows(t *testing.T) {
	root := filepath.Join(t.TempDir(), "history")
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const count = 1200
	seedSyntheticRows(t, root, "synthetic", count, base, strings.Repeat("字", 64))
	started := time.Now()
	store, err := Open(root, Options{})
	openElapsed := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}

	started = time.Now()
	first, cursor, err := store.ListPage(nil, 31)
	firstElapsed := time.Since(started)
	if err != nil || len(first) != 31 || cursor == nil {
		t.Fatalf("first page = %d rows, cursor=%+v, err=%v", len(first), cursor, err)
	}
	started = time.Now()
	second, cursor, err := store.ListPage(cursor, 31)
	secondElapsed := time.Since(started)
	if err != nil || len(second) != 31 || cursor == nil || second[0].ID != "synthetic-0031" {
		t.Fatalf("second page = %d rows, cursor=%+v, err=%v", len(second), cursor, err)
	}
	started = time.Now()
	if err := store.UpdateTranscript("synthetic-0000", "更新后的最终文本", TranscriptSourceProvider); err != nil {
		t.Fatal(err)
	}
	updateElapsed := time.Since(started)
	if got, err := store.Get("synthetic-0000"); err != nil || got.Transcript != "更新后的最终文本" {
		t.Fatalf("updated synthetic row = %q, %v", got.Transcript, err)
	}
	t.Logf("1200-row migration measurement: cold Open/backfill=%s, first page 31 rows=%s, next page 31 rows=%s, one transcript update=%s", openElapsed, firstElapsed, secondElapsed, updateElapsed)
}

func BenchmarkHistoryStore1000(b *testing.B) {
	root := filepath.Join(b.TempDir(), "history")
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	seedSyntheticRows(b, root, "benchmark", 1200, base, "benchmark text")
	store, err := Open(root, Options{})
	if err != nil {
		b.Fatal(err)
	}
	first, cursor, err := store.ListPage(nil, 31)
	if err != nil || len(first) != 31 || cursor == nil {
		b.Fatalf("prepare benchmark cursor: rows=%d cursor=%+v err=%v", len(first), cursor, err)
	}
	store2, err := Open(root, Options{})
	if err != nil {
		b.Fatal(err)
	}
	b.Run("open_existing", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := Open(root, Options{}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("first_page", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, _, err := store.ListPage(nil, 31); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("next_page", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, _, err := store.ListPage(cursor, 31); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("transcript_update", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := store2.UpdateTranscript("benchmark-0000", "benchmark update", TranscriptSourceProvider); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func seedSyntheticRows(t testing.TB, root, prefix string, count int, base time.Time, transcript string) {
	t.Helper()
	if err := ensurePrivateDirectory(root); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("%s-%04d", prefix, i)
		dir := filepath.Join(root, id)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("create synthetic row %d: %v", i, err)
		}
		startedAt := base.Add(-time.Duration(i) * time.Second)
		if err := writeRecordExclusive(dir, Record{
			ID: id, StartedAt: startedAt, EndedAt: startedAt.Add(time.Second), CreatedAt: startedAt,
			Transcript: transcript, TranscriptState: TranscriptAvailable,
		}); err != nil {
			t.Fatalf("write synthetic row %d: %v", i, err)
		}
	}
}
