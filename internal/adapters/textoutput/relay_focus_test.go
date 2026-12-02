package textoutput

import (
	"context"
	"testing"
	"unicode/utf16"
)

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
	a := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "旧框。", start: 2}}}
	b := &relaySelectionFixture{relayFixture{doc: relayDocument{value: "新😀框！", start: 5}}}
	var r DictationRelay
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
