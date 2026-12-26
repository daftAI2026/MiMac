// [INPUT] Untrusted proposal bytes or one literal per text line.
// [OUTPUT] Review-only additions bound to one store and revision.
// [POS] Import boundary. Only the host invokes confirmation.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

type Proposal struct {
	Version      int        `json:"version"`
	ProposalID   string     `json:"proposalId"`
	Source       string     `json:"source"`
	BaseRevision uint64     `json:"baseRevision"`
	Scope        string     `json:"scope"`
	Add          []Addition `json:"add"`
}

type Addition struct {
	Term    string   `json:"term"`
	Aliases []string `json:"aliases"`
}

type Diff struct {
	ProposalID, Source, Scope string
	BaseRevision              uint64
	Added                     []Entry
}

// StagedProposal is opaque. Discard on sheet close, cancellation or expiry.
type StagedProposal struct {
	store *Store
	base  *state
	diff  Diff
}

func (p *StagedProposal) PreviewDiff() Diff {
	d := p.diff
	d.Added = make([]Entry, len(p.diff.Added))
	for i, e := range p.diff.Added {
		d.Added[i] = e.clone()
	}
	return d
}

func (s *Store) StageProposal(data []byte) (*StagedProposal, error) {
	if len(data) > maxProposal {
		return nil, ErrInvalid
	}
	var p Proposal
	if err := decode(data, &p); err != nil {
		return nil, err
	}
	return s.stage(p)
}

// StageProposalFile opens a user-selected regular file exactly once.
func (s *Store) StageProposalFile(path string) (*StagedProposal, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrUnsafe
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !owned(info) || info.Size() > maxProposal {
		return nil, ErrUnsafe
	}
	data, err := io.ReadAll(io.LimitReader(file, maxProposal+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() {
		return nil, ErrInvalid
	}
	return s.StageProposal(data)
}

func randomID() string { return "v-" + strings.ToLower(rand.Text()) }

// StageText ignores blank lines, # comments and repeated names. Only CRLF
// and LF delimit records. Existing names are skipped in the selected scope.
func (s *Store) StageText(data []byte, scope string) (*StagedProposal, error) {
	if len(data) > maxProposal || !utf8.Valid(data) {
		return nil, ErrInvalid
	}
	st := s.current.Load()
	p := Proposal{Version: Version, ProposalID: randomID(), Source: "text", BaseRevision: st.doc.Revision, Scope: scope}
	seen := map[string]bool{}
	for _, e := range st.doc.Entries {
		if e.Scope == scope || e.Scope == Global {
			seen[fold(e.Term)] = true
		}
	}
	for i, line := range bytes.Split(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\n")) {
		term := strings.Trim(string(line), " ")
		if strings.IndexFunc(term, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
		}) >= 0 {
			return nil, fmt.Errorf("%w: line %d", ErrInvalid, i+1)
		}
		if term == "" || strings.HasPrefix(term, "#") {
			continue
		}
		if !literal(term) {
			return nil, fmt.Errorf("%w: line %d term", ErrInvalid, i+1)
		}
		key := fold(term)
		if !seen[key] {
			if len(p.Add) >= 128 {
				return nil, ErrInvalid
			}
			seen[key] = true
			p.Add = append(p.Add, Addition{Term: term, Aliases: []string{}})
		}
	}
	return s.stage(p)
}

func (s *Store) stage(p Proposal) (*StagedProposal, error) {
	st := s.current.Load()
	if st.invalid {
		return nil, ErrFallback
	}
	if p.Version != Version || !idPattern.MatchString(p.ProposalID) || !idPattern.MatchString(p.Source) || p.BaseRevision >= MaxRevision || len(p.Add) < 1 || len(p.Add) > 128 {
		return nil, ErrInvalid
	}
	if st.doc.Revision != p.BaseRevision {
		return nil, ErrConflict
	}
	diff := Diff{ProposalID: p.ProposalID, Source: p.Source, Scope: p.Scope, BaseRevision: p.BaseRevision}
	existing := make(map[string]bool)
	for _, e := range st.doc.Entries {
		if p.Scope == Global || e.Scope == Global || e.Scope == p.Scope {
			existing[fold(e.Term)] = true
		}
	}
	for i, a := range p.Add {
		e := Entry{ID: randomID(), Scope: p.Scope, Term: a.Term, Aliases: a.Aliases, Hint: true, Replace: None, Enabled: true, Cloud: []string{}}
		if len(a.Aliases) > 0 {
			e.Replace = Suggest
		}
		if err := e.validate(); err != nil {
			return nil, fmt.Errorf("add[%d]: %w", i, err)
		}
		if existing[fold(e.Term)] {
			return nil, fmt.Errorf("%w: add[%d] existing term", ErrInvalid, i)
		}
		diff.Added = append(diff.Added, e)
	}
	stage := &StagedProposal{store: s, base: st, diff: diff}
	if err := stage.candidate().Validate(); err != nil {
		return nil, err
	}
	return stage, nil
}

func (p *StagedProposal) candidate() Document {
	d := p.base.doc
	d.Revision++
	d.Entries = append(d.Entries[:len(d.Entries):len(d.Entries)], p.diff.Added...)
	return d
}

// CommitProposal is the host confirmation boundary. A successful commit
// consumes the stage by replacing the exact base pointer under the writer lock.
func (s *Store) CommitProposal(p *StagedProposal) error {
	if p == nil || p.store != s {
		return ErrConflict
	}
	return s.commit(p.diff.BaseRevision, func(st *state, _ *os.Root) (Document, error) {
		if st != p.base {
			return Document{}, ErrConflict
		}
		return p.candidate(), nil
	}, false)
}
