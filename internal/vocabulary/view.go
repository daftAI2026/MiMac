// [INPUT] A validated revision and the host's explicit scope selection.
// [OUTPUT] Immutable press snapshots and narrowing-only destination checks.
// [POS] Lock-free read side of the store.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"cmp"
	"slices"
)

// PressView owns no writable storage accessible to callers. A nil view is empty.
type PressView struct {
	revision uint64
	entries  []Entry
	grants   map[permit]*grant
}

type permit struct{ id, key string }

// Nonzero size gives each uninterrupted approval a distinct pointer identity.
type grant struct{ marker byte }

func (v *PressView) Revision() uint64 {
	if v == nil {
		return 0
	}
	return v.revision
}

func (v *PressView) Entries() []Entry {
	if v == nil {
		return nil
	}
	out := make([]Entry, len(v.entries))
	for i, e := range v.entries {
		out[i] = e.clone()
	}
	return out
}

func publish(d Document, old *state) map[string]*PressView {
	if !d.Enabled || len(d.Entries) == 0 {
		return nil
	}
	grants := map[permit]*grant{}
	byScope := map[string][]Entry{}
	prior := map[string]Entry{}
	if old != nil {
		for _, e := range old.doc.Entries {
			prior[e.ID] = e
		}
	}
	for _, e := range d.Entries {
		if !e.Enabled || !e.Hint && !e.Protect && e.Replace == None {
			continue
		}
		byScope[e.Scope] = append(byScope[e.Scope], e)
		for _, dest := range e.Cloud {
			k := permit{e.ID, dest}
			var g *grant
			if p := prior[e.ID]; p.Scope == e.Scope && p.Term == e.Term && p.Replace == e.Replace && slices.Equal(p.Aliases, e.Aliases) {
				if v := old.views[e.Scope]; v != nil {
					g = v.grants[k]
				}
			}
			if g == nil {
				g = &grant{}
			}
			grants[k] = g
		}
	}
	for _, list := range byScope {
		slices.SortFunc(list, func(a, b Entry) int {
			if n := cmp.Compare(b.Priority, a.Priority); n != 0 {
				return n
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	views := map[string]*PressView{}
	for scope, list := range byScope {
		if scope != Global {
			seen := map[string]bool{}
			for _, e := range list {
				seen[e.Term] = true
			}
			for _, e := range byScope[Global] {
				if !seen[e.Term] {
					list = append(list, e)
				}
			}
		}
		views[scope] = &PressView{d.Revision, list, grants}
	}
	for _, p := range d.Projects {
		if scope := "project:" + p.ID; views[scope] == nil {
			views[scope] = views[Global]
		}
	}
	return views
}

// Freeze uses the saved selection by default. Explicit scopes select global
// or global plus one project. Unknown or ambiguous selections fail closed.
func (s *Store) Freeze(activeScopes ...string) *PressView {
	st := s.current.Load()
	if st == nil || st.views == nil {
		return nil
	}
	scope := Global
	if len(activeScopes) == 0 && st.doc.ActiveProject != nil {
		scope = "project:" + *st.doc.ActiveProject
	}
	for _, key := range activeScopes {
		if key == Global {
			continue
		}
		if scope != Global && scope != key {
			return nil
		}
		scope = key
	}
	return st.views[scope]
}

// FilterCloudAllowed keeps only grants continuous through both views.
// Call immediately before encoding for key. The host also checks live route
// identity, session consent and transport cancellation at handoff.
func FilterCloudAllowed(frozen, current *PressView, key string) *PressView {
	if frozen == nil || current == nil || key == "" {
		return nil
	}
	var out *PressView
	for _, e := range frozen.entries {
		if !slices.Contains(e.Cloud, key) {
			continue
		}
		k := permit{e.ID, key}
		g := frozen.grants[k]
		if g == nil || current.grants[k] != g {
			continue
		}
		if out == nil {
			out = &PressView{revision: frozen.revision, grants: map[permit]*grant{}}
		}
		e.Cloud = []string{key}
		out.entries = append(out.entries, e)
		out.grants[k] = g
	}
	return out
}
