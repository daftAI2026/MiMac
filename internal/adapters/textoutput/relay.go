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
	value                                           string
	start, length                                   int
	marked                                          string
	composing, unreadableValue, unreadableSelection bool
}

type relayEditor interface {
	same(relayEditor) bool
	read() (relayDocument, error)
	verifyDraft(int, string) bool
	remove(relayDocument, relayDocument, string, relayEditor, relayDocument) bool
	insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (delivered, clipboardHandled bool)
	close()
}

type relayInput struct {
	keys, pointers uint32
	known          bool
}

func readRelayInput(editor relayEditor) relayInput {
	if counter, ok := editor.(interface{ inputCounters() (uint32, uint32) }); ok {
		keys, pointers := counter.inputCounters()
		return relayInput{keys: keys, pointers: pointers, known: true}
	}
	return relayInput{}
}

type relayField struct {
	editor                             relayEditor
	before, current                    relayDocument
	known, readable                    bool
	confirmed                          bool
	unattributedEdit                   bool
	finalOnly, invalidated             bool
	draft, commit                      string
	anchorInput, lastInput, draftInput relayInput
	inferred                           bool
}

type relayTarget struct {
	fields         []*relayField
	focus          *relayField
	incomplete     bool
	lastFocus, gap *relayField
	gapDocument    relayDocument
	gapInput       relayInput
	frozen         bool
	diagnostic     RelayDiagnostic
}

type DictationRelayResult struct {
	Text             string
	Observed         bool
	Delivered        bool
	ClipboardHandled bool
	Delivery         DeliveryStatus
	Diagnostic       RelayDiagnostic
	Suffix           SuffixStatus
}

func (r *relayTarget) observe(ctx context.Context, focus relayEditor, released bool) {
	r.observeFocus(ctx, focus, released, false)
}

func (r *relayTarget) noteGap() {
	if r.gap != nil {
		return
	}
	last := r.lastFocus
	if last == nil || !last.known || !last.readable || last.current.composing ||
		last.current.unreadableValue || !last.lastInput.known {
		r.incomplete = true
		return
	}
	r.gap, r.gapDocument, r.gapInput = last, last.current, last.lastInput
}

func (r *relayTarget) observeFocus(ctx context.Context, focus relayEditor, released, admitFinal bool) {
	previous := r.lastFocus
	r.focus = nil
	if focus != nil {
		for _, field := range r.fields {
			if !field.invalidated && field.editor.same(focus) {
				focus.close()
				r.focus = field
				break
			}
		}
		if r.focus == nil {
			if !released && len(r.fields) == maxRelayFields {
				// Reuse capacity only for a destroyed editor with no recorded commit.
				// It may have received text before disappearing, so never infer
				// absence of a native write across this gap.
				for i, field := range r.fields {
					if field.invalidated && field.commit == "" {
						field.editor.close()
						r.fields = slices.Delete(r.fields, i, i+1)
						r.incomplete = true
						break
					}
				}
			}
			if (released && !admitFinal) || len(r.fields) == maxRelayFields {
				focus.close()
				r.incomplete = true
			} else {
				r.focus = &relayField{editor: focus, finalOnly: released}
				r.fields = append(r.fields, r.focus)
			}
		}
	}
	if r.focus == nil {
		r.noteGap()
	}
	for _, field := range r.fields {
		if field.invalidated {
			continue
		}
		input := readRelayInput(field.editor)
		doc, err := field.editor.read()
		after := readRelayInput(field.editor)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.diagnostic.block("read_failed", err)
			if field == r.focus {
				r.noteGap()
			}
			field.readable = false
			if editor, ok := field.editor.(interface{ invalidated(error) bool }); ok {
				field.invalidated = editor.invalidated(err)
			}
			continue
		}
		focused := field == r.focus
		if focused && r.gap != nil {
			r.incomplete = r.incomplete || field != r.gap || doc != r.gapDocument || input != r.gapInput || input != after
			r.gap = nil
		}
		field.readable, field.current, field.lastInput = true, doc, after
		if focused {
			r.lastFocus = field
			r.diagnostic.field(field, r.fields)
			if r.diagnostic.DraftPhase == "" {
				r.diagnostic.DraftPhase = "baseline"
			}
			if doc.composing {
				r.diagnostic.DraftPhase = "marked"
				r.diagnostic.DraftUTF16 = doc.length
			}
		}
		stableInput := input == after
		if focused && !field.known && (!released || field.finalOnly) && !doc.composing {
			field.before, field.known = doc, true
			// Quartz key counters omit autorepeats. Reject a baseline
			// taken while a physical non-modifier key is already held.
			if held, ok := field.editor.(interface{ userKeyHeld() bool }); stableInput && (!ok || !held.userKeyHeld()) {
				field.anchorInput = input
			}
		}
		if !field.known {
			continue
		}
		// An exact anchored marked span provides evidence even after focus
		// moves. Inference from AXValue alone needs uninterrupted focus and
		// matching hardware input counters bracketing the observation.
		direct := !r.frozen && !r.incomplete && r.gap == nil && !field.finalOnly && focused &&
			previous == field && stableInput && input.known && input == field.anchorInput && !field.unattributedEdit
		exactDraft := stableInput && (!input.known || (field.draftInput.known && field.draftInput.keys == input.keys))
		insertion := ""
		if direct && (field.commit == "" || released) {
			insertion = field.anchoredInsertion()
		}
		switch {
		case field.commit != "":
			if insertion != "" && insertion != field.commit {
				field.commit, field.inferred = insertion, true
			}
			field.confirmed = field.matchesCommit(field.commit) || (exactDraft && field.commit == field.draft && field.confirmsDraft())
		case doc.composing:
			field.draft = ""
			if doc.start == field.before.start && doc.length <= 256 && stableInput {
				field.draft, field.draftInput = doc.marked, input
			}
		case exactDraft && field.confirmsDraft():
			field.commit, field.confirmed = field.draft, true
		case insertion != "":
			field.commit, field.confirmed, field.inferred = insertion, true, true
		case !released && focused:
			switch {
			case relayUnchanged(field.before, doc):
				if doc.start != field.before.start || doc.length != field.before.length {
					field.draft = ""
				}
				field.before = doc
			case !field.before.unreadableValue && !doc.unreadableValue:
				// Rebase a later marked span. The earlier edit provides
				// neither a transcript nor evidence of no commit.
				field.before, field.draft, field.unattributedEdit = doc, "", true
			}
		}
	}
}

func (f *relayField) anchoredInsertion() string {
	before, after := f.before, f.current
	if before.unreadableValue || after.unreadableValue || after.composing ||
		after.length != 0 || before.value == after.value || after.start <= before.start {
		return ""
	}
	units := utf16.Encode([]rune(after.value))
	if before.start < 0 || after.start > len(units) {
		return ""
	}
	added := units[before.start:after.start]
	text := string(utf16.Decode(added))
	if strings.TrimSpace(text) == "" || !slices.Equal(added, utf16.Encode([]rune(text))) ||
		!relayReplacementValueMatches(before, after, added) {
		return ""
	}
	return text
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

// A commit already verified in this field can survive a user edit after
// its anchored text. This receipt never authorizes off-focus deletion.
func (f *relayField) commitStillAtAnchor() bool {
	if !f.readable || f.current.composing || f.before.unreadableValue || f.current.unreadableValue {
		return false
	}
	before := utf16.Encode([]rune(f.before.value))
	at := f.before.start
	if at < 0 || at > len(before) {
		return false
	}
	actual := utf16.Encode([]rune(f.current.value))
	added := utf16.Encode([]rune(f.commit))
	end := at + len(added)
	return end <= len(actual) && slices.Equal(actual[:at], before[:at]) &&
		slices.Equal(actual[at:end], added)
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

// DictationEditorEvidence distinguishes an observed commit from a verified
// absence of edits and an editor whose result cannot be attributed.
type DictationEditorEvidence uint8

const (
	DictationEditorUnobserved DictationEditorEvidence = iota
	DictationEditorCommitted
	DictationEditorNoCommit
)

func (r *relayTarget) evidence() DictationEditorEvidence {
	for _, field := range r.fields {
		if field.commit != "" {
			return DictationEditorCommitted
		}
	}
	if r.incomplete || r.gap != nil || r.focus == nil {
		return DictationEditorUnobserved
	}
	for _, field := range r.fields {
		if !field.unchanged(false) {
			return DictationEditorUnobserved
		}
	}
	// A readably empty field, or a documented switch with all fields
	// unchanged, provides negative evidence. An opaque AXValue never does.
	if r.focus.current.value == "" || len(r.fields) > 1 {
		return DictationEditorNoCommit
	}
	// Consecutive presses can start with prior text. Require the original
	// readable caret and hardware input counters to match before recovering.
	f := r.focus
	if !f.finalOnly && f.before.length == 0 && !f.before.unreadableSelection && f.before == f.current &&
		f.anchorInput.known && f.anchorInput == f.lastInput {
		return DictationEditorNoCommit
	}
	return DictationEditorUnobserved
}

func (f *relayField) unchanged(allowOpaque bool) bool {
	if !f.known || !f.readable || f.current.composing || f.unattributedEdit {
		return false
	}
	return relayUnchanged(f.before, f.current) ||
		(allowOpaque && f.before.unreadableValue && !f.before.unreadableSelection && f.current == f.before)
}

func (r *relayTarget) settle(fallback string, write, keep, receiverStopped bool) DictationRelayResult {
	result := DictationRelayResult{Text: fallback, Delivery: DeliveryBlockedBeforeSend, Diagnostic: r.diagnostic}
	if receiverStopped && strings.TrimSpace(fallback) != "" {
		if partial, ok := r.settleStoppedPartial(fallback, write, keep); ok {
			return partial
		}
	}
	var committed *relayField
	var committedText string
	uncertain := r.incomplete || r.gap != nil
	// A confirmed receiver stop can recover into the same opaque field if
	// its identity and selection still match. Any other unverified field
	// might already own a commit, so delivery requires readable evidence.
	opaque := receiverStopped && len(r.fields) == 1
	for _, field := range r.fields {
		switch {
		case field.commit != "" && field.inferred && (receiverStopped || !write):
			uncertain = true
		case field.commit != "":
			uncertain = uncertain || committed != nil || field.unattributedEdit
			if committed == nil || field == r.focus {
				committedText, committed = field.commit, field
			}
		case !(field == r.focus && field.finalOnly && field.known && field.readable && field.current == field.before) && !field.unchanged(opaque):
			uncertain = true
		}
	}
	if committed != nil {
		result.Text, result.Observed = committedText, true
		result.Diagnostic.DraftPhase = "committed"
		if committed.inferred {
			result.Diagnostic.DraftPhase = "anchored_change"
		}
		result.Diagnostic.DraftUTF16 = len(utf16.Encode([]rune(committedText)))
		if committed == r.focus {
			result.Delivered = (committed.readable && committed.confirmed) || committed.commitStillAtAnchor()
			// A verified native commit is already sent even if the user later edits it.
			result.Delivery = DeliverySentUnverified
			if result.Delivered {
				result.Delivery = DeliveryConfirmedInserted
			}
			return result
		}
	}
	var block string
	switch {
	case !write:
		block = "session_ineligible"
	case uncertain:
		block = "unverified_origin"
	case r.focus == nil:
		block = "no_focus"
	case strings.TrimSpace(result.Text) == "":
		block = "no_attributable_text"
	case validateText(result.Text) != nil:
		block = "invalid_text"
	}
	if block != "" {
		result.Diagnostic.block(block, nil)
		return result
	}

	destination := r.focus
	if committed != nil {
		// Chosen text in the original field may include styling. Only a
		// verified insertion at a collapsed caret can be removed safely.
		if committed.inferred || destination.finalOnly || committed.before.length != 0 || committed.before.unreadableValue || committed.current.unreadableValue || !committed.matchesCommit(committedText) ||
			!committed.editor.remove(committed.before, committed.current, committedText, destination.editor, destination.current) {
			result.Diagnostic.block("source_commit_retained", nil)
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
			if field == destination {
				if actual != expected {
					return false
				}
			} else if !relayUnchanged(expected, actual) {
				return false
			}
		}
		return true
	}
	// A stopped receiver's whole fallback is owned only when every tracked
	// field proves there was no commit. Opaque reads still use relay policy.
	owned := receiverStopped && committed == nil
	for _, field := range r.fields {
		owned = owned && field.readable && !field.current.unreadableValue && !field.current.unreadableSelection
	}
	deliverRelayText(&result, destination.editor, destination.current, result.Text, keep, pasteAllowed, owned)
	return result
}

func deliverRelayText(result *DictationRelayResult, destination relayEditor, expected relayDocument, text string, keep bool, pasteAllowed func() bool, owned bool) {
	if editor, ok := destination.(interface {
		deliver(relayDocument, string, bool, func() bool, bool) (DeliveryStatus, bool, error)
	}); ok {
		status, clipboard, err := editor.deliver(expected, text, keep, pasteAllowed, owned)
		result.Delivery, result.ClipboardHandled = status, clipboard
		result.Delivered = status == DeliveryConfirmedInserted
		result.Diagnostic.block(deliveryBlock(err), err)
	} else {
		result.Delivered, result.ClipboardHandled = destination.insert(expected, text, keep, pasteAllowed)
		if result.Delivered {
			result.Delivery = DeliveryConfirmedInserted
		}
	}
}

// DictationRelay observes at most four fields during one physical press.
// Stop freezes observation and Done joins its worker. After Done, the owner
// may read the receipt, settle it once, and must close the retained fields.
type DictationRelay struct {
	target          relayTarget
	detailedCapture bool
	capture         func(int32) (relayEditor, bool)
	stop            context.CancelFunc
	done            chan struct{}
	settled         bool
}

func ObserveDictationRelay(released func() bool, draft func(string), eligible func(bool)) *DictationRelay {
	pid, _ := frontmostProcessID()
	return startDictationRelay(pid, captureRelayEditor, released, draft, eligible, true)
}

func observeDictationRelay(pid int32, capture func(int32) (relayEditor, bool), released func() bool, draft func(string), eligible func(bool)) *DictationRelay {
	return startDictationRelay(pid, capture, released, draft, eligible, false)
}

func startDictationRelay(pid int32, capture func(int32) (relayEditor, bool), released func() bool, draft func(string), eligible func(bool), detailed bool) *DictationRelay {
	ctx, cancel := context.WithCancel(context.Background())
	r := &DictationRelay{capture: capture, stop: cancel, done: make(chan struct{}), detailedCapture: detailed}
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
			editor, safe := r.captureAt(pinned, !up && pinned != 0)
			if !up && (!safe || released()) && eligible != nil && ctx.Err() == nil {
				eligible(false)
			}
			if pinned != 0 && (up || editor == nil) {
				r.target.incomplete = true
			}
			pinned = 0
			up = up || released()
			r.target.observe(ctx, editor, up)
			if !up && !released() && ctx.Err() == nil && safe {
				if field := r.target.focus; field == nil || !field.readable || !field.known {
					safe = false
				} else if focused, ok := field.editor.(interface{ stillFocused() bool }); ok {
					safe = focused.stillFocused()
				}
				if eligible != nil {
					eligible(safe)
				}
				if draft != nil && safe && !released() && ctx.Err() == nil {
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

func (r *DictationRelay) captureAt(pid int32, prepare bool) (relayEditor, bool) {
	if !r.detailedCapture {
		return r.capture(pid)
	}
	editor, safe, code, err := captureRelayEditorDetailed(pid, prepare)
	if editor == nil || err != nil {
		if code == "editable" {
			code = "renderer_prepare_failed"
		}
		r.target.diagnostic.block(code, err)
	}
	switch code {
	case "protected_input", "explicit_deny", "target_changed", "permission":
		r.target.incomplete = true
	}
	return editor, safe
}

func (r *DictationRelay) Stop() { r.stop() }

func (r *DictationRelay) Done() <-chan struct{} { return r.done }

// Evidence reads the frozen observation after Done.
func (r *DictationRelay) Evidence() DictationEditorEvidence { return r.target.evidence() }

type DictationRelayDelivery struct {
	Allowed, KeepClipboard, ReceiverStopped bool
}

// Settle is called by the owner after Done. The latest press may revalidate
// live fields; a superseded press uses only its frozen evidence.
func (r *DictationRelay) Settle(fallback string, delivery DictationRelayDelivery) DictationRelayResult {
	if r.settled {
		return DictationRelayResult{}
	}
	r.settled = true
	if delivery.Allowed {
		// Bind the final field and selection when text is ready. A field
		// observed earlier in the press can regain focus while recognition
		// finishes. After a confirmed receiver stop a new destination may
		// accept fallback text if earlier fields prove no prior commit.
		r.target.frozen = true
		editor, _ := r.captureAt(0, false)
		admitFinal := delivery.ReceiverStopped && strings.TrimSpace(fallback) != "" && len(r.target.fields) != 0
		r.target.observeFocus(context.Background(), editor, true, admitFinal)
	}
	return r.target.settle(fallback, delivery.Allowed, delivery.KeepClipboard, delivery.ReceiverStopped)
}

func (r *DictationRelay) Close() {
	for _, field := range r.target.fields {
		field.editor.close()
	}
	r.target = relayTarget{}
}
