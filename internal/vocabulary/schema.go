// [INPUT] Host edits and bounded v1 documents.
// [OUTPUT] Validated projects, entries and deterministic scope composition.
// [POS] Vocabulary policy boundary.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

// Package vocabulary owns private vocabulary revisions and per-press hints.
package vocabulary

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	Version     = 1
	Global      = "global"
	MaxRevision = 1<<53 - 1
	maxDocument = 1 << 20
	maxProposal = 64 << 10
)

type Replacement string

const (
	None    Replacement = "none"
	Suggest Replacement = "suggest"
	Exact   Replacement = "exact"
)

type Document struct {
	Version       int       `json:"version"`
	Revision      uint64    `json:"revision"`
	Enabled       bool      `json:"enabled"`
	ActiveProject *string   `json:"activeProject"`
	Projects      []Project `json:"projects"`
	Entries       []Entry   `json:"entries"`
}

type Project struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Entry struct {
	ID       string      `json:"id"`
	Scope    string      `json:"scope"`
	Term     string      `json:"term"`
	Aliases  []string    `json:"aliases"`
	Hint     bool        `json:"hint"`
	Replace  Replacement `json:"replace"`
	Protect  bool        `json:"protect"`
	Cloud    []string    `json:"cloud"`
	Priority int         `json:"priority"`
	Enabled  bool        `json:"enabled"`
}

func (e Entry) clone() Entry {
	e.Aliases = slices.Clone(e.Aliases)
	e.Cloud = slices.Clone(e.Cloud)
	return e
}

func (d Document) clone() Document {
	if d.ActiveProject != nil {
		id := *d.ActiveProject
		d.ActiveProject = &id
	}
	d.Projects = slices.Clone(d.Projects)
	d.Entries = slices.Clone(d.Entries)
	for i, e := range d.Entries {
		d.Entries[i] = e.clone()
	}
	return d
}

var (
	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
	exactSource = regexp.MustCompile(`^[A-Za-z]+( [A-Za-z]+)+$`)
	exactTarget = regexp.MustCompile(`^[A-Za-z]+([ .-][A-Za-z]+)*$`)
	punctuation = strings.NewReplacer(" ", "", ".", "", "-", "")
	ErrInvalid  = errors.New("invalid vocabulary")
)

func literal(s string) bool {
	if len(s) == 0 || len(s) > 192 || !utf8.ValidString(s) || utf8.RuneCountInString(s) > 64 ||
		s[0] == ' ' || s[len(s)-1] == ' ' || strings.Contains(s, "  ") || strings.Contains(s, "..") || strings.Contains(s, ".+") {
		return false
	}
	letter := false
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r), unicode.Is(unicode.Variation_Selector, r), r == 0x034f, r == 0x115f, r == 0x1160, r == 0x3164, r == 0xffa0:
			return false
		case unicode.IsLetter(r):
			letter = true
		case unicode.IsMark(r), unicode.IsNumber(r), strings.ContainsRune(" .+#_-’'·&", r):
		default:
			return false
		}
	}
	return letter && isNFC(s)
}

func (e Entry) validate() error {
	if !idPattern.MatchString(e.ID) {
		return fmt.Errorf("%w: id", ErrInvalid)
	}
	if !literal(e.Term) {
		return fmt.Errorf("%w: term", ErrInvalid)
	}
	if e.Priority < 0 || e.Priority > 9 {
		return fmt.Errorf("%w: priority", ErrInvalid)
	}
	if e.Protect && (e.Hint || e.Replace != None) {
		return fmt.Errorf("%w: protect", ErrInvalid)
	}
	if len(e.Cloud) > 8 || !e.Hint && len(e.Cloud) > 0 {
		return fmt.Errorf("%w: cloud", ErrInvalid)
	}
	for i, key := range e.Cloud {
		if !idPattern.MatchString(key) || slices.Contains(e.Cloud[:i], key) {
			return fmt.Errorf("%w: cloud[%d]", ErrInvalid, i)
		}
	}
	if e.Replace != None && e.Replace != Suggest && e.Replace != Exact || (e.Replace == None) != (len(e.Aliases) == 0) || len(e.Aliases) > 8 {
		return fmt.Errorf("%w: replace/aliases", ErrInvalid)
	}
	for i, a := range e.Aliases {
		if !literal(a) {
			return fmt.Errorf("%w: aliases[%d]", ErrInvalid, i)
		}
		if e.Replace == Exact && (!exactSource.MatchString(a) || !exactTarget.MatchString(e.Term) || !strings.EqualFold(punctuation.Replace(a), punctuation.Replace(e.Term))) {
			return fmt.Errorf("%w: unsafe exact alias", ErrInvalid)
		}
	}
	return nil
}

func samePolicy(a, b Entry) bool {
	return a.Term == b.Term && a.Enabled == b.Enabled && a.Hint == b.Hint && a.Protect == b.Protect &&
		a.Replace == b.Replace && slices.Equal(a.Aliases, b.Aliases) && slices.Equal(a.Cloud, b.Cloud)
}

type scopeIndex struct {
	terms   map[string]Entry
	aliases map[string]bool
}

func newIndex() *scopeIndex { return &scopeIndex{map[string]Entry{}, map[string]bool{}} }

// Validate the global scope against each project independently, even when inactive.
func (d Document) Validate() error {
	if d.Version != Version || d.Revision == 0 || d.Revision > MaxRevision || len(d.Projects) > 64 || len(d.Entries) > 2048 {
		return ErrInvalid
	}
	scopes := map[string]*scopeIndex{Global: newIndex()}
	for i, p := range d.Projects {
		scope := "project:" + p.ID
		if !idPattern.MatchString(p.ID) || !literal(p.Name) || scopes[scope] != nil {
			return fmt.Errorf("%w: projects[%d]", ErrInvalid, i)
		}
		scopes[scope] = newIndex()
	}
	if d.ActiveProject != nil && scopes["project:"+*d.ActiveProject] == nil {
		return fmt.Errorf("%w: activeProject", ErrInvalid)
	}
	ids := map[string]bool{}
	for i, e := range d.Entries {
		if err := e.validate(); err != nil {
			return fmt.Errorf("entries[%d]: %w", i, err)
		}
		idx := scopes[e.Scope]
		if idx == nil || ids[e.ID] {
			return fmt.Errorf("%w: entries[%d] scope/id", ErrInvalid, i)
		}
		ids[e.ID] = true
		key := fold(e.Term)
		if _, ok := idx.terms[key]; ok || idx.aliases[key] {
			return fmt.Errorf("%w: entries[%d] term conflict", ErrInvalid, i)
		}
		idx.terms[key] = e
		for _, alias := range e.Aliases {
			k := fold(alias)
			if _, ok := idx.terms[k]; ok || idx.aliases[k] {
				return fmt.Errorf("%w: entries[%d] alias conflict", ErrInvalid, i)
			}
			idx.aliases[k] = true
		}
	}
	global := scopes[Global]
	for scope, idx := range scopes {
		if scope == Global {
			continue
		}
		for k, e := range idx.terms {
			if g, ok := global.terms[k]; ok {
				if !samePolicy(e, g) {
					return fmt.Errorf("%w: inconsistent project policy", ErrInvalid)
				}
				continue
			}
			if global.aliases[k] {
				return fmt.Errorf("%w: global alias conflict", ErrInvalid)
			}
			for _, alias := range e.Aliases {
				key := fold(alias)
				if _, ok := global.terms[key]; ok || global.aliases[key] {
					return fmt.Errorf("%w: project alias conflict", ErrInvalid)
				}
			}
		}
	}
	return nil
}
