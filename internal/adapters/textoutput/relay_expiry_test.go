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

type rebuiltRelayEditor struct {
	replaceableRelayEditor
	pid          int32
	window, keys uint32
	processStart float64
}

func (e *rebuiltRelayEditor) processID() int32            { return e.pid }
func (e *rebuiltRelayEditor) same(other relayEditor) bool { return e == other }
func (e *rebuiltRelayEditor) launchIdentity() float64 {
	if e.processStart == 0 {
		return 1
	}
	return e.processStart
}
func (e *rebuiltRelayEditor) sameProcess(other relayEditor) bool {
	o, ok := other.(*rebuiltRelayEditor)
	return ok && o.pid == e.pid && o.launchIdentity() == e.launchIdentity()
}
func (e *rebuiltRelayEditor) sameWindow(other relayEditor) bool {
	return e.sameProcess(other) && other.(*rebuiltRelayEditor).window == e.window
}
func (e *rebuiltRelayEditor) inputCounters() (uint32, uint32) { return e.keys, 0 }

type rebuiltRelayPressAnchor struct {
	pid          int32
	processStart float64
	window       uint32
	input        relayInput
	current      relayInput
	windowOK     bool
}

func (a *rebuiltRelayPressAnchor) sameProcess(editor relayEditor) bool {
	next, ok := editor.(*rebuiltRelayEditor)
	return ok && next.pid == a.pid && next.launchIdentity() == a.processStart
}
func (a *rebuiltRelayPressAnchor) sameWindow(editor relayEditor) bool {
	next, ok := editor.(*rebuiltRelayEditor)
	return ok && a.sameProcess(editor) && next.window == a.window
}
func (a *rebuiltRelayPressAnchor) startInput() relayInput { return a.input }
func (a *rebuiltRelayPressAnchor) currentInput() relayInput {
	if a.current.known {
		return a.current
	}
	return a.input
}
func (a *rebuiltRelayPressAnchor) currentWindowMatches() bool { return a.windowOK }
func (*rebuiltRelayPressAnchor) close()                       {}

func newRebuiltRelayAnchor(pid int32, window uint32) *rebuiltRelayPressAnchor {
	return &rebuiltRelayPressAnchor{
		pid: pid, processStart: 1, window: window,
		input: relayInput{known: true}, windowOK: true,
	}
}

func TestRelayRebuildAnchorsOnlyNewObservedText(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  string
		change string
		want   bool
	}{
		{"missing original window", "container_only", "unknown", false},
		{"new launch with same PID", "read_failed", "launch", false},
		{"input before first baseline", "container_only", "early_input", false},
		{"invalid leaf then sibling window", "read_failed", "sibling", false},
		{"container then sibling window", "container_only", "sibling", false},
		{"window changed during gap", "container_only", "gap_window", false},
		{"initial container", "container_only", "", true},
		{"initial invalid reference", "read_failed", "", true},
		{"repeated destruction", "container_only", "rebuild", true},
		{"selection unavailable at commit", "container_only", "opaque", false},
		{"unrelated edit before release", "container_only", "earlier", false},
		{"keyboard edit", "container_only", "key", false},
		{"different app", "container_only", "pid", false},
		{"different window after invalidation", "container_only", "window", false},
		{"lost focus before insert", "container_only", "gap", false},
		{"late baseline", "container_only", "late", false},
		{"unstable baseline", "container_only", "once", false},
		{"protected", "protected_input", "", false},
		{"ambiguous read error", "read_failed", "busy", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r DictationRelay
			ctx := t.Context()
			invalid := &axCallError{code: -25202, cause: ErrInvalidTarget}
			capture := func(int32, bool) (relayEditor, bool, string, error) {
				var err error
				if tc.first == "read_failed" {
					err = invalid
				}
				if tc.change == "busy" {
					err = &axCallError{code: -25204, cause: ErrInvalidTarget}
				}
				return nil, false, tc.first, err
			}
			anchor := newRebuiltRelayAnchor(41, 1)
			if tc.change != "unknown" {
				r.target.pressAnchor = anchor
			}
			editor, _ := r.captureWithHandoff(41, true, capture, nil)
			r.target.incomplete = true
			if tc.change == "gap_window" {
				anchor.windowOK = false
			}
			r.target.observe(ctx, editor, false)
			f := &rebuiltRelayEditor{pid: 41, window: 1}
			if tc.change == "rebuild" || tc.change == "window" {
				for range maxRelayFields + 1 {
					prev := &rebuiltRelayEditor{pid: 41, window: 1}
					r.target.observe(ctx, prev, false)
					prev.readErr, prev.invalid = invalid, true
				}
				if tc.change == "window" {
					f.window++
				}
			}
			switch tc.change {
			case "launch":
				f.processStart = 2
			case "early_input":
				f.keys++
			case "sibling":
				f.window++
			}
			if tc.change == "pid" {
				f.pid++
			}
			f.doc = relayDocument{value: "前😀后", start: 3}
			r.target.observe(ctx, f, tc.change == "late")
			if tc.change != "once" {
				r.target.observe(ctx, f, tc.change == "late")
			}
			if r.Evidence() != DictationEditorUnobserved {
				t.Fatal("recovery granted negative evidence")
			}
			if tc.change == "gap" {
				r.target.observe(ctx, nil, true)
			}
			if tc.change == "key" {
				f.keys++
			}
			if tc.change == "earlier" {
				f.doc = relayDocument{value: "前😀编辑后", start: 5}
				r.target.observe(ctx, f, false)
			}
			f.doc = relayDocument{value: "前😀原文。后", start: 6, unreadableSelection: tc.change == "opaque"}
			r.target.observe(ctx, f, true)
			got := r.target.settle("", true, false, false)
			if tc.change == "rebuild" && (got.Diagnostic.FirstBlock != "container_only" || got.Diagnostic.AXBlock != "read_failed" || got.Diagnostic.AXCode != -25202 || got.Diagnostic.Invalidated != maxRelayFields+1) {
				t.Fatalf("mixed AX receipts: %+v", got.Diagnostic)
			}
			if got.Diagnostic.Reanchored != tc.want || got.Observed != tc.want || got.Delivered != tc.want || tc.want && got.Text != "原文。" || f.writes != 0 || f.removals != 0 {
				t.Fatalf("receipt=%+v writes=%d removals=%d", got, f.writes, f.removals)
			}
			if got := r.target.settle("备用", true, false, true); got.Delivered || f.writes != 0 {
				t.Fatal("uncertain origin allowed fallback")
			}
		})
	}
}
