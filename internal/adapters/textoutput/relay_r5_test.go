// [INPUT] 合成字段、按次身份与焦点事件
// [OUTPUT] 原框观察、写入隔离与负控断言
// [POS] 输入法中转观察回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"
)

type trackedRelayFixture struct {
	relaySelectionFixture
	keys, pointers uint32
}

func (f *trackedRelayFixture) same(other relayEditor) bool { return f == other }
func (f *trackedRelayFixture) inputCounters() (uint32, uint32) {
	return f.keys, f.pointers
}

func TestRelayRecoversReadablyUnchangedFocusGap(t *testing.T) {
	for _, moved := range []bool{false, true} {
		a := &trackedRelayFixture{}
		ctx := context.Background()
		var r relayTarget
		r.observe(ctx, a, false)
		r.observe(ctx, nil, false)
		if moved {
			a.pointers++
		}
		r.observe(ctx, a, false)
		r.observe(ctx, a, true)
		want := DictationEditorNoCommit
		if moved {
			want = DictationEditorUnobserved
		}
		if got := r.evidence(); got != want {
			t.Errorf("pointer activity=%t evidence=%v, want %v", moved, got, want)
		}
	}
}

func TestRelayEvidenceAfterConsecutiveDictationInSameField(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*trackedRelayFixture)
		want   DictationEditorEvidence
	}{
		{name: "same text and caret", want: DictationEditorNoCommit},
		{name: "keyboard activity", change: func(f *trackedRelayFixture) { f.keys++ }},
		{name: "pointer activity", change: func(f *trackedRelayFixture) { f.pointers++ }},
		{name: "caret moved", change: func(f *trackedRelayFixture) { f.doc.start-- }},
		{name: "selection appeared", change: func(f *trackedRelayFixture) { f.doc.start--; f.doc.length = 1 }},
		{name: "opaque selection", change: func(f *trackedRelayFixture) { f.doc.unreadableSelection = true }},
		{name: "late native commit", change: func(f *trackedRelayFixture) {
			f.doc.value += "新增句子。"
			f.doc.start += 5
		}, want: DictationEditorCommitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const existing = "已提交甲。已提交乙。"
			f := &trackedRelayFixture{}
			f.doc = relayDocument{value: existing, start: len([]rune(existing))}
			var r relayTarget
			ctx := context.Background()
			r.observe(ctx, f, false)
			if tc.change != nil {
				tc.change(f)
			}
			r.observe(ctx, f, true)
			if got := r.evidence(); got != tc.want {
				t.Fatalf("editor evidence = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRelayAttributesAnchoredFinalChange(t *testing.T) {
	for _, tc := range []struct {
		name, draft, prior, final string
		userKey, want             bool
	}{
		{name: "direct commit", final: "原文🎙", want: true},
		{name: "direct commit before release and punctuation after", prior: "原文", final: "原文。", want: true},
		{name: "last marked text rewritten", draft: "元文", final: "原文。", want: true},
		{name: "keystroke collision", final: "用户键入", userKey: true},
		{name: "keystroke matching last draft", draft: "听写", final: "听写", userKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &trackedRelayFixture{}
			ctx := context.Background()
			var r relayTarget
			a.doc = relayDocument{value: "前😀换后", start: 3, length: 1}
			r.observe(ctx, a, false)
			if tc.draft != "" {
				a.doc = relayDocument{composing: true, marked: tc.draft, start: 3, length: 2}
				r.observe(ctx, a, false)
			}
			if tc.prior != "" {
				a.doc = relayDocument{value: "前😀" + tc.prior + "后", start: 5}
				r.observe(ctx, a, false)
			}
			if tc.userKey {
				a.keys++
			}
			a.doc = relayDocument{value: "前😀" + tc.final + "后", start: 3 + len(utf16.Encode([]rune(tc.final)))}
			r.observe(ctx, a, true)
			got := r.settle("", true, false, false)
			if got.Observed != tc.want || (tc.want && (!got.Delivered || got.Text != tc.final)) || a.writes != 0 {
				t.Errorf("observed=%t delivered=%t exact=%t writes=%d", got.Observed, got.Delivered, got.Text == tc.final, a.writes)
			}
		})
	}
}

type pinnedProcessRelayFixture struct {
	trackedRelayFixture
	window, process int
}

func (f *pinnedProcessRelayFixture) same(other relayEditor) bool { return f == other }
func (f *pinnedProcessRelayFixture) processID() int32            { return int32(f.process) }
func (f *pinnedProcessRelayFixture) sameProcess(other relayEditor) bool {
	next, ok := other.(*pinnedProcessRelayFixture)
	return ok && f.process == next.process
}

func TestRelayRetriesUnavailableFocusDuringAppHandoff(t *testing.T) {
	const originalPID, nextPID = 41, 42
	const full = "这是一个完整结果。"
	unavailable := &relayFocusUnavailable{pid: nextPID, cause: &axCallError{code: -25204, cause: ErrInvalidTarget}}
	for _, tc := range []struct {
		name       string
		foreground int32
		err        error
		persistent bool
		wantCalls  int
		wantFocus  bool
	}{
		{"new editor becomes available", nextPID, unavailable, false, 2, true},
		{"original editor times out during activation", nextPID, &relayFocusUnavailable{pid: originalPID, cause: unavailable.cause}, false, 2, true},
		{"new editor stays unavailable", nextPID, unavailable, true, 2, false},
		{"old application remains frontmost", originalPID, unavailable, false, 1, false},
		{"foreground changed again", 43, unavailable, false, 1, false},
		{"unclassified read failure", nextPID, ErrInvalidTarget, false, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &pinnedProcessRelayFixture{process: originalPID}
			b := &recoveryProcessRelayFixture{pid: nextPID}
			a.doc = relayDocument{value: "甲尾", start: 1}
			b.doc = relayDocument{value: "乙尾", start: 1}
			r := DictationRelay{target: relayTarget{recoverAcrossEditors: true}}
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{composing: true, marked: "这是", start: 1, length: 2}
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{value: "甲这是尾", start: 3}
			calls := 0
			capture := func(pid int32, prepare bool) (relayEditor, bool, string, error) {
				calls++
				if calls == 1 {
					return nil, false, "read_failed", tc.err
				}
				if pid != nextPID || prepare || calls > 2 {
					t.Fatalf("unexpected retry: PID=%d prepare=%t count=%d", pid, prepare, calls)
				}
				if tc.persistent {
					return nil, false, "read_failed", tc.err
				}
				return b, true, "editable", nil
			}
			editor, _ := r.captureWithHandoff(0, false, capture, func() (int32, error) { return tc.foreground, nil })
			r.target.observe(ctx, editor, false)
			r.target.observe(ctx, b, true)
			result := r.target.settle(full, true, false, true)
			if calls != tc.wantCalls || (editor == b) != tc.wantFocus || result.Delivered || b.writes != 0 || a.removals != 0 {
				t.Fatalf("captures=%d result=%+v new writes=%d old removals=%d", calls, result, b.writes, a.removals)
			}
		})
	}
}

type recoveryProcessRelayFixture struct {
	recoveryInsertionFixture
	pid int32
}

func (f *recoveryProcessRelayFixture) same(other relayEditor) bool { return f == other }
func (f *recoveryProcessRelayFixture) processID() int32            { return f.pid }

func TestRelayReconcilesTemporaryAXGapDuringStoppedHandoff(t *testing.T) {
	const originalPID, nextPID = 41, 42
	const prefix, full = "这是", "这是整句听写。"
	for _, tc := range []struct {
		name       string
		arrivalPID int32
		userInput  bool
		reconciled bool
	}{
		{name: "same destination after AX catches up", arrivalPID: nextPID, reconciled: true},
		{name: "a different app took focus", arrivalPID: 43},
		{name: "the user changed focus by typing", arrivalPID: nextPID, userInput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &pinnedProcessRelayFixture{process: originalPID}
			b := &recoveryProcessRelayFixture{pid: tc.arrivalPID}
			a.doc = relayDocument{value: "甲", start: 1}
			b.doc = relayDocument{value: "乙", start: 1}
			r := DictationRelay{target: relayTarget{recoverAcrossEditors: true}}
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{marked: prefix, composing: true, start: 1, length: 2}
			r.target.observe(ctx, a, false)
			unavailable := &relayFocusUnavailable{pid: nextPID, cause: &axCallError{code: -25204, cause: ErrInvalidTarget}}
			missing, _ := r.captureWithHandoff(0, false, func(int32, bool) (relayEditor, bool, string, error) {
				return nil, false, "read_failed", unavailable
			}, func() (int32, error) { return nextPID, nil })
			r.target.observe(ctx, missing, false)
			if tc.userInput {
				b.keys++
				a.keys++
			}
			r.target.observe(ctx, b, false)
			a.doc = relayDocument{value: "甲" + prefix, start: 3}
			r.target.observe(ctx, b, true)
			got := r.target.settle(full, true, false, true)
			if (!r.target.incomplete && r.target.handoffPID == 0 && r.target.focus != nil) != tc.reconciled || got.Delivered || a.removals != 0 || b.writes != 0 || a.doc.value != "甲"+prefix || b.doc.value != "乙" {
				t.Fatalf("receipt=%+v, source=%q, destination=%q, incomplete=%t", got, a.doc.value, b.doc.value, r.target.incomplete)
			}
		})
	}
}

func TestRelayMovesOnlyProvenFinalPunctuationWithinProcess(t *testing.T) {
	const completeDraft = "这是离线语音测试模型，只处理这段合成音频"
	const final = "这是离线语音测试模型只处理这段合成音频。"
	for _, tc := range []struct {
		name, draft, result string
		lastDraftOffFocus   string
		keyPressed          bool
		otherWindow         bool
		otherProcess        bool
		wantMove            bool
	}{
		{name: "full draft and a late full stop", draft: completeDraft, result: final, wantMove: true},
		{name: "early switch then complete original marked span", draft: "这是", lastDraftOffFocus: completeDraft, result: final, wantMove: true},
		{name: "incomplete draft", draft: "这是", result: final},
		{name: "changed wording", draft: completeDraft, result: "这是别人的听写。"},
		{name: "unrelated punctuation or edit", draft: completeDraft, result: "这是离线语音测试模型只处理这段合成音频！。"},
		{name: "user key press", draft: completeDraft, result: final, keyPressed: true},
		{name: "different window in the same process", draft: completeDraft, result: final, otherWindow: true, wantMove: true},
		{name: "different process", draft: completeDraft, result: final, otherWindow: true, otherProcess: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := &pinnedProcessRelayFixture{window: 1, process: 1}, &pinnedProcessRelayFixture{window: 1, process: 1}
			if tc.otherWindow {
				b.window = 2
			}
			if tc.otherProcess {
				b.process = 2
			}
			a.doc = relayDocument{value: "A: ", start: 3}
			b.doc = relayDocument{value: "B: ", start: 3}
			ctx := context.Background()
			r := DictationRelay{target: relayTarget{recoverAcrossEditors: true}}
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{composing: true, marked: tc.draft, start: 3, length: len(utf16.Encode([]rune(tc.draft)))}
			r.target.observe(ctx, a, false)
			r.target.observe(ctx, b, false)
			if tc.lastDraftOffFocus != "" {
				a.doc.marked = tc.lastDraftOffFocus
				a.doc.length = len(utf16.Encode([]rune(a.doc.marked)))
				r.target.observe(ctx, b, true)
			}
			if tc.keyPressed {
				a.keys++
			}
			a.doc = relayDocument{value: "A: " + tc.result, start: 3 + len(utf16.Encode([]rune(tc.result))) - 1}
			r.target.observe(ctx, b, true)
			r.capture = func(int32) (relayEditor, bool) { return b, true }
			got := r.Settle("", DictationRelayDelivery{Allowed: true})
			if tc.wantMove {
				if !got.Observed || !got.Delivered || got.Text != final || a.doc.value != "A: " ||
					b.doc.value != "B: "+final || a.removals != 1 || b.writes != 1 {
					t.Fatalf("receipt=%+v, source=%+v, destination=%+v", got, a, b)
				}
			} else if got.Delivered || a.doc.value != "A: "+tc.result || b.doc.value != "B: " || a.removals != 0 || b.writes != 0 {
				t.Fatalf("unexpected mutation: receipt=%+v, source=%+v, destination=%+v", got, a, b)
			}
		})
	}
}

type staleMarkedRelayFixture struct {
	trackedRelayFixture
	pid         int32
	cleared     int
	denyCleanup bool
}

func (f *staleMarkedRelayFixture) sameProcess(other relayEditor) bool {
	b, ok := other.(*staleMarkedRelayFixture)
	return ok && b.pid == f.pid && f.pid > 0
}
func (f *staleMarkedRelayFixture) same(other relayEditor) bool { return f == other }
func (f *staleMarkedRelayFixture) processID() int32            { return f.pid }
func (f *staleMarkedRelayFixture) clearTrackedMark(before, marked relayDocument, _ relayEditor, _ relayDocument, _ relayInput) bool {
	if f.doc != marked || f.denyCleanup {
		return false
	}
	f.doc = before
	f.cleared++
	return true
}

func TestRelayClearsOnlyObservedWeTypeMarkAfterConfirmedCommit(t *testing.T) {
	for _, tc := range []struct {
		name                                                                                                                   string
		disabled, noFocusedMark, cannotClear, keyAfterCommit, ambiguous, nonEmptySelection, stopped, temporaryFocus, unrelated bool
	}{
		{name: "known old mark and verified new commit"},
		{name: "new application focus catches up before its commit", temporaryFocus: true},
		{name: "other tool keeps the old mark", disabled: true},
		{name: "unrelated mark", unrelated: true},
		{name: "unobserved mark", noFocusedMark: true},
		{name: "old editor denies cleanup", cannotClear: true},
		{name: "physical key after commit", keyAfterCommit: true},
		{name: "incomplete observation", ambiguous: true},
		{name: "replacement selection", nonEmptySelection: true},
		{name: "receiver interruption", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &staleMarkedRelayFixture{pid: 41, denyCleanup: tc.cannotClear}
			b := &staleMarkedRelayFixture{pid: 41}
			if tc.temporaryFocus {
				b.pid = 42
			}
			baseline := relayDocument{value: "前后", start: 1}
			if tc.nonEmptySelection {
				baseline.length = 1
			}
			a.doc = baseline
			b.doc = relayDocument{value: "新后", start: 1}
			r := relayTarget{clearStaleMark: !tc.disabled}
			r.observe(ctx, a, false)
			draft := relayDocument{marked: "这是", start: 1, length: 2, composing: true}
			if tc.unrelated {
				draft.marked = "旧字"
			}
			a.doc = draft
			if !tc.noFocusedMark {
				r.observe(ctx, a, false)
			}
			if tc.temporaryFocus {
				if !r.noteTemporaryHandoff(r.focus, b.pid, &relayFocusUnavailable{pid: b.pid, cause: ErrTargetChanged}) {
					t.Fatal("new application's temporary focus loss was not tracked")
				}
				r.observe(ctx, nil, false)
			}
			r.observe(ctx, b, false)
			b.doc = relayDocument{value: "新这是完整句后", start: 6}
			r.observe(ctx, b, true)
			if tc.keyAfterCommit {
				a.keys++
				b.keys++
				r.observe(ctx, b, true)
			}
			r.incomplete = tc.ambiguous
			if tc.stopped || tc.ambiguous {
				// Use exact marked-to-commit attribution for these cases so the
				// final receipt still reaches the already-inserted branch.
				r.focus.inferred = false
			}
			got := r.settle("", true, false, tc.stopped)
			wantClear := !tc.temporaryFocus && !tc.unrelated && !tc.disabled && !tc.noFocusedMark && !tc.cannotClear && !tc.keyAfterCommit &&
				!tc.ambiguous && !tc.nonEmptySelection && !tc.stopped
			if !got.Delivered || got.Text != "这是完整句" || b.writes != 0 || (a.cleared == 1) != wantClear ||
				(wantClear && a.doc != baseline) || (!wantClear && a.doc != draft) {
				t.Fatalf("receipt=%+v old=%+v cleared=%d new writes=%d", got, a.doc, a.cleared, b.writes)
			}
		})
	}
}

func TestRelayObservesNativeHandoffBetweenReleaseAndCommit(t *testing.T) {
	initial := relayDocument{value: "甲", start: 1}
	mark := relayDocument{marked: "这是", composing: true, start: 1, length: 2}
	base := relayDocument{value: "乙后", start: 1}
	final := relayDocument{value: "乙这是整句😀后", start: 7}
	for _, tc := range []struct {
		name                                                                                        string
		before, after                                                                               relayDocument
		typed, clicked, gap, stopped, superseded, frozen, noMark, oldCommit, crossProcess, disabled bool
		want                                                                                        bool
	}{
		{name: "native insert into newly focused field", want: true},
		{name: "native commit across processes is read only", crossProcess: true, want: true},
		{name: "experimental relay disabled", disabled: true},
		{name: "user typed", typed: true},
		{name: "click after baseline", clicked: true},
		{name: "unverified focus gap", gap: true},
		{name: "receiver stopped", stopped: true},
		{name: "next press owns the editor", superseded: true},
		{name: "destination already contains the sentence", before: final},
		{name: "no marked source", noMark: true},
		{name: "old field already committed", oldCommit: true, after: base},
		{name: "first change seen at settlement", frozen: true},
		{name: "unrelated insertion", after: relayDocument{value: "乙另一句话后", start: 5}},
		{name: "new composition", before: relayDocument{marked: "这是", composing: true, start: 1, length: 2}},
		{name: "existing selection", before: relayDocument{value: "乙后", start: 1, length: 1}, after: relayDocument{value: "乙这是整句😀", start: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a, b := &staleMarkedRelayFixture{pid: 41}, &staleMarkedRelayFixture{pid: 41}
			if tc.crossProcess {
				b.pid = 42
			}
			a.doc, b.doc = initial, base
			r := DictationRelay{target: relayTarget{clearStaleMark: !tc.disabled}, capture: func(int32) (relayEditor, bool) { return b, true }}
			defer r.Close()
			r.target.observe(ctx, a, false)
			if !tc.noMark {
				a.doc = mark
				r.target.observe(ctx, a, false)
			}
			r.target.observe(ctx, a, true)
			if tc.gap {
				r.target.observe(ctx, nil, true)
			}
			if tc.oldCommit {
				a.doc = relayDocument{value: "甲这是", start: 3}
			}
			original := a.doc
			if tc.before != (relayDocument{}) {
				b.doc = tc.before
			}
			a.pointers++
			b.pointers++
			r.target.observe(ctx, b, true)
			if tc.typed {
				a.keys++
				b.keys++
			}
			if tc.clicked {
				a.pointers++
				b.pointers++
			}
			b.doc = final
			if tc.after != (relayDocument{}) {
				b.doc = tc.after
			}
			if !tc.frozen {
				r.target.observe(ctx, b, true)
			}
			var fallback string
			if tc.stopped {
				fallback = "另一个来源"
			}
			got := r.Settle(fallback, DictationRelayDelivery{Allowed: !tc.superseded, ReceiverStopped: tc.stopped})
			if got.Delivered != tc.want || a.removals != 0 || a.writes != 0 || b.writes != 0 || b.removals != 0 {
				t.Fatalf("receipt=%+v source=%+v destination=%+v", got, a, b)
			}
			if tc.want {
				if got.Text != "这是整句😀" || b.doc != final || (tc.crossProcess && (a.doc != original || a.cleared != 0)) || (!tc.crossProcess && (a.doc != initial || a.cleared != 1)) {
					t.Fatalf("receipt=%+v source=%+v destination=%+v", got, a, b)
				}
			} else if a.doc != original || a.cleared != 0 {
				t.Fatalf("unexpected source cleanup: %+v", a)
			}
		})
	}
}

func TestRelayCrossApplicationDeliveryRequiresUnchangedOriginAndClearFocus(t *testing.T) {
	for _, tc := range []struct {
		name                                                 string
		disabled, gap, committed, stopped, secure, wantWrite bool
	}{
		{name: "confirmed stop and explicit destination", stopped: true, wantWrite: true},
		{name: "unchanged editors on ordinary route", disabled: true, stopped: true, wantWrite: true},
		{name: "verified no commit on normal finish", wantWrite: true},
		{name: "AX recovery is only observation", gap: true, stopped: true},
		{name: "native commit cannot migrate", committed: true},
		{name: "stopped prefix cannot migrate", committed: true, stopped: true},
		{name: "secure destination", secure: true, stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := &pinnedProcessRelayFixture{process: 41}, &pinnedProcessRelayFixture{process: 42}
			a.doc = relayDocument{value: "甲", start: 1}
			b.doc = relayDocument{value: "乙", start: 1}
			r := DictationRelay{target: relayTarget{recoverAcrossEditors: !tc.disabled}, capture: func(int32) (relayEditor, bool) { return b, true }}
			defer r.Close()
			r.target.observe(t.Context(), a, false)
			a.doc = relayDocument{composing: true, marked: "已有", start: 1, length: 2}
			r.target.observe(t.Context(), a, false)
			if tc.gap {
				err := &relayFocusUnavailable{pid: 42, cause: ErrTargetChanged}
				if !r.target.noteTemporaryHandoff(r.target.focus, 42, err) {
					t.Fatal("missing temporary focus gap")
				}
				r.target.observe(t.Context(), nil, false)
			}
			r.target.observe(t.Context(), b, false)
			a.doc = relayDocument{value: "甲", start: 1}
			if tc.committed {
				a.doc = relayDocument{value: "甲已有", start: 3}
			}
			r.target.observe(t.Context(), b, true)
			if tc.gap && r.Evidence() != DictationEditorUnobserved {
				t.Fatal("gap authorized recovery")
			}
			b.secure = tc.secure
			original := a.doc
			fallback := "已有整句"
			if tc.committed && !tc.stopped {
				fallback = ""
			}
			result := r.Settle(fallback, DictationRelayDelivery{Allowed: true, ReceiverStopped: tc.stopped})
			if result.Delivered != tc.wantWrite || a.doc != original || a.removals != 0 || a.writes != 0 || (b.writes == 1) != tc.wantWrite || (tc.wantWrite && b.doc.value != "乙已有整句") || (!tc.wantWrite && b.doc.value != "乙") {
				t.Fatalf("result=%+v origin=%+v destination=%+v", result, a, b)
			}
		})
	}
}

type relayDraftWatchFixture struct {
	trackedRelayFixture
	started, stopped chan struct{}
}

func (f *relayDraftWatchFixture) same(other relayEditor) bool { return f == other }
func (f *relayDraftWatchFixture) watchDraftChanges() (<-chan struct{}, func()) {
	close(f.started)
	return nil, func() { close(f.stopped) }
}

func TestRelayOriginNotificationsStopBeforeDone(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		field := &relayDraftWatchFixture{started: make(chan struct{}), stopped: make(chan struct{})}
		sampled := make(chan struct{}, 1)
		r := startDictationRelay(41, func(int32) (relayEditor, bool) { return field, true }, func() bool { return false }, nil, func(bool) {
			select {
			case sampled <- struct{}{}:
			default:
			}
		}, false, DictationRelayOptions{RecoverAcrossEditors: enabled})
		select {
		case <-sampled:
		case <-time.After(time.Second):
			r.Stop()
			t.Fatal("no baseline")
		}
		r.Stop()
		<-r.Done()
		r.Close()
		if (relayWatchClosed(field.started) != enabled) || (relayWatchClosed(field.stopped) != enabled) {
			t.Fatalf("watch lifecycle for enabled=%t", enabled)
		}
	}
}

func relayWatchClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type historyWatchFixture struct {
	trackedRelayFixture
	changed, stopped chan struct{}
}

func (f *historyWatchFixture) same(other relayEditor) bool { return f == other }
func (f *historyWatchFixture) watchHistoryChanges() (<-chan struct{}, func() bool, func()) {
	return f.changed, func() bool { return false }, func() { close(f.stopped) }
}

func TestRelayHistoryNotificationWakesAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &historyWatchFixture{changed: make(chan struct{}, 1), stopped: make(chan struct{})}
		reads := 0
		r := startDictationRelay(41, func(int32) (relayEditor, bool) { reads++; return f, true }, func() bool { return false }, nil, nil, false, DictationRelayOptions{})
		synctest.Wait()
		f.changed <- struct{}{}
		synctest.Wait()
		r.Stop()
		<-r.Done()
		defer r.Close()
		if reads != 2 || !relayWatchClosed(f.stopped) {
			t.Fatalf("samples before first tick=%d stopped=%v", reads, relayWatchClosed(f.stopped))
		}
	})
}
