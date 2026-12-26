// [INPUT] Private v1 files, trusted host edits and reviewed additions.
// [OUTPUT] Single-writer commits, one-step undo and atomic press publication.
// [POS] Configuration service for one application identity.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
)

var (
	ErrConflict = errors.New("vocabulary revision or file changed")
	ErrFallback = errors.New("vocabulary unavailable, read-only preview")
	ErrNoUndo   = errors.New("no previous vocabulary revision")
)

type Store struct {
	dir     string
	mu      sync.Mutex
	current atomic.Pointer[state]
}

type state struct {
	doc     Document
	digest  [sha256.Size]byte
	views   map[string]*PressView
	invalid bool
}

type backup struct {
	Previous jsontext.Value `json:"previous"`
	Undoable bool           `json:"undoable"`
}

func previous(root *os.Root) (Document, bool, error) {
	data, err := readFile(root, previousFile, maxDocument+1024)
	if err != nil {
		return Document{}, false, err
	}
	var b backup
	if json.Unmarshal(data, &b, json.RejectUnknownMembers(true)) != nil {
		return Document{}, false, ErrInvalid
	}
	d, err := ParseDocument(b.Previous)
	return d, b.Undoable, err
}

// Open never trusts on-disk exact or cloud permissions by themselves.
// A failed open still returns a usable store with nil presses and a read-only snapshot.
func Open(dir string) (*Store, error) { return openStore(dir, nil) }

// OpenVerified requires a digest retained separately by the host after approval.
func OpenVerified(dir string, digest [sha256.Size]byte) (*Store, error) {
	return openStore(dir, &digest)
}

func openStore(dir string, approved *[sha256.Size]byte) (*Store, error) {
	s := &Store{dir: dir}
	st := &state{doc: Document{Version: Version}}
	err := withDirectory(dir, false, func(root *os.Root, _ *os.File) error {
		data, err := readFile(root, activeFile, maxDocument)
		if errors.Is(err, os.ErrNotExist) && approved == nil {
			if _, e := root.Lstat(previousFile); errors.Is(e, os.ErrNotExist) {
				return nil
			}
			err = ErrFallback
		}
		if err == nil {
			st.digest = sha256.Sum256(data)
			if approved != nil && st.digest != *approved {
				err = ErrConflict
			}
		}
		if err == nil {
			var d Document
			d, err = ParseDocument(data)
			if err == nil {
				if approved == nil {
					narrow(&d, Document{})
				}
				st.doc = d
				st.views = publish(d, nil)
				return nil
			}
		}
		if d, _, e := previous(root); e == nil {
			narrow(&d, Document{})
			st.doc = d
		}
		return errors.Join(ErrFallback, err)
	})
	if errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrFallback) && approved == nil {
		err = nil
	}
	if err != nil {
		st.invalid = true
		if !errors.Is(err, ErrFallback) {
			err = errors.Join(ErrFallback, err)
		}
	}
	s.current.Store(st)
	return s, err
}

// Snapshot returns an editable deep copy. Revision is the expected base for Save.
func (s *Store) Snapshot() Document { return s.current.Load().doc.clone() }

// Digest returns the persisted byte digest. Only a successful host commit
// should install a new approval in the host's protected storage.
func (s *Store) Digest() [sha256.Size]byte { return s.current.Load().digest }

// Save is reserved for explicit host edits, including any permission changes.
// Never pass an external document here. Imports must use StageProposal.
func (s *Store) Save(d Document) error {
	return s.commit(d.Revision, func(_ *state, _ *os.Root) (Document, error) { return d.clone(), nil }, false)
}

// Undo creates a new revision. Removed approvals cannot be restored by undo.
func (s *Store) Undo(revision uint64) error {
	return s.commit(revision, func(st *state, root *os.Root) (Document, error) {
		if revision == 0 {
			return Document{}, ErrNoUndo
		}
		if revision == 1 {
			return Document{Version: Version}, nil
		}
		d, ok, err := previous(root)
		if err != nil {
			return Document{}, err
		}
		if !ok || d.Revision+1 != revision {
			return Document{}, ErrNoUndo
		}
		narrow(&d, st.doc)
		return d, nil
	}, true)
}

func narrow(d *Document, current Document) {
	existing := map[string]Entry{}
	for _, e := range current.Entries {
		existing[e.ID] = e
	}
	for i := range d.Entries {
		e := &d.Entries[i]
		p := existing[e.ID]
		if p.Scope != e.Scope || p.Term != e.Term || !slices.Equal(p.Aliases, e.Aliases) || !p.Enabled || !current.Enabled {
			p = Entry{}
		}
		if e.Replace == Exact && p.Replace != Exact {
			e.Replace = Suggest
		}
		e.Cloud = slices.DeleteFunc(e.Cloud, func(k string) bool { return !slices.Contains(p.Cloud, k) })
	}
}

func (s *Store) commit(base uint64, build func(*state, *os.Root) (Document, error), undo bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.current.Load()
	if old.invalid {
		return ErrFallback
	}
	if base != old.doc.Revision || base >= MaxRevision {
		return ErrConflict
	}
	return withDirectory(s.dir, true, func(root *os.Root, dir *os.File) error {
		prior, err := readFile(root, activeFile, maxDocument)
		if base == 0 && errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if err != nil || base == 0 && prior != nil || base != 0 && sha256.Sum256(prior) != old.digest {
			s.current.Store(&state{doc: old.doc, digest: old.digest, invalid: true})
			return errors.Join(ErrConflict, err)
		}
		if base == 0 {
			if _, err := root.Lstat(previousFile); !errors.Is(err, os.ErrNotExist) {
				return ErrConflict
			}
		}
		next, err := build(old, root)
		if err != nil {
			return err
		}
		next.Revision = base + 1
		if err = next.Validate(); err != nil {
			return err
		}
		data, err := json.Marshal(next)
		if err != nil || len(data) > maxDocument {
			return fmt.Errorf("%w: encoded document", ErrInvalid)
		}
		ready := &state{doc: next, digest: sha256.Sum256(data), views: publish(next, old)}
		if base > 0 {
			if _, err = readFile(root, previousFile, maxDocument+1024); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			b, err := json.Marshal(backup{prior, !undo})
			if err != nil {
				return err
			}
			if err = replaceFile(root, dir, previousFile, b); err != nil {
				return err
			}
		}
		if err = replaceFile(root, dir, activeFile, data); err != nil {
			// If rename succeeded but durability/readback is uncertain, stop new presses.
			b, e := readFile(root, activeFile, maxDocument)
			if e != nil || sha256.Sum256(b) != old.digest {
				s.current.Store(&state{doc: old.doc, invalid: true})
			}
			return err
		}
		s.current.Store(ready)
		return nil
	})
}
