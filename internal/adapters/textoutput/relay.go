// [INPUT] 原始目标、提交证据与备用结果
// [OUTPUT] 隔离原框历史回读、中转交付和手动取回
// [POS] 输入法定稿的归属判定与交付。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	maxRelayFields          = 4
	axErrorInvalidUIElement = -25202
)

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
	sameProcess(relayEditor) bool
	read() (relayDocument, error)
	verifyDraft(int, string) bool
	remove(relayDocument, relayDocument, string, relayEditor, relayDocument, relayInput) bool
	insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (delivered, clipboardHandled bool)
	close()
}

type relayInput struct {
	keys, pointers uint32
	known          bool
}

// relayPressAnchor freezes the process launch, focused window, and input
// counters from the first capture of one physical press. A later field may
// only replace an invalid reference when it still matches that origin.
type relayPressAnchor interface {
	sameProcess(relayEditor) bool
	sameWindow(relayEditor) bool
	startInput() relayInput
	currentInput() relayInput
	currentWindowMatches() bool
	close()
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
	stableBaselineSamples              uint8
	draft, commit                      string
	anchorInput, lastInput, draftInput relayInput
	inferred                           bool
	finalPunctuation                   bool
	draftSeenFocused                   bool
}

type relayTarget struct {
	recovery                             *ClipboardGuard
	fields                               []*relayField
	focus                                *relayField
	incomplete                           bool
	lastFocus, gap                       *relayField
	gapDocument                          relayDocument
	gapInput                             relayInput
	handoffPID                           int32
	observationPID                       int32
	handoffReadOnly                      bool // a recovered AX gap cannot establish authority to edit
	handoffInput                         relayInput
	pressAnchor                          relayPressAnchor
	pressAnchorUntrusted                 bool
	frozen                               bool
	clearStaleMark, recoverAcrossEditors bool
	history                              relayHistory
	diagnostic                           RelayDiagnostic
}

type DictationRelayResult struct {
	Text             string
	Observed         bool
	HistoryOnly      bool
	Delivered        bool
	ClipboardHandled bool
	Delivery         DeliveryStatus
	Diagnostic       RelayDiagnostic
	Suffix           SuffixStatus
}

func (r *relayTarget) observesHandoff() bool { return r.clearStaleMark || r.recoverAcrossEditors }

func (r *relayTarget) verifyPressAnchor(editor relayEditor) {
	if r.pressAnchor == nil || r.pressAnchorUntrusted {
		return
	}
	start, current := r.pressAnchor.startInput(), r.pressAnchor.currentInput()
	if !start.known || !current.known || current != start {
		r.pressAnchorUntrusted = true
		return
	}
	if editor == nil {
		if !r.pressAnchor.currentWindowMatches() {
			r.pressAnchorUntrusted = true
		}
		return
	}
	input := readRelayInput(editor)
	if !input.known || input != start || !r.pressAnchor.sameProcess(editor) || !r.pressAnchor.sameWindow(editor) {
		r.pressAnchorUntrusted = true
	}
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

// A delayed first editor or a replacement for a destroyed control may
// establish a fresh observation. Never carry a document across references,
// infer absence of an earlier write, or use this to move text.
func (r *relayTarget) canReanchor(f *relayField) bool {
	if !r.incomplete || r.observationPID == 0 || r.observesHandoff() || r.gap != nil ||
		r.pressAnchor == nil || r.pressAnchorUntrusted || !r.pressAnchor.sameProcess(f.editor) ||
		!r.pressAnchor.sameWindow(f.editor) || f.stableBaselineSamples < 2 {
		return false
	}
	startInput := r.pressAnchor.startInput()
	if !startInput.known || readRelayInput(f.editor) != startInput || f.anchorInput != startInput || f.lastInput != startInput {
		return false
	}
	owner, ok := f.editor.(interface{ processID() int32 })
	if !ok || owner.processID() != r.observationPID {
		return false
	}
	scope, ok := f.editor.(relayEditorScope)
	if !ok {
		return false
	}
	for _, old := range r.fields {
		if old != f && (!old.invalidated || old.commit != "" || !scope.sameWindow(old.editor) ||
			!r.pressAnchor.sameProcess(old.editor) || !r.pressAnchor.sameWindow(old.editor)) {
			return false
		}
	}
	return true
}

func (r *relayTarget) observeFocus(ctx context.Context, focus relayEditor, released, admitFinal bool) {
	previous := r.lastFocus
	r.focus = nil
	if !r.bindHistory(focus) {
		if focus != nil {
			focus.close()
		}
		return
	}
	r.verifyPressAnchor(focus)
	if r.pressAnchorUntrusted && r.history.field == nil && !r.observesHandoff() {
		r.rejectHistory("unverified_press")
		if focus != nil {
			focus.close()
		}
		return
	}
	if focus != nil && r.focus == nil {
		for _, field := range r.fields {
			if !field.invalidated && field.editor.same(focus) {
				focus.close()
				r.focus = field
				break
			}
		}
		if r.focus == nil {
			// Check before retiring a reference, even when the oldest
			// destroyed field is about to leave the bounded set.
			if r.observationPID != 0 && previous != nil {
				if scope, ok := previous.editor.(relayEditorScope); !ok || !scope.sameWindow(focus) {
					r.observationPID = 0
				}
			}
			if !released && len(r.fields) == maxRelayFields {
				// Reuse capacity only for a destroyed editor with no recorded commit.
				// It may have received text before disappearing, so never infer
				// absence of a native write across this gap.
				for i, field := range r.fields {
					if field.invalidated && field.commit == "" && !(i == 0 && r.recoverAcrossEditors) {
						if field == r.lastFocus {
							r.lastFocus = nil
							r.observationPID = 0
						}
						field.editor.close()
						r.fields = slices.Delete(r.fields, i, i+1)
						r.incomplete = true
						break
					}
				}
			}
			// Between release and the native commit, a second field can
			// provide a baseline for an insert while the first is composing.
			// Settlement alone can never establish this transition.
			if r.observesHandoff() && released && !admitFinal && !r.frozen && !r.incomplete && r.gap == nil && len(r.fields) == 1 {
				admitFinal = previous == r.fields[0] && previous.trackedMark()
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
	if previous != nil && previous != r.focus {
		previous.stableBaselineSamples = 0
	}
	if r.focus == nil && r.handoffPID == 0 {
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
			if field == r.history.field {
				if relayInvalidElement(err) {
					r.retireHistory("invalid_element")
					continue
				}
				if errors.Is(err, ErrSecureInput) || errors.Is(err, ErrPermissionDenied) || errors.Is(err, ErrProtectionUnknown) {
					r.rejectHistory("protected")
					continue
				}
			}
			if field == r.focus {
				r.noteGap()
			}
			field.readable = false
			field.stableBaselineSamples = 0
			if editor, ok := field.editor.(interface{ invalidated(error) bool }); ok {
				field.invalidated = editor.invalidated(err)
				if field.invalidated {
					r.diagnostic.Invalidated++
				}
			}
			continue
		}
		focused := field == r.focus
		if focused && r.handoffPID != 0 {
			owner, hasPID := field.editor.(interface{ processID() int32 })
			r.incomplete = r.incomplete || !hasPID || owner.processID() != r.handoffPID ||
				input != r.handoffInput || input != after
			r.handoffPID = 0
		}
		if focused && r.gap != nil {
			r.incomplete = r.incomplete || field != r.gap || doc != r.gapDocument || input != r.gapInput || input != after
			r.gap = nil
		}
		prior, readable := field.current, field.readable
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
			if field.finalOnly {
				r.incomplete = true
			}
			continue
		}
		baselineSample := focused && stableInput && input.known && input == field.anchorInput &&
			!field.unattributedEdit && !doc.composing && !doc.unreadableValue && !doc.unreadableSelection &&
			doc == field.before && (!readable || prior == field.before)
		if !released {
			if baselineSample {
				if field.stableBaselineSamples < 2 {
					field.stableBaselineSamples++
				}
			} else {
				field.stableBaselineSamples = 0
			}
		}
		if focused {
			r.sampleHistory(field, input, released)
			if r.history.ended || r.history.retired || r.history.changed {
				continue
			}
		}
		// An exact anchored marked span provides evidence even after focus
		// moves. Inference from AXValue alone needs uninterrupted focus and
		// matching hardware input counters bracketing the observation.
		continuous := !r.frozen && r.gap == nil && focused &&
			previous == field && stableInput && input.known && input == field.anchorInput && !field.unattributedEdit
		reanchored := continuous && released && !doc.unreadableSelection && r.canReanchor(field)
		direct := continuous && (!r.incomplete || reanchored)
		exactDraft := stableInput && (!input.known || (field.draftInput.known && field.draftInput.keys == input.keys))
		insertion := ""
		if direct && (field.commit == "" || released) {
			insertion = field.anchoredInsertion()
			if reanchored && insertion != "" {
				r.diagnostic.Reanchored = true
			}
		}
		if field.finalOnly && !r.frozen {
			// This is observation only. Require the same source draft, no
			// competing edit and an actual change after the new baseline.
			source := r.fields[0]
			if !focused || !source.trackedMark() || source.draftInput.keys != input.keys ||
				!stableInput || input != field.anchorInput || doc.composing || field.before.length != 0 ||
				(doc != field.before && !strings.HasPrefix(insertion, source.draft)) {
				r.incomplete = true
				continue
			}
		}
		switch {
		case field.commit != "":
			if insertion != "" && insertion != field.commit {
				field.commit, field.inferred = insertion, true
				field.finalPunctuation = false
			}
			field.confirmed = field.matchesCommit(field.commit) || (exactDraft && field.commit == field.draft && field.confirmsDraft())
		case doc.composing:
			field.draft = ""
			if stableInput {
				field.recordDraft(doc, input, focused)
			}
		case exactDraft && field.confirmsDraft():
			field.commit, field.confirmed = field.draft, true
		case insertion != "":
			field.commit, field.confirmed, field.inferred = insertion, true, true
		case r.observesHandoff() && released && !focused && field.draftSeenFocused && exactDraft && input.known && !field.unattributedEdit &&
			!r.incomplete && r.gap == nil && r.focus != nil:
			// Both editors are already tracked with their own window identity.
			// Only a complete original composition can establish this late
			// punctuation edit while focus is in another window of that app.
			if field.editor.sameProcess(r.focus.editor) {
				if final := field.punctuatedDraftCommit(); final != "" {
					field.commit, field.confirmed, field.finalPunctuation = final, true, true
				}
			}
		case !released && focused:
			switch {
			case relayUnchanged(field.before, doc):
				if doc.start != field.before.start || doc.length != field.before.length {
					field.draft = ""
					field.draftSeenFocused = false
				}
				field.before = doc
			case !field.before.unreadableValue && !doc.unreadableValue:
				// Rebase a later marked span. The earlier edit provides
				// neither a transcript nor evidence of no commit.
				field.before, field.draft, field.unattributedEdit = doc, "", true
				field.draftSeenFocused = false
			}
		}
	}
}

func (f *relayField) recordDraft(doc relayDocument, input relayInput, focused bool) {
	if doc.start == f.before.start && doc.length <= 256 {
		f.draft, f.draftInput = doc.marked, input
		complete := doc.marked != "" && doc.length == len(utf16.Encode([]rune(doc.marked)))
		f.draftSeenFocused = complete && (f.draftSeenFocused || focused)
	}
}

// A text notification can arrive just before the origin commits on focus loss.
// Read that retained editor before asking the new foreground app for its focus.
// The normal observation and settlement still verify every editor before writing.
func (f *relayField) refreshOriginDraft(ctx context.Context) {
	if ctx.Err() != nil || f.invalidated || !f.draftSeenFocused || f.commit != "" || f.unattributedEdit {
		return
	}
	input := readRelayInput(f.editor)
	if !input.known || !f.draftInput.known || input.keys != f.draftInput.keys {
		return
	}
	doc, err := f.editor.read()
	if err == nil && doc.composing && doc.marked != "" && ctx.Err() == nil && input == readRelayInput(f.editor) {
		f.recordDraft(doc, input, false)
	}
}

func (f *relayField) anchoredInsertion() string {
	text, settled := relayDelta(f.before, f.current)
	if !settled {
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
	end := f.before.start + len(added)
	if text != f.draft && f.current.start != end &&
		!(f.finalPunctuation && text == f.commit && f.current.start == end-1) {
		return false
	}
	return relayReplacementValueMatches(f.before, f.current, added)
}

func (f *relayField) punctuatedDraftCommit() string {
	before, after := f.before, f.current
	if f.draft == "" || before.unreadableValue || after.unreadableValue || before.length != 0 || after.length != 0 {
		return ""
	}
	units := utf16.Encode([]rune(after.value))
	end := before.start + len(units) - len(utf16.Encode([]rune(before.value)))
	if before.start < 0 || end <= before.start || end > len(units) ||
		(after.start != end && after.start != end-1) || units[end-1] != '。' {
		return ""
	}
	added := units[before.start:end]
	if !relayReplacementValueMatches(before, after, added) {
		return ""
	}
	text := string(utf16.Decode(added))
	// Compare the complete observed speech, allowing a comma to move and a
	// terminal full stop to be appended when the IME finalizes the field.
	words := func(value string) string {
		return strings.ReplaceAll(strings.TrimSuffix(value, "。"), "，", "")
	}
	if draft := words(f.draft); draft == "" || draft != words(text) {
		return ""
	}
	return text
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
	if result, only := r.historyReceipt(false); only {
		if result.Observed {
			return DictationEditorCommitted
		}
		return DictationEditorUnobserved
	}
	for _, field := range r.fields {
		if field.commit != "" {
			return DictationEditorCommitted
		}
	}
	if r.incomplete || r.gap != nil || r.focus == nil || r.handoffReadOnly {
		return DictationEditorUnobserved
	}
	for _, field := range r.fields {
		if field.finalOnly || !field.unchanged(false) {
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

func (f *relayField) trackedMark() bool {
	return f.known && f.readable && !f.invalidated && !f.unattributedEdit && f.commit == "" &&
		f.before.length == 0 && !f.before.unreadableValue && !f.before.unreadableSelection && f.draftSeenFocused && f.draft != "" &&
		f.current.composing && f.current.start == f.before.start && f.current.marked == f.draft &&
		f.current.length == len(utf16.Encode([]rune(f.draft))) && f.anchorInput.known &&
		f.draftInput.known && f.anchorInput.keys == f.draftInput.keys
}

func (r *relayTarget) clearOldMark(destination *relayField) {
	if len(r.fields) != 2 || r.incomplete || r.gap != nil || r.handoffReadOnly ||
		destination.unattributedEdit || !destination.confirmed {
		return
	}
	for _, source := range r.fields {
		if source == destination {
			continue
		}
		old, ok := source.editor.(interface {
			clearTrackedMark(relayDocument, relayDocument, relayEditor, relayDocument, relayInput) bool
		})
		if !ok || !source.editor.sameProcess(destination.editor) || !source.trackedMark() ||
			!destination.anchorInput.known || destination.lastInput != destination.anchorInput ||
			destination.lastInput != source.lastInput || destination.before.length != 0 ||
			destination.before.unreadableSelection || destination.current.unreadableSelection ||
			!destination.matchesCommit(destination.commit) || !strings.HasPrefix(destination.commit, source.draft) ||
			(destination.finalOnly && !destination.inferred) ||
			source.anchorInput.keys != destination.anchorInput.keys {
			return
		}
		old.clearTrackedMark(source.before, source.current, destination.editor, destination.current, destination.lastInput)
	}
}

func (r *relayTarget) settle(fallback string, write, keep, receiverStopped bool) DictationRelayResult {
	if result, only := r.historyReceipt(receiverStopped); only {
		return result
	}
	result := DictationRelayResult{Text: fallback, Delivery: DeliveryBlockedBeforeSend, Diagnostic: r.diagnostic}
	if receiverStopped && strings.TrimSpace(fallback) != "" {
		if partial, ok := r.settleStoppedPartial(fallback, write, keep); ok {
			return partial
		}
	}
	var committed *relayField
	var committedText string
	uncertain := r.incomplete || r.gap != nil || r.handoffReadOnly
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
				if write && !receiverStopped && r.clearStaleMark {
					r.clearOldMark(committed)
				}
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
		if !r.observesHandoff() || !r.canMoveCommit(committed, destination) {
			result.Diagnostic.block("source_commit_retained", nil)
			return result
		}
		r.moveRelayCommit(&result, committed, destination, keep)
		return result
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
	owned := receiverStopped
	for _, field := range r.fields {
		owned = owned && field.readable && !field.current.unreadableValue && !field.current.unreadableSelection
	}
	r.deliverRelayText(&result, destination.editor, destination.current, result.Text, keep, pasteAllowed, owned)
	return result
}

func (r *relayTarget) deliverRelayText(result *DictationRelayResult, destination relayEditor, expected relayDocument, text string, keep bool, pasteAllowed func() bool, owned bool) {
	if editor, ok := destination.(interface {
		deliver(relayDocument, string, bool, func() bool, bool, *ClipboardGuard) (DeliveryStatus, bool, error)
	}); ok {
		status, clipboard, err := editor.deliver(expected, text, keep, pasteAllowed, owned, r.recovery)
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

type DictationRelayOptions struct {
	ClearStaleMarkedText bool
	RecoverAcrossEditors bool
}

func ObserveDictationRelay(released func() bool, draft func(string), eligible func(bool), options DictationRelayOptions) *DictationRelay {
	pid, _ := frontmostProcessID()
	return startDictationRelay(pid, captureRelayEditor, released, draft, eligible, true, options)
}

func startDictationRelay(pid int32, capture func(int32) (relayEditor, bool), released func() bool, draft func(string), eligible func(bool), detailed bool, options DictationRelayOptions) *DictationRelay {
	ctx, cancel := context.WithCancel(context.Background())
	r := &DictationRelay{capture: capture, stop: cancel, done: make(chan struct{}), detailedCapture: detailed,
		target: relayTarget{clearStaleMark: options.ClearStaleMarkedText, recoverAcrossEditors: options.RecoverAcrossEditors}}
	// Freeze the origin before the observation worker can see a different
	// window. No later observation may fill in a missing press anchor.
	if detailed && !r.target.observesHandoff() {
		if pid > 0 {
			r.target.pressAnchor = captureRelayPressAnchor(pid)
		}
		if r.target.pressAnchor == nil {
			r.target.rejectHistory("unverified_press")
		}
	}
	go func() {
		defer close(r.done)
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		pinned := pid
		var origin *relayField
		var originChanges <-chan struct{}
		var stopOriginWatch func()
		var changes <-chan struct{}
		var destroyed func() bool
		watch := func(source any) {
			if watcher, ok := source.(relayHistoryWatcher); ok {
				changes, destroyed, stopOriginWatch = watcher.watchHistoryChanges()
				r.target.diagnostic.ObserverRegistered = changes != nil
			}
		}
		defer func() {
			if stopOriginWatch != nil {
				stopOriginWatch()
			}
		}()
		if pinned <= 0 {
			r.target.incomplete = true
		}
		for ctx.Err() == nil {
			up := released()
			invalid := r.target.diagnostic.Invalidated
			editor, safe := r.captureAt(pinned, !up && pinned != 0)
			if editor == nil && invalid != r.target.diagnostic.Invalidated && ctx.Err() == nil {
				editor, safe = r.captureAt(0, false)
			}
			if !up && (!safe || released()) && eligible != nil && ctx.Err() == nil {
				eligible(false)
			}
			if pinned != 0 && (up || editor == nil) {
				r.target.incomplete = true
			}
			up = up || released()
			r.observeSample(ctx, editor, up)
			if !r.target.observesHandoff() && pinned != 0 && ctx.Err() == nil {
				// Pin the first field before registration can delay capture.
				if r.target.pressAnchor != nil {
					watch(r.target.pressAnchor)
				} else if !detailed {
					watch(editor)
				}
			}
			if options.RecoverAcrossEditors && pinned != 0 && !up && ctx.Err() == nil {
				if field := r.target.focus; field != nil && field.known && field.anchorInput.known {
					if watcher, ok := field.editor.(interface {
						watchDraftChanges() (<-chan struct{}, func())
					}); ok {
						origin = field
						originChanges, stopOriginWatch = watcher.watchDraftChanges()
					}
				}
			}
			pinned = 0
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
		waitForTick:
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					break waitForTick
				case <-changes:
					r.target.diagnostic.ObserverWakes++
					if destroyed != nil && destroyed() {
						r.target.history.refresh = true
					}
					break waitForTick
				case <-originChanges:
					if !released() {
						origin.refreshOriginDraft(ctx)
					}
				}
			}
		}
	}()
	return r
}

// One immediate fresh query per sample. A repeated failure waits for the
// next signal, never a loop of reads on a retired reference.
func (r *DictationRelay) observeSample(ctx context.Context, editor relayEditor, up bool) {
	invalid := r.target.diagnostic.Invalidated
	r.target.observe(ctx, editor, up)
	h := &r.target.history
	if h.field != nil && h.field.invalidated && !h.ended && invalid != r.target.diagnostic.Invalidated && ctx.Err() == nil {
		fresh, _ := r.captureAt(0, false)
		r.target.observe(ctx, fresh, up)
	}
}

func (r *DictationRelay) captureAt(pid int32, prepare bool) (relayEditor, bool) {
	if !r.detailedCapture {
		return r.capture(pid)
	}
	editor, safe := r.captureWithHandoff(pid, prepare, captureRelayEditorDetailed, frontmostProcessID)
	if field, ok := editor.(interface{ captureEditingRoot() error }); ok && !r.target.observesHandoff() && r.target.pressAnchor != nil {
		if err := field.captureEditingRoot(); err != nil {
			editor.close()
			r.target.diagnostic.block(relayCaptureBlock(err), err)
			if relayInvalidElement(err) {
				r.target.retireHistory("invalid_element")
			} else {
				r.target.rejectHistory("root_unverified")
			}
			return nil, false
		}
	}
	if field, ok := editor.(interface{ enableHandoff() }); ok && r.target.observesHandoff() {
		field.enableHandoff()
	}
	return editor, safe
}

type relayFocusUnavailable struct {
	pid   int32
	cause error
}

func (e *relayFocusUnavailable) Error() string { return e.cause.Error() }
func (e *relayFocusUnavailable) Unwrap() error { return e.cause }

func (r *DictationRelay) captureWithHandoff(pid int32, prepare bool,
	capture func(int32, bool) (relayEditor, bool, string, error), foregroundPID func() (int32, error),
) (relayEditor, bool) {
	editor, safe, code, err := capture(pid, prepare)
	// Pin the original process even if the first AX query sees only its
	// container. A refusal or unrelated lookup failure revokes this option.
	var ax *axCallError
	if editor != nil || code == "container_only" || (code == "read_failed" && errors.As(err, &ax) && ax.code == axErrorInvalidUIElement) {
		if prepare && pid > 0 && !r.target.observesHandoff() {
			r.target.observationPID = pid
		}
	} else {
		r.target.observationPID = 0
	}
	if editor == nil && relayInvalidElement(err) {
		r.target.retireHistory("invalid_element")
	}
	var unavailable *relayFocusUnavailable
	pendingPID := r.target.handoffPID
	if r.target.observesHandoff() && !r.target.incomplete && !r.target.frozen && editor == nil && pid == 0 &&
		(errors.As(err, &unavailable) || code == "target_changed" || code == "no_focus") {
		// During an application handoff NSWorkspace can change before the
		// new application's AX focus has caught up. Rebind to the verified
		// foreground PID, preserving the tracked editors and input checks.
		if last := r.target.lastFocus; last != nil && !last.invalidated && (last.trackedMark() || pendingPID != 0) {
			if previous, ok := last.editor.(interface{ processID() int32 }); ok {
				originalPID := previous.processID()
				leftDuringRead := unavailable != nil && pendingPID == 0 && unavailable.pid == originalPID
				if foreground, frontErr := foregroundPID(); frontErr == nil && foreground > 0 &&
					foreground != originalPID && (pendingPID == 0 || foreground == pendingPID) && (unavailable == nil || foreground == unavailable.pid || leftDuringRead) {
					// Only the ordinary, uninterrupted path can authorize
					// fallback into a new editor. A retry can observe a
					// native commit, even across applications.
					r.target.handoffReadOnly = true
					editor, safe, code, err = capture(foreground, false)
					if editor == nil && r.target.noteTemporaryHandoff(last, foreground, err) {
						r.target.diagnostic.block(code, err)
						return nil, false
					}
				}
			}
		}
	}
	if editor == nil || err != nil {
		if pendingPID != 0 {
			r.target.handoffPID, r.target.incomplete = 0, true
		}
		if code == "editable" {
			code = "renderer_prepare_failed"
		}
		r.target.diagnostic.block(code, err)
	}
	if !r.target.observesHandoff() && (code == "protected_input" || code == "permission" || code == "explicit_deny" || errors.Is(err, ErrProtectionUnknown)) {
		r.target.rejectHistory("protected")
	}
	switch code {
	case "protected_input", "explicit_deny", "target_changed", "permission":
		r.target.incomplete = true
	}
	return editor, safe
}

// A failed focused-element query from one verified destination can span the
// next observation. Any other error or untracked input leaves the gap open.
func (r *relayTarget) noteTemporaryHandoff(origin *relayField, pid int32, err error) bool {
	var unavailable *relayFocusUnavailable
	if !errors.As(err, &unavailable) || unavailable.pid != pid || len(r.fields) != 1 || r.incomplete || r.gap != nil || origin != r.fields[0] {
		return false
	}
	input := readRelayInput(origin.editor)
	if r.handoffPID == 0 && origin.draftInput.known && input.known && input.keys == origin.draftInput.keys {
		r.handoffPID, r.handoffInput, r.handoffReadOnly = pid, input, true
	}
	return r.handoffPID == pid && r.handoffInput == input
}

func (r *DictationRelay) Stop() { r.stop() }

func (r *DictationRelay) Done() <-chan struct{} { return r.done }

// Evidence reads the frozen observation after Done.
func (r *DictationRelay) Evidence() DictationEditorEvidence { return r.target.evidence() }

type DictationRelayDelivery struct {
	Recovery                                *ClipboardGuard
	Allowed, KeepClipboard, ReceiverStopped bool
}

// Settle is called by the owner after Done. The latest press may revalidate
// live fields; a superseded press uses only its frozen evidence.
func (r *DictationRelay) Settle(fallback string, delivery DictationRelayDelivery) DictationRelayResult {
	if r.settled {
		return DictationRelayResult{}
	}
	r.settled = true
	r.target.recovery = delivery.Recovery
	if delivery.Allowed {
		// Bind the final field and selection when text is ready. A field
		// observed earlier in the press can regain focus while recognition
		// finishes. After a confirmed receiver stop a new destination may
		// accept fallback text if earlier fields prove no prior commit.
		// A field first observed during native finalization cannot
		// authorize fallback delivery after a receiver failure.
		if delivery.ReceiverStopped && len(r.target.fields) == 2 && r.target.fields[1].finalOnly {
			r.target.incomplete = true
		}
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
	if r.target.pressAnchor != nil {
		r.target.pressAnchor.close()
	}
	r.target = relayTarget{}
}
