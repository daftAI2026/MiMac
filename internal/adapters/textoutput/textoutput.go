// [INPUT] 焦点快照、输入复核与写入资格
// [OUTPUT] 单次文本投递、字段重建与身份复核证据
// [POS] 宿主使用的文本适配器入口。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

// Package textoutput inserts finalized recognition text into the editable
// accessibility element that was focused when Capture was called.
package textoutput

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const MaxTextBytes = 64 * 1024

const (
	pasteOnlyRangeAdopted uint8 = 1 << iota
	pasteOnlyControlChanged
	pasteOnlyRootRequired
	pasteOnlyOther
	pasteOnlyLegacyGap
)

func directPasteOnlyReason(state snapshot) string {
	switch {
	case state.directPasteOnlyReasons&pasteOnlyOther != 0:
		return "other"
	case state.directPasteOnlyReasons&pasteOnlyControlChanged != 0:
		return "control_changed"
	case state.directPasteOnlyReasons&pasteOnlyRootRequired != 0:
		return "root_required"
	case state.directPasteOnlyReasons&pasteOnlyRangeAdopted != 0:
		return "range_adopted"
	case state.directPasteOnlyReasons&pasteOnlyLegacyGap != 0:
		return "legacy_gap"
	case state.directPasteOnly:
		return "other"
	default:
		return "none"
	}
}

func directRangeSource(state snapshot) string {
	if state.directRequiresRoot || state.editableRoot != 0 {
		return "root"
	}
	if state.element != 0 {
		return "leaf"
	}
	return "none"
}

var (
	ErrUnsupported               = errors.New("textoutput: unsupported platform")
	ErrSentUnverified            = errors.New("textoutput: text was sent but could not be verified")
	ErrInsertionUnconfirmed      = errors.New("textoutput: final text insertion could not be confirmed")
	ErrUnsupportedTarget         = errors.New("textoutput: target lacks a supported text replacement operation")
	ErrPermissionDenied          = errors.New("textoutput: accessibility permission is unavailable")
	ErrPostEventPermissionDenied = fmt.Errorf("%w (Post Event)", ErrPermissionDenied)
	ErrUnsupportedText           = errors.New("textoutput: event input does not support control characters or line separators")
	ErrEventCreation             = errors.New("textoutput: could not create a native keyboard event")
	ErrNativeUnavailable         = errors.New("textoutput: native text output is unavailable")
	ErrNativeAX                  = errors.New("textoutput: native accessibility request failed")
	ErrEventPayload              = errors.New("textoutput: native text event did not retain the complete payload")
	ErrNoFrontmostApp            = errors.New("textoutput: no frontmost application")
	ErrNoFocusedElement          = errors.New("textoutput: no focused accessibility element")
	ErrNotEditable               = errors.New("textoutput: focused element is not editable")
	ErrSecureInput               = errors.New("textoutput: secure input is active")
	ErrTargetChanged             = errors.New("textoutput: captured target or selection changed")
	ErrFocusedElementChanged     = fmt.Errorf("%w: focused element changed", ErrTargetChanged)
	ErrFocusedWindowChanged      = fmt.Errorf("%w: focused window changed", ErrTargetChanged)
	ErrSelectionChanged          = fmt.Errorf("%w: selected range changed", ErrTargetChanged)
	ErrInvalidTarget             = errors.New("textoutput: invalid accessibility target")
	ErrInvalidUTF8               = errors.New("textoutput: text is not valid UTF-8")
	ErrNUL                       = errors.New("textoutput: text contains NUL")
	ErrTooLarge                  = errors.New("textoutput: text exceeds 64 KiB")
	ErrClosed                    = errors.New("textoutput: target is closed")
	ErrAlreadySubmitted          = errors.New("textoutput: target has already been submitted")
)

// snapshot holds target identity, selection, and optional empty-field evidence.
// Capture must never return the field's text or touch the clipboard.
type snapshot struct {
	processID                int32
	element                  uintptr
	window                   uintptr // focused window for paste, final delivery, or IME capture
	processStart             float64
	capturedAt               time.Time
	selection                uintptr
	marker                   uintptr // optional opaque selected range
	editableRoot             uintptr // retained editable ancestor for qualified static text
	directFinalStep          string
	directFinalSent          bool
	directTiming             WriteTiming
	directFinalRemaining     int64
	directFinalRootEditor    bool
	directRequiresRoot       bool          // explicit editor proof required at every paste gate
	directSelectionGap       bool          // keep the original concrete editor through post
	directPasteOnly          bool          // a changed responder cannot inherit Unicode eligibility
	directPasteOnlyReasons   uint8         // independent fixed reasons; dangerous history is additive
	directFinalRoot          uintptr       // optional retained root used only to prove a same-editor rebind
	directParentHint         uintptr       // retained parent, must be re-read to establish current ancestry
	directWebSlot            *webPasteSlot // scoped to one direct paste, never logged
	directSlotRebuilt        bool          // at most one invalidated web editor may be replaced
	directGapSkip            string        // fixed reason a missing-range reread was skipped
	directPreviousEditor     string        // outcome of the existing old-editor probe, only on rejection
	directSameLeaf           string        // last identity comparison
	directSameRoot           string        // last identity comparison
	directRetryReadResult    string        // fixed result of the last missing-range reread
	directSelectionRetryUsed bool          // one read-only gap retry across before_borrow and before_post
	directFinalRole          string        // fixed class: editor, container, or other
	directFinalReason        string        // fixed fallback reason; never includes AX values
	directFinalRoute         string        // fixed route selected for this direct-final target
	directFinalReads         int           // bounded AX focus re-reads before any output event
	directFinalAXDepth       int
	clipboardSnapshotMS      int64
	directFinalAXCode        int32  // native AX code that triggered the one direct-final re-read
	directFinalFirstAXStep   string // fixed capture substage that produced the first native AX error
	captureCheck             DeliveryDiagnostic
	directGuard              *ClipboardGuard
	directInput              [2]uint32
	directPointer            pointerCounts
	directWheel              uint32 // observation only
	directClicked            bool
	directInputRecheck       bool      // one new input baseline requires exact proof up to the sole write
	directFinalDeadline      time.Time // shared final-focus/capture/post AX budget deadline
	directFinalLive          *snapshot // points to Target.snapshot for in-transaction direct-final rebinding
	pasteText                bool      // use one paste transaction
	ownedText                bool      // final transcript is exclusively owned by this adapter
	directFinal              bool      // bind direct dictation to the focus at finalization
	imeField                 bool      // focus-only snapshot identifies an editable field
	focusOnly                bool      // observe the IME origin independently of delivery
	verifyAX                 bool      // require evidence of the final selected-text change
	unicodeText              bool      // marker exists, but no AXTextOperation; use one whole text event
	axTimeout                time.Duration
	fieldEmpty               bool
	fieldEmptyKnown          bool
	requireEmptyField        bool
}

// These attributes identify a field within its live parent only. They never
// authorize a new window, a new document or a change of selected text.
type webPasteSlot struct {
	id, role       string
	position, size [2]float64
}

type pointerCounts struct {
	down, up, drag uint32
}

// captureRequest carries the intent for one target lookup. Only an explicitly
// bound dictation start may ask a platform adapter to prepare an editor.
type captureRequest struct {
	clickOrigin       *snapshot
	pid               int32
	prepareEditor     bool
	axTimeout         time.Duration
	captureEmptyField bool
	finalDelivery     bool
	ownedText         bool
	directFinal       bool
	focusOnly         bool
}

// native keeps operating-system calls isolated from the one-shot lifecycle.
// insert must revalidate process, focused element, and selection immediately
// before making exactly one text replacement attempt. A native adapter may
// collapse the replacement selection afterward, but must never retry the text.
type native interface {
	capture(context.Context, captureRequest) (snapshot, error)
	checkFocus(snapshot) error
	sameField(snapshot, snapshot) bool
	insert(snapshot, string) error
	// A failed close retains all references and permits a cleanup retry.
	close(snapshot) error
}

// Target freezes one foreground process, focused AX element, and selected
// range. It permits at most one non-empty insertion attempt.
type Target struct {
	mu        sync.Mutex
	native    native
	snapshot  snapshot
	closed    bool
	submitted bool
}

// Capture records the current frontmost process, focused editable AX element,
// and selection without reading the element's text. The caller should invoke
// this when the input action begins and retain the returned Target until the
// final transcript is ready.
func Capture() (*Target, error) {
	return captureWith(defaultNative())
}

// HasAccess reports whether macOS currently trusts this process for
// Accessibility access. It never prompts the user.
func HasAccess() bool { return hasAccessibilityAccess() }

// RequestAccess asks macOS to present its Accessibility permission prompt.
// Call it only after an explicit user action. The prompt is asynchronous, so
// the returned value reports current access and may remain false until the
// user grants permission; call HasAccess again afterward.
func RequestAccess() bool { return requestAccessibilityAccess() }

// RequestPostEventAccess requests the distinct event permission only when an
// event-only target required it. Invoke after an explicit user input action.
func RequestPostEventAccess() bool { return requestPostEventAccess() }

func captureWith(n native) (*Target, error) {
	return captureRequestWithContext(context.Background(), n, captureRequest{})
}

func captureRequestWithContext(ctx context.Context, n native, request captureRequest) (*Target, error) {
	if n == nil {
		return nil, ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	captured, err := n.capture(ctx, request)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = n.close(captured)
		return nil, err
	}
	if request.pid > 0 && captured.processID != request.pid {
		_ = n.close(captured)
		return nil, ErrTargetChanged
	}
	if request.axTimeout > 0 {
		captured.axTimeout = request.axTimeout
	}
	markerOperation := request.directFinal && captured.directFinal && captured.marker != 0 && !captured.unicodeText
	if captured.processID <= 0 || captured.element == 0 ||
		(captured.selection == 0 && !markerOperation && !captured.pasteText && !request.focusOnly) {
		_ = n.close(captured)
		return nil, ErrInvalidTarget
	}
	target := &Target{native: n, snapshot: captured}
	if request.directFinal && captured.directFinal {
		target.snapshot.directFinalLive = &target.snapshot
	}
	return target, nil
}

// CheckFocus revalidates the original editor and selection without changing either.
func (t *Target) CheckFocus() error {
	if t == nil {
		return ErrClosed
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	return t.native.checkFocus(t.snapshot)
}

// Insert sends one final, non-empty UTF-8 transcript to the captured element.
// Empty recognition results are accepted as no-ops and do not consume the
// one-shot insertion. Final AXSelectedText delivery requires readback evidence
// of the replacement. Other successful routes acknowledge the native request.
// An error can occur after insertion, for example when focus changes before
// collapsing the replacement selection. Never retry the transcript.
func (t *Target) Insert(text string) error {
	_, err := t.insertFinal(text, false)
	return err
}

type pasteNative interface {
	paste(snapshot, string, bool, func() bool) (clipboardHandled bool, err error)
}

func (t *Target) insertFinal(text string, keep bool) (bool, error) {
	return t.insertFinalGuarded(text, keep, nil)
}

func (t *Target) insertFinalGuarded(text string, keep bool, allowed func() bool) (bool, error) {
	return t.insertFinalWithClipboardGuard(text, keep, allowed, nil)
}

// InsertFinalWithClipboardGuard delivers once and lets the platform adapter
// retain text only while the guard's live preference and pasteboard lease
// remain valid.
func (t *Target) InsertFinalWithClipboardGuard(text string, keep bool, guard *ClipboardGuard) (bool, error) {
	var allowed func() bool
	if guard != nil {
		allowed = guard.allowed
	}
	return t.insertFinalWithClipboardGuard(text, keep, allowed, guard)
}

func (t *Target) insertFinalWithClipboardGuard(text string, keep bool, allowed func() bool, guard *ClipboardGuard) (bool, error) {
	if t == nil {
		return false, ErrClosed
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false, ErrClosed
	}
	if t.submitted {
		return false, ErrAlreadySubmitted
	}
	if err := validateText(text); err != nil {
		return false, err
	}
	if text == "" {
		return false, nil
	}

	// Consume the attempt even when validation or the native request fails. A
	// delayed retry must never write into a later field or repeat partial output.
	t.submitted = true
	t.snapshot.directGuard = guard
	if err := guard.checkRecovery(); err != nil {
		return false, err
	}
	if allowed != nil && !allowed() {
		return false, ErrTargetChanged
	}
	// Resolve a completed click once, before choosing the native write
	// transport. A paste already being prepared must never switch editors.
	if t.snapshot.directFinal {
		if n, ok := t.native.(interface{ followFinalClick(*snapshot) error }); ok {
			if err := n.followFinalClick(&t.snapshot); err != nil {
				return false, err
			}
		}
	}
	if t.snapshot.pasteText {
		paster, ok := t.native.(pasteNative)
		if !ok {
			return true, ErrUnsupportedTarget
		}
		return paster.paste(t.snapshot, text, keep, allowed)
	}
	if err := t.native.insert(t.snapshot, text); err != nil {
		return false, fmt.Errorf("textoutput: insert final text: %w", err)
	}
	return false, nil
}

func validateText(text string) error {
	if !utf8.ValidString(text) {
		return ErrInvalidUTF8
	}
	if strings.IndexByte(text, 0) >= 0 {
		return ErrNUL
	}
	if len(text) > MaxTextBytes {
		return ErrTooLarge
	}
	return nil
}

// Close releases the retained AX element and selection value. It is safe to
// call repeatedly and never submits text.
func (t *Target) Close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// All admitted captures have a nonzero element. Revoke writes on the
	// first attempt but retain the snapshot until native release succeeds.
	if t.closed && t.snapshot.element == 0 {
		return nil
	}
	t.closed = true
	if err := t.native.close(t.snapshot); err != nil {
		return err
	}
	t.snapshot = snapshot{}
	return nil
}
