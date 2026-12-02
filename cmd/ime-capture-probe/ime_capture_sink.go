package main

import "github.com/egoist/mygo/ui"

const (
	maxCaptureBytes  = 16 * 1024
	maxCaptureEvents = 256
)

type captureEvent struct {
	kind string
	text string
}

// captureSink belongs to one window and is used only on the MyGo owner
// thread. AppKit can supply several replacements in a single composition.
// Preserve their payloads and order without inferring a dictation final.
type captureSink struct {
	document   string
	selection  ui.TextInputRange
	mark       ui.TextInputRange
	hasMark    bool
	armed      bool
	closed     bool
	bytes      int
	eventCount int
	emit       func(captureEvent)
}

var _ ui.TextInputClient = (*captureSink)(nil)

func (s *captureSink) arm() bool {
	if s.armed || s.closed {
		return false
	}
	s.armed = true
	return true
}

func (s *captureSink) close() {
	s.closed = true
	s.document = ""
	s.selection = ui.TextInputRange{}
	s.mark, s.hasMark = ui.TextInputRange{}, false
}

func (s *captureSink) active() bool { return s.armed && !s.closed }

func (s *captureSink) TextForRange(r ui.TextInputRange) (string, ui.TextInputRange) {
	start := ui.UTF16ByteOffset(s.document, r.Start)
	end := ui.UTF16ByteOffset(s.document, max(r.Start, r.End))
	return s.document[start:end], ui.TextInputRange{
		Start: ui.UTF16Len(s.document[:start]), End: ui.UTF16Len(s.document[:end]),
	}
}

func (s *captureSink) Selection() ui.TextInputSelection {
	return ui.TextInputSelection{Range: s.selection}
}

func (s *captureSink) MarkedRange() (ui.TextInputRange, bool) { return s.mark, s.hasMark }

func (s *captureSink) replace(r *ui.TextInputRange, text string) (ui.TextInputRange, bool) {
	replacement := s.selection
	if s.hasMark {
		replacement = s.mark
	}
	if r != nil {
		replacement = *r
	}
	_, actual := s.TextForRange(replacement)
	if actual != replacement {
		s.record(captureEvent{kind: "rejected-range"})
		return ui.TextInputRange{}, false
	}
	start := ui.UTF16ByteOffset(s.document, replacement.Start)
	end := ui.UTF16ByteOffset(s.document, replacement.End)
	s.document = s.document[:start] + text + s.document[end:]
	inserted := ui.TextInputRange{Start: replacement.Start, End: replacement.Start + ui.UTF16Len(text)}
	s.selection = ui.TextInputRange{Start: inserted.End, End: inserted.End}
	return inserted, true
}

func (s *captureSink) ReplaceText(r *ui.TextInputRange, text string) {
	if !s.canRecord(text) {
		return
	}
	if _, ok := s.replace(r, text); !ok {
		return
	}
	s.mark, s.hasMark = ui.TextInputRange{}, false
	s.record(captureEvent{kind: "insert", text: text})
}

func (s *captureSink) SetMarkedText(r *ui.TextInputRange, text string, selected ui.TextInputRange) {
	if !s.canRecord(text) {
		return
	}
	mark, ok := s.replace(r, text)
	if !ok {
		return
	}
	length := mark.End - mark.Start
	from := ui.UTF16Len(text[:ui.UTF16ByteOffset(text, min(selected.Start, length))])
	to := ui.UTF16Len(text[:ui.UTF16ByteOffset(text, min(max(selected.Start, selected.End), length))])
	s.selection = ui.TextInputRange{Start: mark.Start + from, End: mark.Start + to}
	s.mark, s.hasMark = ui.TextInputRange{}, false
	if length > 0 {
		s.mark, s.hasMark = mark, true
	}
	s.record(captureEvent{kind: "marked", text: text})
}

func (s *captureSink) UnmarkText() {
	if !s.canRecord("") {
		return
	}
	s.mark, s.hasMark = ui.TextInputRange{}, false
	s.record(captureEvent{kind: "unmark"})
}

func (s *captureSink) canRecord(text string) bool {
	if !s.active() {
		return false
	}
	if s.eventCount >= maxCaptureEvents || len(text) > maxCaptureBytes-s.bytes {
		s.close()
		s.emit(captureEvent{kind: "limit"})
		return false
	}
	return true
}

func (s *captureSink) record(event captureEvent) {
	s.bytes += len(event.text)
	s.eventCount++
	s.emit(event)
}

func (s *captureSink) BoundsForRange(r ui.TextInputRange) (ui.Rect, ui.TextInputRange, bool) {
	if !s.active() {
		return ui.Rect{}, ui.TextInputRange{}, false
	}
	// Report the slot's single caret as the candidate anchor.
	_, actual := s.TextForRange(r)
	return ui.Rect{X: 4, Y: 4, W: 1, H: 16}, actual, true
}

func (s *captureSink) IndexForPoint(ui.Point) (int, bool) { return s.selection.End, s.active() }
