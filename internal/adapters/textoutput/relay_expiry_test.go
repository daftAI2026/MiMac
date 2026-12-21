// [INPUT] 合成字段、按次身份与焦点事件
// [OUTPUT] 原框观察、写入隔离与负控断言
// [POS] 输入法中转观察回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	pid                          int32
	window, keys, pointers, root uint32
	processStart                 float64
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
func (e *rebuiltRelayEditor) inputCounters() (uint32, uint32) { return e.keys, e.pointers }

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

func (e *rebuiltRelayEditor) leafGone() bool { return e.invalid }

func (e *rebuiltRelayEditor) sameEditingRoot(other relayEditor) bool {
	next, ok := other.(*rebuiltRelayEditor)
	return e == other || ok && e.root != 0 && e.root == next.root && e.sameWindow(next)
}

func TestRelayHistoryOriginalSelection(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"replace", true}, {"rebuild", true}, {"clear", true}, {"leave", true}, {"latest", true},
		{"root", false}, {"live sibling", false}, {"window", false}, {"launch", false}, {"pid", false},
		{"key", false}, {"click", false}, {"prefix", false}, {"suffix", false}, {"marked", false},
		{"password", false}, {"permission", false}, {"unknown", false}, {"empty", false}, {"late", false},
		{"conflict then clear", false}, {"key after", false}, {"marked after", false}, {"caret", false},
		{"split old", false}, {"split new", false}, {"missing selection", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			anchor := newRebuiltRelayAnchor(41, 1)
			r := relayTarget{pressAnchor: anchor, observationPID: 41}
			old := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
			old.doc = relayDocument{value: "😀旧文🌕", start: 2, length: 2}
			if tc.name == "split old" {
				old.doc.length = 3
			}
			old.beforePaste = func() { t.Fatal("clipboard borrowed") }
			ctx := t.Context()
			r.observe(ctx, old, tc.name == "late")
			e := old
			switch tc.name {
			case "rebuild", "root", "live sibling", "window", "launch", "pid", "permission", "password", "unknown":
				e = &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
				e.beforePaste = old.beforePaste
				if tc.name != "live sibling" {
					old.invalid = true
					old.readErr = &axCallError{code: -25202, cause: ErrInvalidTarget}
					r.observe(ctx, old, true)
				}
			}
			e.doc = relayDocument{value: "😀本😀轮🌕", start: 6}
			switch tc.name {
			case "root":
				e.root++
			case "window":
				e.window++
			case "launch":
				e.processStart = 2
			case "pid":
				e.pid++
			case "password":
				e.readErr = ErrSecureInput
			case "permission":
				e.readErr = ErrPermissionDenied
			case "unknown":
				e.readErr = ErrProtectionUnknown
			case "key":
				e.keys++
			case "click":
				e.pointers++
			case "prefix":
				e.doc.value = "🌕本😀轮🌕"
			case "suffix":
				e.doc.value = "😀本😀轮😀"
			case "marked":
				e.doc.composing = true
			case "empty":
				e.doc = relayDocument{}
			case "caret":
				e.doc.start--
			case "split new":
				e.doc.start = 4
			case "missing selection":
				e.doc.unreadableSelection = true
			}
			r.observe(ctx, e, true)
			want := "本😀轮"
			switch tc.name {
			case "leave":
				r.observe(ctx, &rebuiltRelayEditor{pid: 41, window: 1, root: 8}, true)
			case "clear", "latest", "conflict then clear", "key after", "marked after":
				switch tc.name {
				case "latest":
					e.doc.value = "😀本😀轮。🌕"
					e.doc.start++
					want += "。"
				case "conflict then clear":
					e.doc.value = "错本😀轮🌕"
				case "key after":
					e.keys++
				case "marked after":
					e.doc.composing = true
				}
				r.observe(ctx, e, true)
				e.doc = relayDocument{}
				r.observe(ctx, e, true)
			}
			got := r.settle("", true, true, false)
			if got.Observed != tc.want || tc.want && got.Text != want || !tc.want && got.Text != "" || got.Delivery != DeliveryBlockedBeforeSend || got.Delivered || got.ClipboardHandled {
				t.Fatalf("history receipt %+v", got)
			}
			if tc.name == "clear" && !got.Diagnostic.RescuedBeforeClear {
				t.Fatal("missing clear receipt")
			}
			if tc.name == "rebuild" && (!got.Diagnostic.Reanchored || old.reads != 2 || got.Diagnostic.Invalidated != 1) {
				t.Fatal("invalid leaf not retired once")
			}
			if tc.want || e != old {
				got = r.settle("备用", true, true, true)
				if got.Delivered || got.ClipboardHandled || old.writes+old.removals+e.writes+e.removals != 0 {
					t.Fatal("history authorized delivery")
				}
			}
		})
	}
}

func TestRelayHistoryImmediatelyRefetchesInvalidLeaf(t *testing.T) {
	ctx := t.Context()
	old := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
	fresh := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
	fresh.doc = relayDocument{value: "已提交", start: 3}
	r := DictationRelay{target: relayTarget{pressAnchor: newRebuiltRelayAnchor(41, 1), observationPID: 41}}
	defer r.Close()
	r.observeSample(ctx, old, false)
	old.readErr = &axCallError{code: -25202, cause: ErrInvalidTarget}
	old.invalid = true
	captures := 0
	r.capture = func(pid int32) (relayEditor, bool) { captures++; return fresh, true }
	r.observeSample(ctx, old, true)
	result := r.Settle("备用", DictationRelayDelivery{ReceiverStopped: true, KeepClipboard: true})
	if captures != 1 || old.reads != 2 || fresh.reads != 1 || result.Text != "已提交" || !result.HistoryOnly || !result.Observed || result.Delivered || result.ClipboardHandled || result.Diagnostic.ReanchorReason != "invalid_element" || fresh.writes != 0 {
		t.Fatalf("captures=%d old=%d new=%d receipt=%+v", captures, old.reads, fresh.reads, result)
	}
}

func TestRelayHistoryDiagnosticsRejectPayload(t *testing.T) {
	d := RelayDiagnostic{ReanchorReason: "private value", ReanchorReject: "\nforged=true"}
	if reason, reject := d.ObservationCodes(); reason != "none" || reject != "none" {
		t.Fatal("unexpected payload in metrics")
	}
}

func TestRelayHistoryDestructionRequiresGoneLeaf(t *testing.T) {
	for _, gone := range []bool{false, true} {
		r := relayTarget{pressAnchor: newRebuiltRelayAnchor(41, 1), observationPID: 41}
		old := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
		r.observe(t.Context(), old, false)
		r.history.refresh = true
		old.invalid = gone
		next := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
		next.doc = relayDocument{value: "落字", start: 2}
		r.observe(t.Context(), next, true)
		got := r.settle("备用", true, true, true)
		if got.Observed != gone || gone && (got.Text != "落字" || got.Diagnostic.ReanchorReason != "destroyed") || old.reads != 1 || got.Delivered || next.writes != 0 {
			t.Fatalf("gone=%v result=%+v", gone, got)
		}
	}
}

func TestRelayHistoryWithdrawalCannotAuthorizeFallback(t *testing.T) {
	r := relayTarget{pressAnchor: newRebuiltRelayAnchor(41, 1), observationPID: 41}
	e := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
	for i, doc := range []relayDocument{{}, {value: "候选", start: 2}, {composing: true, marked: "修改", length: 2}, {}} {
		e.doc = doc
		r.observe(t.Context(), e, i > 0)
	}
	got := r.settle("备用", true, true, true)
	if got.Observed || got.Delivered || e.writes != 0 || r.evidence() != DictationEditorUnobserved {
		t.Fatalf("withdrawal triggered recovery: %+v", got)
	}
}

func TestRelayHistoryValuePrecedesSelection(t *testing.T) {
	r := relayTarget{pressAnchor: newRebuiltRelayAnchor(41, 1), observationPID: 41}
	e := &rebuiltRelayEditor{pid: 41, window: 1, root: 7}
	r.observe(t.Context(), e, false)
	e.doc.value = "整句"
	r.observe(t.Context(), e, true)
	if got := r.settle("备用", true, true, true); got.Observed || got.Delivered || e.writes != 0 {
		t.Fatal("accepted a pending caret")
	}
	e.doc.start = 2
	r.observe(t.Context(), e, true)
	if got := r.settle("", true, true, false); !got.Observed || got.Text != "整句" || !got.HistoryOnly {
		t.Fatalf("lost selection wake: %+v", got)
	}
}
