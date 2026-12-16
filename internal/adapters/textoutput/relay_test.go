package textoutput

import (
	"context"
	"testing"
	"unicode/utf16"
)

type relayFixture struct {
	doc              relayDocument
	secure           bool
	writes, removals int
	beforePaste      func()
	keepClipboard    bool
}

func (f *relayFixture) sameProcess(other relayEditor) bool {
	_, external := other.(interface{ processID() int32 })
	return !external
}
func (f *relayFixture) same(other relayEditor) bool { return f == other }
func (f *relayFixture) read() (relayDocument, error) {
	if f.secure {
		return relayDocument{}, ErrSecureInput
	}
	return f.doc, nil
}
func (f *relayFixture) remove(before, current relayDocument, text string, destination relayEditor, expected relayDocument, _ relayInput) bool {
	if f.secure || f.doc != current || text == "" {
		return false
	}
	doc, err := destination.read()
	if err != nil || doc != expected {
		return false
	}
	f.doc = before
	f.removals++
	return true
}
func (f *relayFixture) insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (bool, bool) {
	if f.secure || f.doc != expected {
		return false, false
	}
	paste := f.beforePaste != nil
	if paste {
		f.keepClipboard = keep
		f.beforePaste()
		if !pasteAllowed() {
			return false, true
		}
	}
	f.doc.value += text
	f.writes++
	return true, paste
}
func (f *relayFixture) close()                       {}
func (f *relayFixture) verifyDraft(int, string) bool { return false }

func TestDictationRelay(t *testing.T) {
	const sentence = "本次听写。"
	for _, tc := range []struct {
		name                                                                 string
		changeFocus, commit, edited, secure, superseded, nativeB, browseAway bool
		wantDelivered                                                        bool
		wantA, wantB                                                         string
		writes, removals                                                     int
	}{
		{name: "same-field commits once", commit: true, wantDelivered: true, wantA: "原文" + sentence},
		{name: "old field commit moves", changeFocus: true, commit: true, wantDelivered: true, wantA: "原文", wantB: sentence, writes: 1, removals: 1},
		{name: "receiver stopped without a commit", changeFocus: true, wantDelivered: true, wantA: "原文", wantB: sentence, writes: 1},
		{name: "password focus", changeFocus: true, secure: true, wantA: "原文"},
		{name: "secure focus preserves verified old commit", changeFocus: true, secure: true, commit: true, wantA: "原文" + sentence},
		{name: "subsequent press owns output", changeFocus: true, superseded: true, wantA: "原文"},
		{name: "user changed old field after commit", changeFocus: true, commit: true, edited: true, wantA: "原文已修改"},
		{name: "input method already committed to B", changeFocus: true, nativeB: true, wantDelivered: true, wantA: "原文", wantB: sentence},
		{name: "user returns to start field", commit: true, browseAway: true, wantDelivered: true, wantA: "原文" + sentence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := &trackedRelayFixture{}, &trackedRelayFixture{}
			a.doc = relayDocument{value: "原文", start: 2}
			relay := relayTarget{recoverAcrossEditors: true}
			relay.observe(context.Background(), a, false)
			if tc.commit {
				original := a.doc
				a.doc = relayDocument{value: "原文" + sentence, start: 2, length: len(utf16.Encode([]rune(sentence))), marked: sentence, composing: true}
				relay.observe(context.Background(), a, false)
				a.doc = original
			}
			if tc.changeFocus || tc.browseAway {
				relay.observe(context.Background(), b, false)
			}
			focus := a
			if tc.changeFocus {
				focus = b
			}
			if tc.commit {
				a.doc = relayDocument{value: "原文" + sentence, start: 7}
			}
			if tc.nativeB {
				b.doc = relayDocument{marked: sentence, composing: true}
				relay.observe(context.Background(), b, false)
				b.doc = relayDocument{value: sentence, start: 5}
			}
			relay.observe(context.Background(), focus, true)
			if tc.edited {
				a.doc = relayDocument{value: "原文已修改", start: 5}
			}
			b.secure = tc.secure
			relay.observe(context.Background(), focus, true)
			fallback := sentence
			if tc.commit {
				fallback = ""
			}
			result := relay.settle(fallback, !tc.superseded, false, false)
			if result.Text != sentence || result.Delivered != tc.wantDelivered || a.doc.value != tc.wantA ||
				b.doc.value != tc.wantB || a.removals != tc.removals || a.writes+b.writes != tc.writes {
				t.Fatalf("result=%+v, A=%+v, B=%+v", result, a, b)
			}
		})
	}
}

func TestDictationRelayPasteRequiresEstablishedOldDocument(t *testing.T) {
	const sentence = "新一句"
	for _, tc := range []struct {
		name                    string
		unreadable, lateCommit  bool
		wantPaste, wantDelivery bool
	}{
		{name: "verified source and paste destination", wantPaste: true, wantDelivery: true},
		{name: "unreadable old commit", unreadable: true},
		{name: "old commit during clipboard preparation", lateCommit: true, wantPaste: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &relayFixture{doc: relayDocument{value: "旧", start: 1, unreadableValue: tc.unreadable}}
			b := &relayFixture{beforePaste: func() {
				if tc.lateCommit {
					a.doc.value += sentence
				}
			}}
			var relay relayTarget
			ctx := context.Background()
			relay.observe(ctx, a, false)
			relay.observe(ctx, b, false)
			relay.observe(ctx, b, true)
			result := relay.settle(sentence, true, true, false)
			if result.Text != sentence || result.Delivered != tc.wantDelivery || result.ClipboardHandled != tc.wantPaste ||
				b.keepClipboard != tc.wantPaste || (b.writes == 1) != tc.wantDelivery || a.removals != 0 {
				t.Fatalf("result=%+v old=%+v destination=%+v", result, a, b)
			}
		})
	}
}

func TestDictationRelayClickMovesCaretBeforeOldFieldCommitIsObserved(t *testing.T) {
	const sentence = "本次听写😀"
	const oldText = "旧文"
	for _, tc := range []struct {
		name      string
		draft     bool
		oldValue  string
		sameField bool
		delivered bool
	}{
		{name: "known draft moves to current field", draft: true, oldValue: oldText + sentence, delivered: true},
		{name: "same field keeps its commit", draft: true, oldValue: oldText + sentence, sameField: true, delivered: true},
		{name: "fallback alone cannot identify unknown edit", oldValue: oldText + sentence},
		{name: "unrelated edit prevents moving commit", draft: true, oldValue: oldText + sentence + "另加"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			old, destination := &trackedRelayFixture{}, &trackedRelayFixture{}
			old.doc = relayDocument{value: oldText, start: 2}
			relay := relayTarget{recoverAcrossEditors: true}
			relay.observe(ctx, old, false)
			if tc.draft {
				old.doc = relayDocument{marked: sentence, composing: true, start: 2, length: 6}
				relay.observe(ctx, old, false)
			}
			// The click moved the caret before the observer read the unmarked document.
			old.doc = relayDocument{value: tc.oldValue, start: 0}
			focus := destination
			if tc.sameField {
				focus = old
			}
			relay.observe(ctx, focus, false)
			relay.observe(ctx, focus, true)
			result := relay.settle(sentence, true, false, false)
			wantOld, wantDestination, wantWrites := tc.oldValue, "", 0
			if tc.delivered && !tc.sameField {
				wantOld, wantDestination, wantWrites = oldText, sentence, 1
			}
			if result.Observed != tc.delivered || result.Delivered != tc.delivered || result.Text != sentence ||
				old.doc.value != wantOld || old.removals != wantWrites || old.writes != 0 ||
				destination.doc.value != wantDestination || destination.writes != wantWrites {
				t.Fatalf("settlement=%+v old=%+v destination=%+v", result, old, destination)
			}
		})
	}
}

func TestRelayEditorEvidence(t *testing.T) {
	for _, tc := range []struct {
		name          string
		old, final    relayDocument
		switched, gap bool
		want          DictationEditorEvidence
	}{
		{name: "opaque is unknown", old: relayDocument{unreadableValue: true}},
		{name: "same empty field", want: DictationEditorNoCommit},
		{name: "readable switch without edits", old: relayDocument{value: "原文", start: 2}, switched: true, want: DictationEditorNoCommit},
		{name: "unreadable original after a switch", old: relayDocument{unreadableValue: true}, switched: true},
		{name: "untracked field during recording", gap: true},
		{name: "unattributed text change", final: relayDocument{value: "新字", start: 2}},
		{name: "composition is not empty", final: relayDocument{composing: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r relayTarget
			ctx := context.Background()
			a := &relayFixture{doc: tc.old}
			r.observe(ctx, a, false)
			if tc.gap {
				r.observe(ctx, nil, false)
			}
			focus := a
			if tc.switched {
				focus = &relayFixture{}
				r.observe(ctx, focus, false)
			}
			if !tc.old.unreadableValue || tc.switched {
				focus.doc = tc.final
			}
			r.observe(ctx, focus, true)
			if got := r.evidence(); got != tc.want {
				t.Fatalf("editor evidence = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRelayConfirmedStopCanPasteIntoSameOpaqueField(t *testing.T) {
	for _, tc := range []struct {
		name                                                             string
		stopped, moveSelection, lateComposition, wantPaste, wantDelivery bool
	}{
		{name: "confirmed stop", stopped: true, wantPaste: true, wantDelivery: true},
		{name: "healthy opaque target"},
		{name: "selection drift", stopped: true, moveSelection: true},
		{name: "late composition blocks paste", stopped: true, lateComposition: true, wantPaste: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var r relayTarget
			field := &relayFixture{doc: relayDocument{unreadableValue: true}}
			field.beforePaste = func() {
				if tc.lateComposition {
					field.doc.composing = true
				}
			}
			r.observe(ctx, field, false)
			if tc.moveSelection {
				field.doc.start = 1
			}
			r.observe(ctx, field, true)
			result := r.settle("本次听写", true, true, tc.stopped)
			if result.Observed || result.ClipboardHandled != tc.wantPaste ||
				result.Delivered != tc.wantDelivery || (field.writes == 1) != tc.wantDelivery {
				t.Fatalf("result = %+v, writes = %d", result, field.writes)
			}
		})
	}
}
