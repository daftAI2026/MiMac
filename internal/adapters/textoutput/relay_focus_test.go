package textoutput

import (
	"context"
	"testing"
	"unicode/utf16"
)

func TestDictationRelayConfirmedStopBindsNewFinalEditor(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		stopped, gap, edit, deliver bool
	}{
		{name: "new final editor with a proven unchanged source", stopped: true, deliver: true},
		{name: "receiver still active"},
		{name: "ambiguous earlier focus", stopped: true, gap: true},
		{name: "source changed before settlement", stopped: true, edit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &relayFixture{doc: relayDocument{value: "source", start: 6}}
			b := &relayFixture{beforePaste: func() {}}
			var r DictationRelay
			r.target.observe(ctx, a, false)
			if tc.gap {
				r.target.observe(ctx, nil, false)
			}
			if tc.edit {
				a.doc.value += " edited"
			}
			r.capture = func(int32) (relayEditor, bool) { return b, false }
			got := r.Settle("本次听写", DictationRelayDelivery{Allowed: true, ReceiverStopped: tc.stopped})
			if got.Delivered != tc.deliver || (b.writes == 1) != tc.deliver || a.removals != 0 {
				t.Fatalf("result=%+v, source=%+v, destination=%+v", got, a, b)
			}
		})
	}
}

// A separate fixture models the final UTF-16 caret and selected-text
// replacement rather than appending every write to the end of the field.
type relaySelectionFixture struct{ relayFixture }

func (f *relaySelectionFixture) same(editor relayEditor) bool { return f == editor }

func (f *relaySelectionFixture) insert(expected relayDocument, text string, _ bool, guard func() bool) (bool, bool) {
	if f.doc != expected || !guard() {
		return false, false
	}
	doc := utf16.Encode([]rune(f.doc.value))
	if expected.start < 0 || expected.length < 0 || expected.start+expected.length > len(doc) {
		return false, false
	}
	f.doc.value = string(utf16.Decode(doc[:expected.start])) + text +
		string(utf16.Decode(doc[expected.start+expected.length:]))
	f.doc.start += len(utf16.Encode([]rune(text)))
	f.doc.length = 0
	f.writes++
	return true, false
}

func TestDictationRelayBindsLatestProvenFocusAndSelection(t *testing.T) {
	for _, tc := range []struct {
		name              string
		switchAfterFreeze bool
	}{
		{name: "same field with a new caret during recognition"},
		{name: "return to an observed field in another application", switchAfterFreeze: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "旧编辑器！", start: 5}}}
			b := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "左😀，右。", start: 6}}}
			var r DictationRelay
			r.target.observe(ctx, a, false)
			r.target.observe(ctx, b, false)
			if tc.switchAfterFreeze {
				r.target.observe(ctx, a, false)
				r.target.observe(ctx, a, true)
			} else {
				r.target.observe(ctx, b, true)
			}
			b.doc.start = 4 // The user moves after the comma, measured in UTF-16.
			r.capture = func(int32) (relayEditor, bool) { return b, true }
			got := r.Settle("听写", DictationRelayDelivery{Allowed: true})
			if !got.Delivered || a.doc.value != "旧编辑器！" || a.writes != 0 || b.doc.value != "左😀，听写右。" || b.writes != 1 {
				t.Fatalf("result=%+v, former=%+v, final=%+v", got, a.doc, b.doc)
			}
			r.Settle("第二次", DictationRelayDelivery{Allowed: true})
			if b.writes != 1 {
				t.Fatal("a duplicate final rewrote the editor")
			}
		})
	}
}

func TestDictationRelayVerifiesNativeCommitAfterUserEdits(t *testing.T) {
	ctx := context.Background()
	a := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "旧框。", start: 3}}}
	b := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "前字后", start: 1}}}
	var r relayTarget
	r.observe(ctx, a, false)
	r.observe(ctx, b, false)
	b.doc = relayDocument{value: "前😀，修改后", start: 4}
	r.observe(ctx, b, false)
	if got := r.evidence(); got != DictationEditorUnobserved {
		t.Fatalf("user edit was misclassified as a commit or absence of one: %v", got)
	}
	b.doc = relayDocument{marked: "听写", composing: true, start: 4, length: 2}
	r.observe(ctx, b, false)
	b.doc = relayDocument{value: "前😀，听写修改后", start: 6}
	r.observe(ctx, b, true)
	got := r.settle("", true, false, false)
	if !got.Delivered || !got.Observed || got.Text != "听写" || a.writes != 0 || b.writes != 0 ||
		a.doc.value != "旧框。" || b.doc.value != "前😀，听写修改后" {
		t.Fatalf("result=%+v, original=%+v, destination=%+v", got, a.doc, b.doc)
	}
}

func TestDictationRelayEditedDestinationKeepsFallbackAvailable(t *testing.T) {
	ctx := context.Background()
	a := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "A", start: 1}}}
	b := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "原稿", start: 2}}}
	var r DictationRelay
	r.target.observe(ctx, a, false)
	r.target.observe(ctx, b, false)
	r.target.observe(ctx, b, true)
	b.doc = relayDocument{value: "原稿，用户补字。", start: 6}
	r.capture = func(int32) (relayEditor, bool) { return b, true }
	got := r.Settle("本次听写", DictationRelayDelivery{Allowed: true, ReceiverStopped: true})
	if got.Delivered || got.Text != "本次听写" || a.writes != 0 || b.writes != 0 ||
		b.doc.value != "原稿，用户补字。" {
		t.Fatalf("ambiguous edit must be protected: receipt=%+v, target=%+v", got, b.doc)
	}
}

func TestDictationRelayMovesVerifiedCommitToRevisitedFieldOnce(t *testing.T) {
	ctx := context.Background()
	a, b := &trackedRelayFixture{}, &trackedRelayFixture{}
	a.doc = relayDocument{value: "旧框。", start: 2}
	b.doc = relayDocument{value: "新😀框！", start: 5}
	r := DictationRelay{target: relayTarget{recoverAcrossEditors: true}}
	r.target.observe(ctx, a, false)
	r.target.observe(ctx, b, false)
	a.doc = relayDocument{marked: "听写", composing: true, start: 2, length: 2}
	r.target.observe(ctx, a, false)
	a.doc = relayDocument{value: "旧框听写。", start: 4}
	r.target.observe(ctx, a, true)
	b.doc.start = 3
	r.capture = func(int32) (relayEditor, bool) { return b, true }
	got := r.Settle("", DictationRelayDelivery{Allowed: true})
	if !got.Observed || !got.Delivered || got.Text != "听写" || a.doc.value != "旧框。" || a.removals != 1 ||
		a.writes != 0 || b.doc.value != "新😀听写框！" || b.writes != 1 {
		t.Fatalf("receipt=%+v, source=%+v, destination=%+v", got, a, b)
	}
}

func TestDictationRelayDoesNotMoveVerifiedCommitToUnknownOrSecureField(t *testing.T) {
	for _, tc := range []struct {
		name   string
		secure bool
	}{{name: "untracked field"}, {name: "secure field", secure: true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "旧框。", start: 2}}}
			var r DictationRelay
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{marked: "听写", composing: true, start: 2, length: 2}
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{value: "旧框听写。", start: 4}
			r.target.observe(ctx, a, true)
			b := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "原稿！", start: 3}}}
			r.capture = func(int32) (relayEditor, bool) {
				if tc.secure {
					return nil, false
				}
				return b, true
			}
			got := r.Settle("", DictationRelayDelivery{Allowed: true})
			if !got.Observed || got.Delivered || got.Text != "听写" || a.doc.value != "旧框听写。" ||
				a.removals != 0 || b.doc.value != "原稿！" || b.writes != 0 {
				t.Fatalf("receipt=%+v, source=%+v, destination=%+v", got, a, b)
			}
		})
	}
}

func TestDictationRelayAcknowledgesConfirmedCommitFollowedByPunctuation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		switchField bool
	}{{name: "same field stays delivered"}, {name: "a different field does not authorize rollback", switchField: true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			field := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "前😀后", start: 3}}}
			other := &relaySelectionFixture{}
			var r DictationRelay
			r.target.observe(ctx, other, false)
			r.target.observe(ctx, field, false)
			field.doc = relayDocument{marked: "听写", composing: true, start: 3, length: 2}
			r.target.observe(ctx, field, false)
			field.doc = relayDocument{value: "前😀听写后", start: 5}
			r.target.observe(ctx, field, false)
			if got := r.Evidence(); got != DictationEditorCommitted {
				t.Fatalf("original native commit missing: %v", got)
			}
			field.doc = relayDocument{value: "前😀听写，后", start: 6}
			focus := field
			if tc.switchField {
				focus = other
			}
			r.target.observe(ctx, focus, true)
			r.capture = func(int32) (relayEditor, bool) { return focus, true }
			got := r.Settle("", DictationRelayDelivery{Allowed: true})
			if !got.Observed || got.Delivered == tc.switchField || got.Text != "听写" ||
				field.doc.value != "前😀听写，后" || field.writes != 0 || field.removals != 0 || other.writes != 0 {
				t.Fatalf("receipt=%+v, field=%+v, other=%+v", got, field, other)
			}
		})
	}
}

func TestDictationRelayUnattributedRewriteBeforeCommitRemainsManual(t *testing.T) {
	for _, tc := range []struct {
		name, fallback  string
		receiverStopped bool
	}{
		{name: "healthy completion keeps an unobserved receipt"},
		{name: "proven stop keeps separately recognized text available", fallback: "听写", receiverStopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			field := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "原稿", start: 2}}}
			bystander := &relaySelectionFixture{}
			var r DictationRelay
			r.target.observe(ctx, bystander, false)
			r.target.observe(ctx, field, false)
			field.doc = relayDocument{value: "改稿，", start: 3}
			r.target.observe(ctx, field, false)
			// The resulting insertion happens to equal the recognizer output,
			// but there was no observed marked text for this occurrence.
			field.doc = relayDocument{value: "改稿，听写", start: 5}
			r.target.observe(ctx, field, true)
			if got := r.Evidence(); got != DictationEditorUnobserved {
				t.Fatalf("unattributed rewrite became proof of commit or no commit: %v", got)
			}
			r.capture = func(int32) (relayEditor, bool) { return field, true }
			got := r.Settle(tc.fallback, DictationRelayDelivery{Allowed: true, ReceiverStopped: tc.receiverStopped})
			if got.Observed || got.Delivered || got.Text != tc.fallback || field.doc.value != "改稿，听写" ||
				field.writes != 0 || field.removals != 0 {
				t.Fatalf("receipt=%+v, field=%+v", got, field)
			}
		})
	}
}

func TestR7PartialCommitSettlement(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, full, document string
		changeFocus, moveCaret       bool
		wantWrites                   int
	}{
		{"suffix", "今天下午", "今天下午，记得开会。", "原稿今天下午，记得开会。尾", false, false, 1},
		{"temporary punctuation", "今天下午。", "今天下午，记得开会。", "原稿今天下午。记得开会。尾", false, false, 1},
		{"repeated anchor", "今天下午", "今天下午，今天下午记得开会。", "原稿今天下午尾", false, false, 0},
		{"changed field", "今天下午", "今天下午，记得开会。", "原稿今天下午尾", true, false, 0},
		{"moved caret", "今天下午", "今天下午，记得开会。", "原稿今天下午尾", false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &trackedRelayFixture{}
			a.doc = relayDocument{value: "原稿尾", start: 2}
			ctx := context.Background()
			var r DictationRelay
			r.target.observe(ctx, a, false)
			a.doc = relayDocument{value: "原稿" + tc.prefix + "尾", start: 2 + len(utf16.Encode([]rune(tc.prefix)))}
			r.target.observe(ctx, a, true)
			if r.Evidence() != DictationEditorCommitted {
				t.Fatal("fixture did not observe a commit")
			}
			var focus relayEditor = a
			if tc.changeFocus {
				focus = &relaySelectionFixture{}
			}
			if tc.moveCaret {
				a.doc.start--
			}
			r.capture = func(int32) (relayEditor, bool) { return focus, true }
			got := r.Settle(tc.full, DictationRelayDelivery{Allowed: true, ReceiverStopped: true})
			if got.Text != tc.full || a.doc.value != tc.document || a.writes != tc.wantWrites || got.Delivered != (tc.wantWrites == 1) {
				t.Fatalf("settlement=%+v document=%q writes=%d", got, a.doc.value, a.writes)
			}
		})
	}
}
