package textoutput

import (
	"errors"
	"testing"
)

type replaceableRelayEditor struct {
	relayFixture
	readErr error
	invalid bool
	reads   int
}

// AX references can outlive the field in a view that rebuilds its text controls.
func (e *replaceableRelayEditor) same(other relayEditor) bool { return e == other }
func (e *replaceableRelayEditor) invalidated(error) bool      { return e.invalid }
func (e *replaceableRelayEditor) read() (relayDocument, error) {
	e.reads++
	return e.doc, e.readErr
}

func TestRelayFocusRebuiltDuringDictation(t *testing.T) {
	const phrase = "本次已定稿"
	for _, tc := range []struct {
		name    string
		invalid bool
		code    int32
	}{
		{"element destroyed", true, -25202},
		{"ancestor destroyed", false, -25202},
		{"app busy", false, -25204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r relayTarget
			var old []*replaceableRelayEditor
			for range maxRelayFields {
				e := &replaceableRelayEditor{}
				r.observe(t.Context(), e, false)
				e.readErr = &axCallError{code: tc.code, cause: errors.New("fixture AX read failed")}
				e.invalid = tc.invalid
				old = append(old, e)
			}
			current := &replaceableRelayEditor{}
			r.observe(t.Context(), current, false)
			r.observe(t.Context(), current, false)
			if result := r.settle("备用文字", true, false, true); result.Delivered || current.writes != 0 {
				t.Fatalf("replayed text across an unobserved interval: %+v", result)
			}
			if result := r.evidence(); result != DictationEditorUnobserved {
				t.Fatalf("uncertain prior output allowed recovery: %v", result)
			}
			current.doc = relayDocument{marked: phrase, composing: true, length: 5}
			r.observe(t.Context(), current, false)
			current.doc = relayDocument{value: phrase, start: 5}
			r.observe(t.Context(), current, true)
			got := r.settle("", true, false, false)
			if tc.invalid {
				if !got.Observed || !got.Delivered || got.Text != phrase {
					t.Fatalf("new field committed, observer returned %+v", got)
				}
				for _, e := range old {
					if e.reads != 2 {
						t.Fatalf("reads of replaced field = %d, want baseline + first invalid read", e.reads)
					}
				}
			} else if got.Observed || r.focus != nil {
				t.Fatalf("evicted a potentially live field: %+v", got)
			}
			if len(r.fields) > maxRelayFields || current.writes != 0 || current.removals != 0 {
				t.Fatalf("references=%d writes=%d removals=%d", len(r.fields), current.writes, current.removals)
			}
		})
	}
}

func TestRelayKeepsCommitFromDestroyedField(t *testing.T) {
	var r relayTarget
	origin := &replaceableRelayEditor{}
	r.observe(t.Context(), origin, false)
	origin.doc = relayDocument{marked: "原文", composing: true, length: 2}
	r.observe(t.Context(), origin, false)
	origin.doc = relayDocument{value: "原文", start: 2}
	r.observe(t.Context(), origin, false)
	origin.readErr, origin.invalid = &axCallError{code: -25202, cause: errors.New("field removed")}, true
	for range maxRelayFields + 1 {
		r.observe(t.Context(), &replaceableRelayEditor{}, false)
	}
	result := r.settle("", true, false, false)
	if result.Text != "原文" || !result.Observed || result.Delivered || origin.removals != 0 {
		t.Fatalf("previously observed commit after replacement: %+v", result)
	}
}
