// [INPUT] Synthetic text input edits.
// [OUTPUT] Range, limit and empty slot regressions.
// [POS] Capture slot tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package imecapture

import (
	"reflect"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestIMECaptureSinkRoutesPreeditAndExactReplacement(t *testing.T) {
	var events []Event
	sink := Sink{emit: func(event Event) { events = append(events, event) }}
	if !sink.Arm() {
		t.Fatal("first focus did not arm capture")
	}
	sink.SetMarkedText(nil, "草😀稿", ui.TextInputRange{Start: 3, End: 3})
	if got, ok := sink.MarkedRange(); !ok || got.End != 4 {
		t.Fatalf("marked range = %v, %v", got, ok)
	}
	if got := sink.Selection().Range; got.Start != 3 || got.End != 3 {
		t.Fatalf("selected range = %v", got)
	}
	// An incoming query that splits the emoji must report the actual range.
	if text, actual := sink.TextForRange(ui.TextInputRange{Start: 2, End: 3}); text != "😀" || actual != (ui.TextInputRange{Start: 1, End: 3}) {
		t.Fatalf("surrounding text = %q, %v", text, actual)
	}
	sink.SetMarkedText(nil, "新版", ui.TextInputRange{Start: 2, End: 2})
	sink.ReplaceText(nil, " 原文😀。\n")
	sink.ReplaceText(&ui.TextInputRange{Start: 1, End: 3}, "定稿")
	if got := sink.document; got != " 定稿😀。\n" {
		t.Fatalf("document = %q", got)
	}
	want := []Event{
		{Kind: "marked", Text: "草😀稿"},
		{Kind: "marked", Text: "新版"},
		{Kind: "insert", Text: " 原文😀。\n"},
		{Kind: "insert", Text: "定稿"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

func TestIMECaptureSinkDoesNotTreatUnmarkBlurOrLateCallbackAsInsert(t *testing.T) {
	var events []Event
	sink := Sink{emit: func(event Event) { events = append(events, event) }}
	sink.ReplaceText(nil, "before focus")
	sink.Arm()
	sink.SetMarkedText(nil, "草稿", ui.TextInputRange{})
	sink.UnmarkText()
	if _, ok := sink.MarkedRange(); ok || sink.document != "草稿" {
		t.Fatalf("unmark left marked range or lost its document: %q", sink.document)
	}
	sink.Close()
	sink.Close()
	sink.UnmarkText()
	sink.ReplaceText(nil, "late insert")
	sink.SetMarkedText(nil, "late preedit", ui.TextInputRange{})
	if sink.Arm() || sink.document != "" {
		t.Fatal("retired capture was reused")
	}
	want := []Event{{Kind: "marked", Text: "草稿"}, {Kind: "unmark"}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

func TestIMECaptureSinkBoundsAndMalformedRanges(t *testing.T) {
	var events []Event
	sink := Sink{emit: func(event Event) { events = append(events, event) }}
	sink.Arm()
	sink.ReplaceText(nil, "😀")
	sink.ReplaceText(&ui.TextInputRange{Start: 1, End: 2}, "broken")
	sink.ReplaceText(&ui.TextInputRange{Start: -1, End: 2}, "broken")
	if sink.document != "😀" {
		t.Fatalf("malformed replacement changed document to %q", sink.document)
	}
	sink.ReplaceText(nil, strings.Repeat("x", maxCaptureBytes))
	sink.ReplaceText(nil, "late")
	want := []Event{{Kind: "insert", Text: "😀"}, {Kind: "rejected-range"}, {Kind: "rejected-range"}, {Kind: "limit"}}
	if !reflect.DeepEqual(events, want) || !sink.limited || sink.Receipt().Confirmed != "😀" || sink.Receipt().Complete {
		t.Fatalf("bounded capture = %#v, %+v", events, sink)
	}
}

func TestIMECaptureSinkBoundsCallbackVolume(t *testing.T) {
	count := 0
	last := ""
	sink := Sink{emit: func(event Event) { count++; last = event.Kind }}
	sink.Arm()
	for i := 0; i <= maxCaptureInserts+10; i++ {
		sink.ReplaceText(nil, "段")
	}
	receipt := sink.Receipt()
	if count != maxCaptureInserts+1 || last != "limit" || receipt.Complete ||
		receipt.Revision != maxCaptureInserts || receipt.Confirmed != strings.Repeat("段", maxCaptureInserts) {
		t.Fatalf("capture recorded %d callbacks and ended with %q, receipt = %+v", count, last, receipt)
	}
}

func TestIMECaptureSinkUnmarkThenConfirmedReplacement(t *testing.T) {
	sink := NewSink(func(Event) {})
	sink.Arm()
	sink.ReplaceText(nil, "首段😀")
	sink.SetMarkedText(nil, "草稿", ui.TextInputRange{})
	sink.UnmarkText()
	if got := sink.CommittedDocument(); got != "" {
		t.Fatalf("unmark committed %q", got)
	}
	sink.ReplaceText(&ui.TextInputRange{Start: 4, End: 6}, "末段。")
	if got := sink.CommittedDocument(); got != "首段😀末段。" {
		t.Fatalf("explicit replacement did not confirm the document: %q", got)
	}
}

func TestIMECaptureSinkKeepsCommittedTextAcrossFrequentDrafts(t *testing.T) {
	sink := NewSink(func(Event) {})
	sink.Arm()
	sink.ReplaceText(nil, "前😀")
	for i := 0; i < 512; i++ {
		sink.SetMarkedText(nil, strings.Repeat("草", 20), ui.TextInputRange{})
	}
	sink.ReplaceText(nil, "后。")
	if got := sink.CommittedDocument(); got != "前😀后。" {
		t.Fatalf("draft churn lost committed text: %q", got)
	}
}

func TestIMECaptureSinkRetainsNonoverlappingSpansAcrossFullRewrite(t *testing.T) {
	sink := NewSink(func(Event) {})
	sink.Arm()
	sink.ReplaceText(nil, "左😀中右")
	sink.SetMarkedText(&ui.TextInputRange{Start: 3, End: 4}, "草🦉", ui.TextInputRange{})
	sink.UnmarkText()
	sink.ReplaceText(&ui.TextInputRange{Start: 3, End: 4}, "新")
	if receipt := sink.Receipt(); receipt.Revision != 3 || receipt.Complete || receipt.Confirmed != "左😀新右" {
		t.Fatalf("partially confirmed = %+v", receipt)
	}
	sink.ReplaceText(&ui.TextInputRange{Start: 4, End: 6}, "")
	if got := sink.CommittedDocument(); got != "左😀新右" {
		t.Fatalf("deleting the unknown span produced %q", got)
	}
	sink.SetMarkedText(&ui.TextInputRange{Start: 0, End: 5}, "整段改写", ui.TextInputRange{})
	sink.UnmarkText()
	sink.ReplaceText(&ui.TextInputRange{Start: 0, End: 4}, "新正文😀")
	if got := sink.CommittedDocument(); got != "新正文😀" {
		t.Fatalf("full replacement produced %q", got)
	}
}

func TestEmptyCaptureNeverCompletes(t *testing.T) {
	s := NewSink(func(Event) {})
	s.Arm()
	for _, edit := range []func(){
		func() {}, func() { s.SetMarkedText(nil, "", ui.TextInputRange{}) },
		func() { s.ReplaceText(nil, "") }, func() { s.ReplaceText(nil, "稿"); s.ReplaceText(&ui.TextInputRange{End: 1}, "") },
	} {
		edit()
		if r := s.Receipt(); r.Complete || r.Confirmed != "" {
			t.Errorf("empty receipt %+v", r)
		}
	}
}
