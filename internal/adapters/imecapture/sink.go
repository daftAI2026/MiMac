package imecapture

import "github.com/egoist/mygo/ui"

const (
	maxCaptureBytes  = 16 * 1024
	maxCaptureEvents = 256
)

type Event struct {
	Kind string
	Text string
}

// Sink belongs to one window and is used only on the MyGo owner
// thread. AppKit can supply several replacements in a single composition.
// Preserve their payloads and order without inferring a dictation final.
type Sink struct {
	document    string
	selection   ui.TextInputRange
	mark        ui.TextInputRange
	hasMark     bool
	armed       bool
	closed      bool
	bytes       int
	eventCount  int
	unconfirmed bool
	emit        func(Event)
}

var _ ui.TextInputClient = (*Sink)(nil)

func NewSink(emit func(Event)) *Sink { return &Sink{emit: emit} }

// CommittedDocument returns the document only when every remaining byte came
// from a confirmed replacement. Losing a mark alone cannot validate its text.
func (s *Sink) CommittedDocument() string {
	if !s.active() || s.hasMark || s.unconfirmed {
		return ""
	}
	return s.document
}

func (s *Sink) Arm() bool {
	if s.armed || s.closed {
		return false
	}
	s.armed = true
	return true
}

func (s *Sink) Close() {
	s.closed = true
	s.document = ""
	s.selection = ui.TextInputRange{}
	s.mark, s.hasMark = ui.TextInputRange{}, false
}

func (s *Sink) active() bool { return s.armed && !s.closed }

func (s *Sink) TextForRange(r ui.TextInputRange) (string, ui.TextInputRange) {
	start := ui.UTF16ByteOffset(s.document, r.Start)
	end := ui.UTF16ByteOffset(s.document, max(r.Start, r.End))
	return s.document[start:end], ui.TextInputRange{
		Start: ui.UTF16Len(s.document[:start]), End: ui.UTF16Len(s.document[:end]),
	}
}

func (s *Sink) Selection() ui.TextInputSelection {
	return ui.TextInputSelection{Range: s.selection}
}

func (s *Sink) MarkedRange() (ui.TextInputRange, bool) { return s.mark, s.hasMark }

func (s *Sink) replace(r *ui.TextInputRange, text string) (ui.TextInputRange, bool) {
	replacement := s.selection
	if s.hasMark {
		replacement = s.mark
	}
	if r != nil {
		replacement = *r
	}
	_, actual := s.TextForRange(replacement)
	if actual != replacement {
		s.unconfirmed = true
		s.record(Event{Kind: "rejected-range"})
		return ui.TextInputRange{}, false
	}
	start := ui.UTF16ByteOffset(s.document, replacement.Start)
	end := ui.UTF16ByteOffset(s.document, replacement.End)
	s.document = s.document[:start] + text + s.document[end:]
	inserted := ui.TextInputRange{Start: replacement.Start, End: replacement.Start + ui.UTF16Len(text)}
	s.selection = ui.TextInputRange{Start: inserted.End, End: inserted.End}
	return inserted, true
}

func (s *Sink) ReplaceText(r *ui.TextInputRange, text string) {
	if !s.canRecord(text) {
		return
	}
	if _, ok := s.replace(r, text); !ok {
		return
	}
	s.mark, s.hasMark = ui.TextInputRange{}, false
	s.record(Event{Kind: "insert", Text: text})
}

func (s *Sink) SetMarkedText(r *ui.TextInputRange, text string, selected ui.TextInputRange) {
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
	s.record(Event{Kind: "marked", Text: text})
}

func (s *Sink) UnmarkText() {
	if !s.canRecord("") {
		return
	}
	s.unconfirmed = s.unconfirmed || s.hasMark
	s.mark, s.hasMark = ui.TextInputRange{}, false
	s.record(Event{Kind: "unmark"})
}

func (s *Sink) canRecord(text string) bool {
	if !s.active() {
		return false
	}
	if s.eventCount >= maxCaptureEvents || len(text) > maxCaptureBytes-s.bytes {
		s.Close()
		s.emit(Event{Kind: "limit"})
		return false
	}
	return true
}

func (s *Sink) record(event Event) {
	s.bytes += len(event.Text)
	s.eventCount++
	s.emit(event)
}

func (s *Sink) BoundsForRange(r ui.TextInputRange) (ui.Rect, ui.TextInputRange, bool) {
	if !s.active() {
		return ui.Rect{}, ui.TextInputRange{}, false
	}
	// Report the slot's single caret as the candidate anchor.
	_, actual := s.TextForRange(r)
	return ui.Rect{X: 4, Y: 4, W: 1, H: 16}, actual, true
}

func (s *Sink) IndexForPoint(ui.Point) (int, bool) { return s.selection.End, s.active() }
