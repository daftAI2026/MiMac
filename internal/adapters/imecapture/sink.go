// [INPUT] One armed text input client and its edits.
// [OUTPUT] Nonempty confirmed text and completion evidence.
// [POS] Owner-thread capture slot.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package imecapture

import (
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

const (
	maxCaptureBytes   = 16 * 1024
	maxCaptureInserts = 256
)

type Event struct {
	Kind string
	Text string
}

type Receipt struct {
	Revision  uint64
	Confirmed string
	Complete  bool
}

// Sink belongs to one MyGo window and is used only on its owner thread.
// Confirmed spans use UTF-8 byte offsets and map to whole UTF-16 characters.
type Sink struct {
	document  string
	confirmed []ui.TextInputRange
	selection ui.TextInputRange
	mark      ui.TextInputRange
	hasMark   bool
	armed     bool
	closed    bool
	limited   bool
	revision  uint64
	inserts   int
	accept    func() bool
	emit      func(Event)
}

var _ ui.TextInputClient = (*Sink)(nil)

func NewSink(emit func(Event)) *Sink { return &Sink{emit: emit} }

func (s *Sink) Guard(accept func() bool) { s.accept = accept }

func (s *Sink) Receipt() Receipt {
	var confirmed strings.Builder
	for _, span := range s.confirmed {
		confirmed.WriteString(s.document[span.Start:span.End])
	}
	return Receipt{
		Revision: s.revision, Confirmed: confirmed.String(),
		Complete: s.active() && !s.hasMark && confirmed.Len() > 0 && confirmed.Len() == len(s.document),
	}
}

func (s *Sink) CommittedDocument() string {
	if receipt := s.Receipt(); receipt.Complete {
		return receipt.Confirmed
	}
	return ""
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
	s.confirmed = nil
	s.selection = ui.TextInputRange{}
	s.mark, s.hasMark = ui.TextInputRange{}, false
}

func (s *Sink) active() bool { return s.armed && !s.closed && !s.limited }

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

func (s *Sink) canEdit() bool {
	return s.active() && (s.accept == nil || s.accept())
}

func (s *Sink) replace(r *ui.TextInputRange, text string, confirmed bool) (ui.TextInputRange, bool) {
	if !s.canEdit() {
		return ui.TextInputRange{}, false
	}
	replacement := s.selection
	if s.hasMark {
		replacement = s.mark
	}
	if r != nil {
		replacement = *r
	}
	removed, actual := s.TextForRange(replacement)
	if actual != replacement || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		s.emit(Event{Kind: "rejected-range"})
		return ui.TextInputRange{}, false
	}
	if len(text) > maxCaptureBytes-len(s.document)+len(removed) || (confirmed && s.inserts >= maxCaptureInserts) {
		s.limited = true
		s.emit(Event{Kind: "limit"})
		return ui.TextInputRange{}, false
	}
	start := ui.UTF16ByteOffset(s.document, replacement.Start)
	end := start + len(removed)
	s.replaceConfirmedSpans(start, end, len(text), confirmed)
	s.document = s.document[:start] + text + s.document[end:]
	s.revision++
	inserted := ui.TextInputRange{Start: replacement.Start, End: replacement.Start + ui.UTF16Len(text)}
	s.selection = ui.TextInputRange{Start: inserted.End, End: inserted.End}
	return inserted, true
}

func (s *Sink) replaceConfirmedSpans(start, end, size int, confirmed bool) {
	delta := size - (end - start)
	spans := make([]ui.TextInputRange, 0, len(s.confirmed)+2)
	for _, span := range s.confirmed {
		if span.Start < start {
			spans = appendConfirmedSpan(spans, span.Start, min(span.End, start))
		}
	}
	if confirmed {
		spans = appendConfirmedSpan(spans, start, start+size)
	}
	for _, span := range s.confirmed {
		if span.End > end {
			spans = appendConfirmedSpan(spans, max(span.Start, end)+delta, span.End+delta)
		}
	}
	s.confirmed = spans
}

func appendConfirmedSpan(spans []ui.TextInputRange, start, end int) []ui.TextInputRange {
	if start == end {
		return spans
	}
	if last := len(spans) - 1; last >= 0 && spans[last].End == start {
		spans[last].End = end
		return spans
	}
	return append(spans, ui.TextInputRange{Start: start, End: end})
}

func (s *Sink) ReplaceText(r *ui.TextInputRange, text string) {
	if _, ok := s.replace(r, text, true); !ok {
		return
	}
	s.inserts++
	s.mark, s.hasMark = ui.TextInputRange{}, false
	s.emit(Event{Kind: "insert", Text: text})
}

func (s *Sink) SetMarkedText(r *ui.TextInputRange, text string, selected ui.TextInputRange) {
	mark, ok := s.replace(r, text, false)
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
	s.emit(Event{Kind: "marked", Text: text})
}

func (s *Sink) UnmarkText() {
	if !s.canEdit() {
		return
	}
	s.mark, s.hasMark = ui.TextInputRange{}, false
	s.emit(Event{Kind: "unmark"})
}

func (s *Sink) BoundsForRange(r ui.TextInputRange) (ui.Rect, ui.TextInputRange, bool) {
	if !s.active() {
		return ui.Rect{}, ui.TextInputRange{}, false
	}
	_, actual := s.TextForRange(r)
	return ui.Rect{X: 4, Y: 4, W: 1, H: 16}, actual, true
}

func (s *Sink) IndexForPoint(ui.Point) (int, bool) { return s.selection.End, s.active() }
