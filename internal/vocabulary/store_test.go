// [INPUT] Private temporary directories and competing store operations.
// [OUTPUT] Storage, rollback, integrity and press isolation regressions.
// [POS] Single-writer and publication tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func hint(id, term string, cloud ...string) Entry {
	return Entry{ID: id, Scope: Global, Term: term, Hint: true, Enabled: true, Replace: None, Cloud: cloud}
}

func save(t *testing.T, s *Store, d Document) {
	t.Helper()
	if err := s.Save(d); err != nil {
		t.Fatal(err)
	}
}

func TestStore(t *testing.T) {
	s := newStore(t)
	if _, err := os.Stat(s.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("opened unused storage")
	}
	d, _ := ParseDocument([]byte(example))
	d.Revision = 0
	d.Entries[0].Cloud = []string{"test"}
	save(t, s, d)
	first := s.Freeze()
	if first.Revision() != 1 || len(first.Entries()) != 4 {
		t.Fatal(first)
	}
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{{s.dir, 0700}, {filepath.Join(s.dir, activeFile), 0600}} {
		info, err := os.Stat(item.path)
		if err != nil || info.Mode().Perm() != item.mode {
			t.Fatal(info, err)
		}
	}
	if s.Freeze("unknown") != nil || s.Freeze("project:demo", "project:other") != nil || len(s.Freeze(Global).Entries()) != 2 {
		t.Fatal("scope leak")
	}
	d.Entries[0].Term = "Changed"
	*d.ActiveProject = "other"
	d.Entries[0].Cloud[0] = "other"
	first.Entries()[0].Aliases[0] = "Other"
	copy := s.Snapshot()
	copy.Entries[0].Aliases[0] = "Other"
	copy.Entries[0].Cloud[0] = "other"
	*copy.ActiveProject = "other"
	if got := s.Freeze().Entries()[0]; got.Term != "Clove Code" || got.Aliases[0] != "Cloud Code" || got.Cloud[0] != "test" {
		t.Fatal(got)
	}
	if err := s.Save(d); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	trusted, err := OpenVerified(s.dir, s.Digest())
	if err != nil || len(trusted.Freeze().Entries()[0].Cloud) != 1 || trusted.Freeze().Entries()[1].Replace != Exact {
		t.Fatal(err)
	}
	untrusted, err := Open(s.dir)
	if err != nil || len(untrusted.Freeze().Entries()[0].Cloud) != 0 || untrusted.Freeze().Entries()[1].Replace != Suggest {
		t.Fatal(err)
	}
	next := s.Snapshot()
	next.ActiveProject = nil
	next.Entries[0].Cloud = nil
	next.Entries[1].Replace = Suggest
	save(t, s, next)
	if len(s.Freeze().Entries()) != 2 || first.Revision() != 1 || first.Entries()[1].Replace != Exact {
		t.Fatal("press changed")
	}
	if err := s.Undo(2); err != nil {
		t.Fatal(err)
	}
	restored := s.Freeze().Entries()
	if s.Freeze().Revision() != 3 || len(restored) != 4 || restored[1].Replace == Exact || len(restored[0].Cloud) > 0 {
		t.Fatal(restored)
	}
	if err := s.Undo(3); !errors.Is(err, ErrNoUndo) {
		t.Fatal(err)
	}
}

func TestCorruption(t *testing.T) {
	for _, damage := range []string{"truncate", "missing", "modified", "downgrade", "future"} {
		t.Run(damage, func(t *testing.T) {
			s := newStore(t)
			save(t, s, Document{Version: 1, Enabled: true, Entries: []Entry{hint("a", "Alpha")}})
			next := s.Snapshot()
			next.Entries[0].Term = "Beta"
			save(t, s, next)
			frozen := s.Freeze()
			path := filepath.Join(s.dir, activeFile)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			input := map[string]string{"truncate": "{", "modified": strings.Replace(string(b), "Beta", "Gamma", 1), "downgrade": strings.Replace(string(b), `"revision":2`, `"revision":1`, 1), "future": strings.Replace(string(b), `"version":1`, `"version":2`, 1)}
			if damage == "missing" {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, []byte(input[damage]), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Save(s.Snapshot()); !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			if s.Freeze() != nil {
				t.Fatal("new press accepted after disk conflict")
			}
			fallback, err := OpenVerified(s.dir, s.Digest())
			if !errors.Is(err, ErrFallback) || fallback.Freeze() != nil || fallback.Snapshot().Entries[0].Term != "Alpha" {
				t.Fatal(err)
			}
			if !errors.Is(fallback.Save(fallback.Snapshot()), ErrFallback) {
				t.Fatal("write after damage")
			}
			if frozen.Entries()[0].Term != "Beta" {
				t.Fatal("mutated press")
			}
		})
	}
}

func TestUnsafeFiles(t *testing.T) {
	for _, kind := range []string{"missingBackup", "link", "hardlink", "dirlink", "permissions", "directory", "traversal", "backupLink"} {
		t.Run(kind, func(t *testing.T) {
			s := newStore(t)
			save(t, s, Document{Version: 1})
			path := filepath.Join(s.dir, activeFile)
			other := filepath.Join(filepath.Dir(s.dir), "other")
			var err error
			switch kind {
			case "missingBackup":
				err = os.WriteFile(path, []byte("{"), 0600)
			case "link":
				if err = os.Rename(path, other); err == nil {
					err = os.Symlink(other, path)
				}
			case "hardlink":
				err = os.Link(path, other)
			case "dirlink":
				err = os.Symlink(s.dir, other)
				s.dir = other
			case "permissions":
				err = os.Chmod(path, 0644)
			case "directory":
				err = os.Chmod(s.dir, 0755)
			case "traversal":
				s.dir += "/../private"
			case "backupLink":
				if err = os.Symlink(path, filepath.Join(s.dir, previousFile)); err != nil {
					t.Fatal(err)
				}
				if !errors.Is(s.Save(s.Snapshot()), ErrUnsafe) {
					t.Fatal("accepted linked backup")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			bad, err := Open(s.dir)
			if !errors.Is(err, ErrFallback) || bad.Freeze() != nil || len(bad.Snapshot().Entries) != 0 {
				t.Fatal(err)
			}
		})
	}
}

func TestConcurrentStores(t *testing.T) {
	s := newStore(t)
	other, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, writer := range []*Store{s, other} {
		go func() {
			<-start
			done <- writer.Save(Document{Version: 1, Enabled: true, Entries: []Entry{hint("n", "Name")}})
		}()
	}
	close(start)
	a, b := <-done, <-done
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrConflict) {
		t.Fatalf("%v / %v", a, b)
	}
	s, err = Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				v := s.Freeze()
				if v == nil || CompileLocalPrompt(v, 8, 128) == "" || len(s.Snapshot().Entries) != 1 {
					t.Error("partial state")
					return
				}
				v.Entries()[0].Term = "private"
			}
		})
	}
	for i := range 20 {
		next := s.Snapshot()
		next.Entries[0].Term = fmt.Sprintf("Name%d", i)
		save(t, s, next)
	}
	wg.Wait()
	if s.Freeze().Revision() != 21 {
		t.Fatal("lost revision")
	}
}
