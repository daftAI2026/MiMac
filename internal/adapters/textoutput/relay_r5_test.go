package textoutput

import (
	"context"
	"testing"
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
