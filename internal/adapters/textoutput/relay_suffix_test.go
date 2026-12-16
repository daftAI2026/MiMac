package textoutput

import (
	"context"
	"testing"
	"unicode/utf16"
)

func TestR7StitchSuffix(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, full, suffix string
		status                     SuffixStatus
	}{
		{"Chinese punctuation", "今天下午", "今天下午，开会。", "，开会。", SuffixReady},
		{"temporary punctuation", "今天下午．", "今天下午，开会。", "开会。", SuffixReady},
		{"normalize trailing stops", "今天下午! ", "今天下午，开会。", "开会。", SuffixReady},
		{"only punctuation differs", "今天下午。", "今天下午！", "", SuffixAlreadyComplete},
		{"repeated anchor", "今天下午", "今天下午，今天下午开会。", "", SuffixAmbiguous},
		{"overlapping repetition", "哈哈", "哈哈哈，好的。", "", SuffixAmbiguous},
		{"anchor repeats in longer prefix", "今天下午安排线上全体会议", "今天下午安排线上全体会议，再开另一场线上全体会议", "", SuffixAmbiguous},
		{"short anchor", "对", "对，开会。", "", SuffixAmbiguous},
		{"different prefix", "昨天下午", "今天下午，开会。", "", SuffixNoAlignment},
		{"cannot erase internal stop", "我们去。", "我们去散步。", "", SuffixNoAlignment},
		{"combining mark", "recent cafe", "recent cafe\u0301 today", "", SuffixNoAlignment},
		{"emoji join", "今天来了👩", "今天来了👩\u200d🚒，开会。", "", SuffixNoAlignment},
		{"absent prefix", "。", "今天下午开会。", "", SuffixNoAlignment},
		{"invalid UTF8", "\xff", "今天下午开会。", "", SuffixNoAlignment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, status := stitchSuffix(tc.prefix, tc.full)
			if got != tc.suffix || status != tc.status {
				t.Fatalf("suffix=%q status=%s, want %q %s", got, status, tc.suffix, tc.status)
			}
		})
	}
}

// Caret feedback is required before the old editor is touched.
type recoveryInsertionFixture struct {
	trackedRelayFixture
	badReadback bool
}

func (f *recoveryInsertionFixture) same(editor relayEditor) bool { return f == editor }

func (f *recoveryInsertionFixture) insert(expected relayDocument, text string, keep bool, guard func() bool) (bool, bool) {
	if f.secure {
		return false, false
	}
	written, clipboard := f.relaySelectionFixture.insert(expected, text, keep, guard)
	if written && f.badReadback {
		f.doc.start -= len(utf16.Encode([]rune(text)))
	}
	return written, clipboard
}

func TestStoppedReceiverMovesVerifiedPrefixOnlyAfterNewEditorConfirms(t *testing.T) {
	const full = "这是一个完整结果。"
	for _, tc := range []struct {
		name   string
		change func(*relayTarget, *trackedRelayFixture, *recoveryInsertionFixture)
		final  string
		want   SuffixStatus
	}{
		{name: "two characters of verified native text", final: full, want: SuffixCrossEditorMoved},
		{name: "unknown focus between applications", final: full, want: SuffixUnverified,
			change: func(r *relayTarget, _ *trackedRelayFixture, _ *recoveryInsertionFixture) { r.incomplete = true }},
		{name: "old draft was never associated with the original focus", final: full, want: SuffixUnverified,
			change: func(r *relayTarget, _ *trackedRelayFixture, _ *recoveryInsertionFixture) {
				r.fields[0].draftSeenFocused = false
			}},
		{name: "new editor cannot be written", final: full, want: SuffixUnverified,
			change: func(_ *relayTarget, _ *trackedRelayFixture, b *recoveryInsertionFixture) { b.secure = true }},
		{name: "new editor caret cannot verify the full insertion", final: full, want: SuffixSourceRetained,
			change: func(_ *relayTarget, _ *trackedRelayFixture, b *recoveryInsertionFixture) { b.badReadback = true }},
		{name: "old editor changed while recognizing", final: full, want: SuffixUnverified,
			change: func(_ *relayTarget, a *trackedRelayFixture, _ *recoveryInsertionFixture) { a.doc.value += "改" }},
		{name: "repeated prefix", final: "这是这是结果。", want: SuffixNoAlignment},
		{name: "pointer change after binding", final: full, want: SuffixUnverified, change: func(_ *relayTarget, a *trackedRelayFixture, b *recoveryInsertionFixture) { a.pointers++; b.pointers++ }},
		{name: "recognizer has a different beginning", final: "另一个完整结果。", want: SuffixNoAlignment},
		{name: "recognizer only repeats the original text", final: "这是。", want: SuffixNoAlignment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &trackedRelayFixture{}
			b := &recoveryInsertionFixture{}
			a.doc = relayDocument{value: "甲尾", start: 1}
			b.doc = relayDocument{value: "乙尾", start: 1}
			r := relayTarget{recoverAcrossEditors: true}
			r.observe(ctx, a, false)
			a.doc = relayDocument{composing: true, marked: "这是", start: 1, length: 2}
			r.observe(ctx, a, false)
			r.observe(ctx, b, false)
			a.doc = relayDocument{value: "甲这是尾", start: 3}
			r.observe(ctx, b, true)
			if tc.change != nil {
				tc.change(&r, a, b)
			}
			beforeA := a.doc
			got := r.settle(tc.final, true, false, true)
			moved := tc.want == SuffixCrossEditorMoved
			written := moved || tc.want == SuffixSourceRetained
			if got.Suffix != tc.want || got.Delivered != moved || (tc.want == SuffixSourceRetained && got.Delivery != DeliverySentUnverified) || (b.writes == 1) != written ||
				(a.removals == 1) != moved || (moved && a.doc.value != "甲尾") || (!moved && a.doc != beforeA) ||
				(written && b.doc.value != "乙"+tc.final+"尾") {
				t.Fatalf("receipt=%+v old=%+v new=%+v", got, a, b)
			}
		})
	}
}

func TestStoppedReceiverUsesLastDraftFromOriginNotification(t *testing.T) {
	const full = "这是离线语音。"
	for _, tc := range []struct {
		name        string
		notify      bool
		physicalKey bool
		wantMoved   bool
	}{
		{name: "brief final draft observed", notify: true, wantMoved: true},
		{name: "brief final draft missed"},
		{name: "user typed during the draft change", notify: true, physicalKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			a := &trackedRelayFixture{}
			b := &recoveryInsertionFixture{}
			a.doc = relayDocument{value: "甲尾", start: 1}
			b.doc = relayDocument{value: "乙尾", start: 1}
			r := relayTarget{recoverAcrossEditors: true}
			r.observe(ctx, a, false)
			a.doc = relayDocument{composing: true, marked: "这是", start: 1, length: 2}
			r.observe(ctx, a, false)
			a.doc = relayDocument{composing: true, marked: "这是离", start: 1, length: 3}
			if tc.physicalKey {
				a.keys++
				b.keys++
			}
			if tc.notify {
				r.fields[0].refreshOriginDraft(ctx)
			}
			a.doc = relayDocument{value: "甲这是离尾", start: 4}
			r.observe(ctx, b, false)
			r.observe(ctx, b, true)
			result := r.settle(full, true, false, true)
			if tc.wantMoved {
				if result.Suffix != SuffixCrossEditorMoved || a.doc.value != "甲尾" || b.doc.value != "乙"+full+"尾" {
					t.Fatalf("receipt=%+v, old=%q, new=%q", result, a.doc.value, b.doc.value)
				}
			} else if result.Delivered || a.removals != 0 || b.writes != 0 {
				t.Fatalf("receipt=%+v, old removals=%d, new writes=%d", result, a.removals, b.writes)
			}
		})
	}
}
