package textoutput

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

const maxRelayFields = 4

// relayDocument pairs a bounded editor value with a UTF-16 selection.
// Marked text is volatile and cannot be treated as an editor commit.
type relayDocument struct {
	value                      string
	start, length              int
	marked                     string
	composing, unreadableValue bool
}

type relayEditor interface {
	same(relayEditor) bool
	read() (relayDocument, error)
	verifyDraft(int, string) bool
	remove(relayDocument, relayDocument, string, relayEditor, relayDocument) bool
	insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (delivered, clipboardHandled bool)
	close()
}

type relayField struct {
	editor           relayEditor
	before, current  relayDocument
	known, readable  bool
	early, confirmed bool
	draft, commit    string
}

type relayTarget struct {
	fields     []*relayField
	focus      *relayField
	incomplete bool
}

type DictationRelayResult struct {
	Text             string
	Observed         bool
	Delivered        bool
	ClipboardHandled bool
}

func (r *relayTarget) observe(ctx context.Context, focus relayEditor, released bool) {
	r.focus = nil
	if focus != nil {
		for _, field := range r.fields {
			if field.editor.same(focus) {
				focus.close()
				r.focus = field
				break
			}
		}
		if r.focus == nil {
			if released || len(r.fields) == maxRelayFields {
				focus.close()
				r.incomplete = true
			} else {
				r.focus = &relayField{editor: focus}
				r.fields = append(r.fields, r.focus)
			}
		}
	}
	for _, field := range r.fields {
		doc, err := field.editor.read()
		if ctx.Err() != nil {
			return
		}
		field.readable = err == nil
		if !field.readable {
			continue
		}
		field.current = doc
		if field == r.focus && !field.known && !released && !doc.composing {
			field.before, field.known = doc, true
		}
		if !field.known {
			continue
		}
		if field.commit != "" {
			field.confirmed = field.confirmsDraft()
			continue
		}
		switch {
		case !released && doc.composing:
			field.draft = ""
			if doc.start == field.before.start && doc.length <= 256 {
				field.draft = doc.marked
			}
		case !doc.composing && field.confirmsDraft() && ctx.Err() == nil:
			// Focus loss can commit a composition before physical key-up.
			field.commit, field.early, field.confirmed = field.draft, !released, true
		case !released && field == r.focus && !doc.composing && relayUnchanged(field.before, doc):
			// A click can move the caret without changing the document.
			if doc.start != field.before.start || doc.length != field.before.length {
				field.draft = ""
			}
			field.before = doc
		}
	}
}

func (f *relayField) matchesCommit(text string) bool {
	if !f.known || !f.readable || f.current.composing || strings.TrimSpace(text) == "" {
		return false
	}
	if f.before.unreadableValue || f.current.unreadableValue || f.current.length != 0 {
		return false
	}
	added := utf16.Encode([]rune(text))
	// Without an observed composition, also require the IME's resulting caret.
	if text != f.draft && f.current.start != f.before.start+len(added) {
		return false
	}
	return relayReplacementValueMatches(f.before, f.current, added)
}

func (f *relayField) confirmsDraft() bool {
	if f.current.composing || strings.TrimSpace(f.draft) == "" {
		return false
	}
	if f.before.unreadableValue || f.current.unreadableValue {
		return f.editor.verifyDraft(f.before.start, f.draft)
	}
	return f.matchesCommit(f.draft)
}

func relayUnchanged(before, after relayDocument) bool {
	return !before.unreadableValue && !after.unreadableValue && before.value == after.value
}

func relayReplacementValueMatches(before, after relayDocument, added []uint16) bool {
	source := utf16.Encode([]rune(before.value))
	at, end := before.start, before.start+before.length
	if at < 0 || end < at || end > len(source) {
		return false
	}
	next := utf16.Encode([]rune(after.value))
	afterEnd := at + len(added)
	return afterEnd <= len(next) && slices.Equal(next[:at], source[:at]) &&
		slices.Equal(next[at:afterEnd], added) && slices.Equal(next[afterEnd:], source[end:])
}

func (r *relayTarget) settle(fallback string, write, keep bool) DictationRelayResult {
	result := DictationRelayResult{Text: fallback}
	var committed *relayField
	var committedText string
	uncertain := r.incomplete
	for _, field := range r.fields {
		text := field.commit
		if text == "" && field.matchesCommit(fallback) {
			text = fallback
		}
		switch {
		case text != "":
			uncertain = uncertain || committed != nil
			if committed == nil || field == r.focus {
				committedText, committed = text, field
			}
		case !field.known || !field.readable || field.current.composing || !relayUnchanged(field.before, field.current):
			uncertain = true
		}
	}
	if committed != nil {
		if !committed.early || fallback == "" || fallback == committedText {
			result.Text, result.Observed = committedText, true
		}
		if committed == r.focus && (committed.matchesCommit(committedText) || (committed.readable && committed.confirmed)) {
			result.Delivered = result.Text == committedText
			return result
		}
	}
	if !write || uncertain || r.focus == nil || validateText(result.Text) != nil ||
		strings.TrimSpace(result.Text) == "" {
		return result
	}
	destination := r.focus
	if committed != nil {
		// Chosen text in the original field may include styling. Only a
		// verified insertion at a collapsed caret can be removed safely.
		if committed.before.length != 0 || committed.before.unreadableValue || committed.current.unreadableValue || !committed.matchesCommit(committedText) ||
			!committed.editor.remove(committed.before, committed.current, committedText, destination.editor, destination.current) {
			return result
		}
	}
	// A native IME can settle while the paste transaction materializes the
	// clipboard. Revalidate the observed source documents before posting.
	pasteAllowed := func() bool {
		for _, field := range r.fields {
			actual, err := field.editor.read()
			if err != nil || actual.composing {
				return false
			}
			expected := field.current
			if field == committed {
				expected = field.before // remove already verified the rollback
			}
			if !relayUnchanged(expected, actual) || (field == destination && actual != expected) {
				return false
			}
		}
		return true
	}
	result.Delivered, result.ClipboardHandled = destination.editor.insert(destination.current, result.Text, keep, pasteAllowed)
	return result
}

// DictationRelay observes at most four fields during one physical press.
// Stop freezes observation and Done joins its worker. After Done, the owner
// may read the receipt, settle it once, and must close the retained fields.
type DictationRelay struct {
	target  relayTarget
	capture func(int32) (relayEditor, bool)
	stop    context.CancelFunc
	done    chan struct{}
	settled bool
}

func ObserveDictationRelay(released func() bool, draft func(string), eligible func(bool)) *DictationRelay {
	pid, _ := frontmostProcessID()
	return observeDictationRelay(pid, captureRelayEditor, released, draft, eligible)
}

func observeDictationRelay(pid int32, capture func(int32) (relayEditor, bool), released func() bool, draft func(string), eligible func(bool)) *DictationRelay {
	ctx, cancel := context.WithCancel(context.Background())
	r := &DictationRelay{capture: capture, stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		pinned := pid
		if pinned <= 0 {
			r.target.incomplete = true
		}
		for ctx.Err() == nil {
			up := released()
			editor, safe := capture(pinned)
			if pinned != 0 && (up || editor == nil) {
				r.target.incomplete = true
			}
			pinned = 0
			r.target.observe(ctx, editor, up)
			if !up && ctx.Err() == nil {
				if eligible != nil {
					eligible(safe)
				}
				if draft != nil {
					text := ""
					if field := r.target.focus; field != nil && field.readable && field.known && field.current.composing {
						text = field.current.marked
					}
					draft(text)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return r
}

func (r *DictationRelay) Stop() { r.stop() }

func (r *DictationRelay) Done() <-chan struct{} { return r.done }

// Observed is a press-scoped result obtained before observation was retired.
func (r *DictationRelay) Observed() bool {
	for _, field := range r.target.fields {
		if field.commit != "" && !field.early {
			return true
		}
	}
	return false
}

// Settle is called by the owner after Done. The latest press may revalidate
// live fields; a superseded press uses only its frozen evidence.
func (r *DictationRelay) Settle(fallback string, current, keep bool) DictationRelayResult {
	if r.settled {
		return DictationRelayResult{}
	}
	r.settled = true
	if !current || r.target.focus == nil {
		return r.target.settle(fallback, false, false)
	}
	final := r.target.focus
	selection := final.current
	editor, _ := r.capture(0)
	if editor == nil || !final.editor.same(editor) {
		if editor != nil {
			editor.close()
		}
		r.target.focus = nil
		return r.target.settle(fallback, false, false)
	}
	r.target.observe(context.Background(), editor, true)
	sameSelection := final.current.start == selection.start && final.current.length == selection.length
	return r.target.settle(fallback, sameSelection, keep)
}

func (r *DictationRelay) Close() {
	for _, field := range r.target.fields {
		field.editor.close()
	}
	r.target = relayTarget{}
}
