// [INPUT] Private application directory, approved edits and review-only proposals.
// [OUTPUT] Digest-verified, precompiled press views.
// [POS] Host configuration writer. The audio path only loads published values.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/platform/permissionguide"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/textcleanup"
	"mimac.local/mimac/internal/vocabulary"
)

const ggufHotwordLimit = 8

const vocabularyDigestAccount = "approved-sha256"

type vocabularyHost struct {
	dir     string
	mu      sync.Mutex
	anchor  secretstore.Store
	store   *vocabulary.Store
	current atomic.Pointer[compiledVocabulary]
	egress  sync.Mutex
	sending map[*vocabularySend]struct{}
}

type compiledVocabulary struct {
	host         *vocabularyHost
	store        *vocabulary.Store
	view         *vocabulary.PressView
	prompt       string
	localContext string
	aliases      textcleanup.AliasTable
	terms        textcleanup.Terms
	hasExact     bool
}

func (s *shell) mountVocabulary(dir string) {
	h := &vocabularyHost{dir: dir}
	s.vocabulary = h
	// No credential access or file creation on a fresh installation.
	go func() {
		if info, err := os.Lstat(filepath.Join(dir, "vocabulary.json")); err == nil && info.Size() > 0 {
			h.mu.Lock()
			defer h.mu.Unlock()
			_ = h.open()
		}
	}()
}

// Called on the configuration worker under mu, never during a press.
func (h *vocabularyHost) open() error {
	if h.store != nil {
		return nil
	}
	if h.anchor == nil {
		id, ok := permissionguide.MainBundleIdentifier()
		if !ok {
			return vocabulary.ErrFallback
		}
		a, err := secretstore.New(id + ".vocabulary")
		if err != nil {
			return err
		}
		h.anchor = a
	}
	value, err := h.anchor.Get(vocabularyDigestAccount)
	var store *vocabulary.Store
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		// Without an independent approval the store strips exact and cloud rights.
		store, err = vocabulary.Open(h.dir)
	case err == nil:
		var digest [sha256.Size]byte
		if len(value) != hex.EncodedLen(len(digest)) {
			return vocabulary.ErrFallback
		}
		if _, err = hex.Decode(digest[:], []byte(value)); err != nil {
			return vocabulary.ErrFallback
		}
		store, err = vocabulary.OpenVerified(h.dir, digest)
	}
	if err != nil {
		return err
	}
	h.store = store
	h.publish()
	return nil
}

func (h *vocabularyHost) publish() {
	view := h.store.Freeze()
	if view == nil {
		h.current.Store(nil)
		return
	}
	v := &compiledVocabulary{host: h, store: h.store, view: view, prompt: vocabulary.CompileLocalPrompt(view, ggufHotwordLimit, 128),
		localContext: vocabulary.CompileLocalContext(view, localasr.MaxContextTerms, localasr.MaxContextChars)}
	var terms []string
	var aliases []textcleanup.Alias
	for _, e := range view.Entries() {
		terms = append(terms, e.Term)
		if e.Replace != vocabulary.Exact {
			continue
		}
		for _, a := range e.Aliases {
			aliases = append(aliases, textcleanup.Alias{Source: a, Target: e.Term, Mode: textcleanup.AliasExact})
		}
	}
	v.hasExact = len(aliases) > 0
	v.terms = textcleanup.FreezeTerms(terms...)
	v.aliases = textcleanup.FreezeAliases(aliases...)
	h.current.Store(v)
}

func (h *vocabularyHost) snapshot() (vocabulary.Document, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.open(); err != nil {
		return vocabulary.Document{}, err
	}
	return h.store.Snapshot(), nil
}

func (h *vocabularyHost) stageProposal(path string) (*vocabulary.StagedProposal, vocabulary.Diff, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.open(); err != nil {
		return nil, vocabulary.Diff{}, err
	}
	p, err := h.store.StageProposalFile(path)
	if err != nil {
		return nil, vocabulary.Diff{}, err
	}
	return p, p.PreviewDiff(), nil
}

func (h *vocabularyHost) commit(change func(*vocabulary.Store) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.open(); err != nil {
		return err
	}
	err := change(h.store)
	h.revokeChangedSends()
	if err != nil {
		if h.store.Freeze() == nil {
			h.current.Store(nil)
		}
		return err
	}
	// Keep the last approved snapshot available during Keychain I/O.
	// Cloud filtering already sees the store's narrower grants.
	digest := h.store.Digest()
	if err := h.anchor.Set(vocabularyDigestAccount, hex.EncodeToString(digest[:])); err != nil {
		h.current.Store(nil)
		h.revokeChangedSends()
		h.store = nil
		return err
	}
	h.publish()
	return nil
}

// Only the trusted host editor can change policy. External files go through stageProposal.
func (h *vocabularyHost) save(d vocabulary.Document) error {
	return h.commit(func(s *vocabulary.Store) error { return s.Save(d) })
}

func (h *vocabularyHost) commitProposal(p *vocabulary.StagedProposal) error {
	return h.commit(func(s *vocabulary.Store) error { return s.CommitProposal(p) })
}

func (h *vocabularyHost) undo(revision uint64) error {
	return h.commit(func(s *vocabulary.Store) error { return s.Undo(revision) })
}
