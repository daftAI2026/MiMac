package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestCaptureSinkRoutesPreeditAndExactReplacement(t *testing.T) {
	var events []captureEvent
	sink := captureSink{emit: func(event captureEvent) { events = append(events, event) }}
	if !sink.arm() {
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
	want := []captureEvent{
		{kind: "marked", text: "草😀稿"},
		{kind: "marked", text: "新版"},
		{kind: "insert", text: " 原文😀。\n"},
		{kind: "insert", text: "定稿"},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

func TestCaptureSinkDoesNotTreatUnmarkBlurOrLateCallbackAsInsert(t *testing.T) {
	var events []captureEvent
	sink := captureSink{emit: func(event captureEvent) { events = append(events, event) }}
	sink.ReplaceText(nil, "before focus")
	sink.arm()
	sink.SetMarkedText(nil, "草稿", ui.TextInputRange{})
	sink.UnmarkText()
	if _, ok := sink.MarkedRange(); ok || sink.document != "草稿" {
		t.Fatalf("unmark left marked range or lost its document: %q", sink.document)
	}
	sink.close()
	sink.close()
	sink.UnmarkText()
	sink.ReplaceText(nil, "late insert")
	sink.SetMarkedText(nil, "late preedit", ui.TextInputRange{})
	if sink.arm() || sink.document != "" {
		t.Fatal("retired capture was reused")
	}
	want := []captureEvent{{kind: "marked", text: "草稿"}, {kind: "unmark"}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %#v, want %#v", events, want)
	}
}

func TestCaptureSinkBoundsAndMalformedRanges(t *testing.T) {
	var events []captureEvent
	sink := captureSink{emit: func(event captureEvent) { events = append(events, event) }}
	sink.arm()
	sink.ReplaceText(nil, "😀")
	sink.ReplaceText(&ui.TextInputRange{Start: 1, End: 2}, "broken")
	sink.ReplaceText(&ui.TextInputRange{Start: -1, End: 2}, "broken")
	if sink.document != "😀" {
		t.Fatalf("malformed replacement changed document to %q", sink.document)
	}
	sink.ReplaceText(nil, strings.Repeat("x", maxCaptureBytes))
	sink.ReplaceText(nil, "late")
	want := []captureEvent{{kind: "insert", text: "😀"}, {kind: "rejected-range"}, {kind: "rejected-range"}, {kind: "limit"}}
	if !reflect.DeepEqual(events, want) || !sink.closed || sink.document != "" {
		t.Fatalf("bounded capture = %#v, %+v", events, sink)
	}
}

func TestCaptureSinkBoundsCallbackVolume(t *testing.T) {
	count := 0
	last := ""
	sink := captureSink{emit: func(event captureEvent) { count++; last = event.kind }}
	sink.arm()
	for i := 0; i <= maxCaptureEvents+10; i++ {
		sink.SetMarkedText(nil, "draft", ui.TextInputRange{})
	}
	if count != maxCaptureEvents+1 || last != "limit" || !sink.closed {
		t.Fatalf("capture recorded %d callbacks and ended with %q, closed = %v", count, last, sink.closed)
	}
}
