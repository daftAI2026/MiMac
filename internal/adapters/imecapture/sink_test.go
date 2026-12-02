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
	if !reflect.DeepEqual(events, want) || !sink.closed || sink.document != "" {
		t.Fatalf("bounded capture = %#v, %+v", events, sink)
	}
}

func TestIMECaptureSinkBoundsCallbackVolume(t *testing.T) {
	count := 0
	last := ""
	sink := Sink{emit: func(event Event) { count++; last = event.Kind }}
	sink.Arm()
	for i := 0; i <= maxCaptureEvents+10; i++ {
		sink.SetMarkedText(nil, "draft", ui.TextInputRange{})
	}
	if count != maxCaptureEvents+1 || last != "limit" || !sink.closed {
		t.Fatalf("capture recorded %d callbacks and ended with %q, closed = %v", count, last, sink.closed)
	}
}
