//go:build darwin

// [INPUT] 剪贴板代次、目标资格与输入复核
// [OUTPUT] 借板、未改板时的单次直送、提交与有条件恢复
// [POS] 向锁定目标发送粘贴键。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

// Leave time for WebKit and other hosts to consume the queued paste.
const pasteReadWindow = 250 * time.Millisecond

// Chrome has delivered a paste to an opaque AXGroup after a 400ms clipboard
// lease expired. Keep the borrowed payload available for the renderer handoff.
const chromiumWeakPasteReadWindow = 600 * time.Millisecond

var finalPasteTransaction = pasteTransaction{wait: func() { time.Sleep(pasteReadWindow) }}

// Only the native count comparison before clearContents can prove that
// this borrower has not touched another application's new clipboard.
var errChangedBeforeClear = fmt.Errorf("%w before clear", ErrClipboardChanged)

func canUseTextAfterCopy(state snapshot, err error) bool {
	return errors.Is(err, errChangedBeforeClear) && state.directFinal && state.verifyAX &&
		state.directFinalStep == "borrow" && state.directFinalRoute == "pid_paste" && !state.directFinalSent &&
		state.directFinalRole == "editor" && state.selection != 0 && directRangeSource(state) == "leaf" &&
		!state.directSelectionGap && !state.requireEmptyField && !state.directInputRecheck &&
		state.directGuard != nil && !state.directGuard.strict
}

func (systemNative) paste(state snapshot, text string, keep bool, pasteAllowed func() bool) (clipboardHandled bool, err error) {
	guard := state.directGuard
	transport := directFinalTransport(state)
	state.directFinalStep = "prepare"
	var api *nativeAPI
	defer func() {
		if state.directFinal {
			state.recordDirectWrite(api, transport)
		}
		err = annotateDirectFinalError(err, state, "post", directFinalOperation(transport), transport)
	}()
	api, err = loadNativeAPI()
	if err != nil {
		return true, err
	}
	if state.directFinal {
		api = resumeDirectFinalAX(api, state)
		matrixPasteFault(api)
	}
	check := func() error {
		if pasteAllowed != nil && !pasteAllowed() {
			return ErrTargetChanged
		}
		var err error
		if state.directFinal {
			if state.directFinalRoute != "pid_paste" {
				if err := beginDirectWriteProof(api, &state); err != nil {
					return err
				}
			}
			err = directFinalConfirmOrRefetch(api, &state, text)
		} else {
			err = confirmSnapshot(api, state)
		}
		if err != nil {
			return err
		}
		if !api.preflightPostEvent() {
			return ErrPostEventPermissionDenied
		}
		if secureEventInputEnabled(api) {
			return rejectDelivery(ErrSecureInput, "", "", "secure_event")
		}
		return nil
	}

	if state.unicodeText {
		// Marker-only editors can consume a whole text event. Choose it
		// before borrowing the clipboard, which the renderer may read late.
		transport = "unicode_event"
		err := insertUnicodeText(api, &state, text, check)
		if !errors.Is(err, ErrUnsupportedText) && !errors.Is(err, ErrEventPayload) {
			return false, err
		}
		// Both failures come from event preparation, before any key was sent.
		transport = "pid_paste"
	}

	if state.directFinal {
		state.directFinalStep = "before_borrow"
		state.directFinalRoute = transport
	}
	source := api.eventSourceCreate(-1) // Private state independent of held keys.
	if source == 0 {
		return true, ErrEventCreation
	}
	defer api.cfRelease(source)
	var events [2]uintptr
	for i := range events {
		events[i] = api.eventCreate(source, 0x09, i == 0) // kVK_ANSI_V
		if events[i] == 0 {
			return true, ErrEventCreation
		}
		defer api.cfRelease(events[i])
		api.eventSetFlags(events[i], 1<<20) // kCGEventFlagMaskCommand
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return true, ErrClipboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	board := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	if board == 0 {
		return true, ErrClipboardUnavailable
	}
	var before relayDocument
	var haveBefore, sent bool
	wait := finalPasteTransaction.wait
	webPaste := state.directFinal && transport == "pid_paste" && rendererSwitchForProcess(state.processID) != ""
	if webPaste {
		wait = func() { time.Sleep(chromiumWeakPasteReadWindow) }
	}
	checks := pasteChecks{guard: guard, safeToRetain: func() error {
		// A failed selection check permits only an opted-in copy. Independently
		// prove the current web content safe under the same process and window.
		webProof := webPaste && (sent || state.directFinalStep == "before_borrow" && state.directFinalRole == "editor")
		return safePasteboardRetention(api, state, webProof)
	}}
	if state.directFinal {
		checks.beforeSnapshot = func() error {
			if pasteAllowed != nil && !pasteAllowed() {
				return ErrTargetChanged
			}
			if api.isProcessTrusted() == 0 {
				return ErrPermissionDenied
			}
			if !api.preflightPostEvent() {
				return ErrPostEventPermissionDenied
			}
			return beforePasteProof(api, &state, confirmPasteProcess(api, &state))
		}
		checks.afterSnapshot = func(start time.Time, elapsed time.Duration) error {
			if err := beforePasteProof(api, &state, checkPasteSnapshot(api, &state, start, elapsed)); err != nil {
				state.directFinalStep = "borrow"
				return err
			}
			return nil
		}
	}
	err = finalPasteTransaction.runWithReadWaitGuarded(board, text, state.directFinal && keep, func() error {
		if state.directFinal && state.directFinalStep == "borrow" {
			state.directFinalStep = "before_post"
		}
		err := check()
		if err == nil && state.directFinal && state.directFinalStep == "before_borrow" {
			state.directFinalStep = "borrow"
		}
		return err
	}, func() error {
		// The second transaction check already runs after replacement and
		// immediately before the lease check. Weak responders have no stable
		// document to read back, so do not fetch the focus a third time.
		if !state.directFinal {
			before, haveBefore = pasteReadback(api, state)
			if err := check(); err != nil {
				return err
			}
		}
		pid, err := frontmostProcessID()
		if err != nil {
			return err
		}
		if pid != state.processID {
			return ErrTargetChanged
		}
		if secureEventInputEnabled(api) {
			return rejectDelivery(ErrSecureInput, "", "", "secure_event")
		}
		if !board.owns(finalPasteTransaction.pending.count, finalPasteTransaction.pending.lease) {
			return ErrClipboardChanged
		}
		if state.directFinal {
			if err := checkDirectFinalBudget(api); err != nil {
				return err
			}
		}
		if err := finalPasteTransaction.checkBeforePost(board, matrixFinalCheck(pasteAllowed)); err != nil {
			return err
		}
		sent = true
		api.eventPostToPID(state.processID, events[0])
		api.eventPostToPID(state.processID, events[1])
		return nil
	}, wait, checks)
	if !sent {
		if errors.Is(err, ErrUnsupportedText) {
			return false, err
		}
		newCopy := canUseTextAfterCopy(state, err)
		if state.ownedText && !state.unicodeText && !state.directPasteOnly && (newCopy || errors.Is(err, ErrClipboardSnapshotUnavailable)) {
			// The borrow stopped before replacing the clipboard. Only a field
			// with positive editor evidence can receive a direct text event.
			// The captured window, selection and delivery guard still apply.
			if validateFocusedTextTarget(api, state.element, newCopy) != nil {
				return true, err
			}
			// The caller must skip copy-on-completion for this clipboard.
			transport = "unicode_event"
			state.directFinalRoute = transport
			return true, insertUnicodeText(api, &state, text, func() error {
				if newCopy {
					// No new lease, rebind or input rebase. A fresh full proof
					// must still match the very same editor and selection.
					state.directFinalStep = "before_post"
					if err := checkDirectFinalBudget(api); err != nil {
						return err
					}
					if pasteAllowed != nil && !pasteAllowed() {
						return ErrTargetChanged
					}
					if secureEventInputEnabled(api) {
						return rejectDelivery(ErrSecureInput, "", "", "secure_event")
					}
					return confirmSnapshot(api, state)
				}
				if err := check(); err != nil {
					return err
				}
				return guard.checkRecovery()
			})
		}
		return true, err
	}
	if haveBefore {
		after, ok := pasteReadback(api, state)
		if ok && before.value != after.value && relayReplacementValueMatches(before, after, utf16.Encode([]rune(text))) {
			return true, err
		}
	}
	return true, errors.Join(ErrSentUnverified, ErrInsertionUnconfirmed, err)
}

// Neither snapshot boundary can authorize mutation. Defer only input
// mismatches to the mandatory focus check before replacing the board.
func beforePasteProof(api *nativeAPI, s *snapshot, err error) error {
	if errors.Is(err, errDirectInputChanged) && canRecheckInput(api, s) {
		return nil
	}
	return err
}

func confirmPasteProcess(api *nativeAPI, s *snapshot) error {
	if secureEventInputEnabled(api) {
		return rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	pid, err := frontmostProcessID()
	if err != nil {
		return err
	}
	if pid != s.processID || runningApplicationStart(pid) != s.processStart {
		return ErrTargetChanged
	}
	return checkDirectFinalBudget(api)
}

// Materializing an existing pasteboard may block on its owner. Only a
// pinned editor can exclude this one read from its AX budget. Queue time,
// validation, replacement and posting still share the original remainder.
// Never restart the clock, change the input baseline or grant a new retry.
func checkPasteSnapshot(api *nativeAPI, state *snapshot, start time.Time, elapsed time.Duration) error {
	state.clipboardSnapshotMS = max(1, elapsed.Milliseconds())
	deadline := api.directDeadline
	if !start.Before(deadline) || elapsed >= directFinalAXBudget {
		return context.DeadlineExceeded
	}
	if state.pasteEditor() != 0 && state.selection != 0 && !state.directPasteOnly &&
		!state.requireEmptyField && api.eventCounter != nil && state.directFinalDeadline == deadline {
		api.directDeadline = deadline.Add(elapsed)
		state.directFinalDeadline = api.directDeadline
		if live := state.directFinalLive; live != nil {
			live.directFinalDeadline = api.directDeadline
		}
	}
	return checkDirectFinalBudget(api)
}

func safeReadbackWindow(api *nativeAPI, state snapshot, element uintptr) bool {
	// Share the window and parent walk only within this check. The editor
	// must read protection again after the first selection, before AXValue.
	defer api.observeDirectMetadata()()
	window, err := pasteFocusedWindow(api, state.processID, element, state.axTimeout)
	if err != nil {
		return false
	}
	defer api.cfRelease(window)
	return api.cfEqual(window, state.window) != 0 && api.secureState(element) == nil
}

func pasteReadback(api *nativeAPI, state snapshot) (relayDocument, bool) {
	element, err := focusedSnapshotElement(api, state, state.axTimeout)
	if err != nil {
		return relayDocument{}, false
	}
	defer api.cfRelease(element)
	if !safeReadbackWindow(api, state, element) {
		return relayDocument{}, false
	}
	textElement := element
	if state.editableRoot != 0 {
		if err := validateActiveEditableRoot(api, element, state.editableRoot, state.processID, state.window, "revalidate", state.axTimeout); err != nil {
			return relayDocument{}, false
		}
		textElement = state.editableRoot
	}
	editor := axRelayEditor{markedTextField: markedTextField{api: api, element: textElement, pid: state.processID}}
	first, err := editor.selection()
	if err != nil {
		return relayDocument{}, false
	}
	value, err := editor.value()
	if err != nil {
		return relayDocument{}, false
	}
	last, err := editor.selection()
	if err != nil || first != last {
		return relayDocument{}, false
	}
	return relayDocument{value: value, start: int(first.location), length: int(first.length)}, true
}

type nativePasteboard objc.ID

// NewClipboardGuard records the pasteboard generation on the caller's press
// thread. Safety is rechecked at the eventual copy or retention decision.
func NewClipboardGuard(allowed, keep func() bool) *ClipboardGuard {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return newClipboardGuard(nil, allowed, keep, nil, ErrClipboardUnavailable)
	}
	defer pool.Send(objc.RegisterName("drain"))
	board := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	if board == 0 {
		return newClipboardGuard(nil, allowed, keep, nil, ErrClipboardUnavailable)
	}
	return newClipboardGuard(board, allowed, keep, verifyRecoveryCopySafety, nil)
}

func copyClipboardGuard(guard *ClipboardGuard, text string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return ErrClipboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	return guard.copyUsingTransaction(&finalPasteTransaction, text)
}

func verifyRecoveryCopySafety() error {
	api, err := loadNativeAPI()
	if err != nil {
		return errors.Join(ErrSecureInput, err)
	}
	if api.isProcessTrusted() == 0 {
		return ErrPermissionDenied
	}
	if secureEventInputEnabled(api) {
		return rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	pid, err := frontmostProcessID()
	if err != nil {
		return errors.Join(ErrSecureInput, err)
	}
	api = budgetDirectFinalAX(api, 250*time.Millisecond)
	element, observedPID, err := focusedElementWithTimeout(api, pid, 250*time.Millisecond)
	if err != nil {
		return errors.Join(ErrSecureInput, err)
	}
	defer api.cfRelease(element)
	if observedPID != pid {
		return ErrTargetChanged
	}
	if err := requireExplicitlyUnprotectedPath(api, element); err != nil {
		return err
	}
	if current, err := frontmostProcessID(); err != nil || current != pid || checkDirectFinalBudget(api) != nil {
		return ErrTargetChanged
	}
	return nil
}

func safePasteboardRetention(api *nativeAPI, state snapshot, webProof bool) error {
	if state.directRequiresRoot {
		return ErrProtectionUnknown
	}
	if api == nil || api.isProcessTrusted() == 0 {
		return ErrPermissionDenied
	}
	if secureEventInputEnabled(api) {
		return rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	pid, err := frontmostProcessID()
	if err != nil {
		return errors.Join(ErrSecureInput, err)
	}
	if pid != state.processID || state.processStart == 0 || runningApplicationStart(pid) != state.processStart {
		return ErrTargetChanged
	}
	var element uintptr
	if webProof && state.directFinalStep == "before_borrow" && state.directPreviousEditor == "invalidated" &&
		state.directGapSkip == "identity" && state.directSameLeaf == "no" {
		// For a copy only, the current focus supplies protection evidence.
		// It must never replace the frozen destination or receive a key.
		var observed int32
		element, observed, err = focusedElementWithTimeout(api, pid, state.axTimeout)
		if err == nil && observed != pid {
			releaseCFReferences(api, element)
			return ErrTargetChanged
		}
	} else {
		element, err = focusedSnapshotElement(api, state, state.axTimeout)
	}
	if err != nil {
		return errors.Join(ErrSecureInput, err)
	}
	defer api.cfRelease(element)
	window, err := pasteFocusedWindow(api, state.processID, element, state.axTimeout)
	if err != nil {
		return errors.Join(ErrSecureInput, err)
	}
	defer api.cfRelease(window)
	if state.window == 0 || api.cfEqual(window, state.window) == 0 {
		return ErrTargetChanged
	}
	if err := validateDeliveryFocusAtStage(api, element, state, "revalidate"); err != nil {
		return err
	}
	if webProof {
		if err := requireUnprotectedWebPaste(api, element, pid, window); err != nil {
			return err
		}
		if current, err := frontmostProcessID(); err != nil || current != pid {
			return ErrTargetChanged
		}
		return nil
	}
	return requireExplicitlyUnprotectedPath(api, element)
}

// Chromium exposes protection on web content but can report unsupported
// on the native scroll area, window and application above it. Only verified web
// content in the original window may use this evidence. No-value, read errors and unknown content
// nodes still deny retention, as do missing or different window anchors.
type webPastePath struct {
	pid                                 int32
	window                              uintptr
	webArea, matchedWindow, application bool
}

func requireUnprotectedWebPaste(api *nativeAPI, element uintptr, pid int32, window uintptr) error {
	path := webPastePath{pid: pid, window: window}
	if api.isSecureEventInputOn == nil || api.validateProtectionPath(element, false, path.accept) != nil || !path.application || secureEventInputEnabled(api) {
		return ErrSecureInput
	}
	return nil
}

func (p *webPastePath) accept(api *nativeAPI, node, role uintptr, known bool) bool {
	var pid int32
	if role == 0 || p.application || api.getPID(node, &pid) != axErrorSuccess || pid != p.pid {
		return false
	}
	switch {
	case api.stringEquals(role, "AXWebArea"):
		p.webArea = known
		return known && !p.matchedWindow
	case api.stringEquals(role, "AXScrollArea"):
		if !p.webArea || p.matchedWindow {
			return known && !p.matchedWindow
		}
	case api.stringEquals(role, "AXWindow"):
		p.matchedWindow = p.webArea && !p.matchedWindow && api.cfEqual(node, p.window) != 0
		if !p.matchedWindow {
			return false
		}
	case api.stringEquals(role, "AXApplication"):
		p.application = p.matchedWindow
		if !p.application {
			return false
		}
	default:
		return known && !p.matchedWindow
	}
	if known {
		return true
	}
	// Retention requires an independent, explicit unsupported response.
	attr, err := api.makeString("AXContainsProtectedContent")
	if err != nil {
		return false
	}
	defer api.cfRelease(attr)
	var value uintptr
	code := api.copyAttributeValue(node, attr, &value)
	releaseCFReferences(api, value)
	return code == axErrorAttrUnsupported && value == 0
}

func requireExplicitlyUnprotectedPath(api *nativeAPI, element uintptr) error {
	knownOnly := func(_ *nativeAPI, _, _ uintptr, known bool) bool { return known }
	if api == nil || element == 0 || api.isSecureEventInputOn == nil || api.validateProtectionPath(element, false, knownOnly) != nil || secureEventInputEnabled(api) {
		return ErrSecureInput
	}
	return nil
}

func (b nativePasteboard) changeCount() int {
	return objc.Send[int](objc.ID(b), objc.RegisterName("changeCount"))
}

func (b nativePasteboard) readItems() ([]pasteboardItem, error) {
	matrixBoardRead()
	// Promise metadata alone cannot reproduce the source's ability to deliver
	// a file. Reject these types before asking any provider to materialize data.
	promiseTypes := objc.ID(objc.GetClass("NSFilePromiseReceiver")).Send(objc.RegisterName("readableDraggedTypes"))
	if promiseTypes != 0 && objc.ID(b).Send(objc.RegisterName("availableTypeFromArray:"), promiseTypes) != 0 {
		return nil, ErrClipboardUnavailable
	}
	objects := objc.ID(b).Send(objc.RegisterName("pasteboardItems"))
	if objects == 0 {
		return nil, ErrClipboardUnavailable
	}
	count := objc.Send[int](objects, objc.RegisterName("count"))
	// Inspect the names before requesting any data. Materializing one
	// flavor can change which subsequent encodings the system synthesizes.
	items := make([]pasteboardItem, count)
	var inline [12]objc.ID
	kinds := inline[:0]
	for i := 0; i < count; i++ {
		object := objects.Send(objc.RegisterName("objectAtIndex:"), i)
		types := object.Send(objc.RegisterName("types"))
		typeCount := objc.Send[int](types, objc.RegisterName("count"))
		if typeCount == 0 {
			return nil, ErrClipboardUnavailable
		}
		items[i] = make(pasteboardItem, typeCount)
		for j := 0; j < typeCount; j++ {
			kind := types.Send(objc.RegisterName("objectAtIndex:"), j)
			name := cstrings.NSStringToString(kind)
			if name == "" || isLegacyFilePromise(name) {
				return nil, ErrClipboardUnavailable
			}
			if needsLegacyPasteboard(name) {
				original, err := readLegacyPasteboard(b)
				if err != nil {
					return nil, err
				}
				if len(*original) != count {
					return nil, ErrClipboardSnapshotUnavailable
				}
				if err := validateLegacyPasteboardSnapshot(original); err != nil {
					return nil, err
				}
				return []pasteboardItem(*original), nil
			}
			items[i][j].kind = name
			kinds = append(kinds, kind)
		}
	}
	for i, item := range items {
		object := objects.Send(objc.RegisterName("objectAtIndex:"), i)
		for j := range item {
			data := object.Send(objc.RegisterName("dataForType:"), kinds[0])
			if data == 0 {
				return nil, ErrClipboardUnavailable
			}
			item[j].data = bytes.Clone(pasteboardData(data))
			kinds = kinds[1:]
		}
	}
	return items, nil
}

func pasteboardData(data objc.ID) []byte {
	length := objc.Send[int](data, objc.RegisterName("length"))
	ptr := objc.Send[*byte](data, objc.RegisterName("bytes"))
	return unsafe.Slice(ptr, length)
}

func (b nativePasteboard) owns(count int, lease string) bool {
	if b.changeCount() != count {
		return false
	}
	key := pasteboardType(pasteLeaseType)
	value := objc.ID(b).Send(objc.RegisterName("dataForType:"), key)
	return value != 0 && string(pasteboardData(value)) == lease && b.changeCount() == count
}

func pasteboardType(name string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), name)
}

func (b nativePasteboard) replace(expected int, items []pasteboardItem) (int, error) {
	for _, item := range items {
		for _, flavor := range item {
			if flavor.nativeFlags != 0 || needsLegacyPasteboard(flavor.kind) {
				return restoreLegacyPasteboard(b, expected, legacySnapshotFromItems(items))
			}
		}
	}
	// Construct every item before changing ownership, including during restore.
	objects := objc.ID(objc.GetClass("NSMutableArray")).Send(objc.RegisterName("arrayWithCapacity:"), len(items))
	if objects == 0 {
		return expected, ErrClipboardUnavailable
	}
	for _, item := range items {
		object := objc.ID(objc.GetClass("NSPasteboardItem")).Send(objc.RegisterName("new"))
		if object == 0 {
			return expected, ErrClipboardUnavailable
		}
		err := fillPasteboardItem(object, item)
		if err == nil {
			objects.Send(objc.RegisterName("addObject:"), object)
		}
		object.Send(objc.RegisterName("release"))
		if err != nil {
			return expected, err
		}
	}
	if b.changeCount() != expected {
		return expected, errChangedBeforeClear
	}
	count := objc.Send[int](objc.ID(b), objc.RegisterName("clearContents"))
	if count != expected+1 || b.changeCount() != count {
		return expected, ErrClipboardChanged
	}
	if len(items) == 0 {
		return count, nil
	}
	if !objc.Send[bool](objc.ID(b), objc.RegisterName("writeObjects:"), objects) {
		return count, ErrClipboardUnavailable
	}
	after := b.changeCount()
	if after != count && after != count+1 {
		return expected, ErrClipboardChanged
	}
	return after, nil
}

func fillPasteboardItem(object objc.ID, item pasteboardItem) error {
	dataClass := objc.ID(objc.GetClass("NSData"))
	for _, flavor := range item {
		kind := pasteboardType(flavor.kind)
		data := dataClass.Send(objc.RegisterName("dataWithBytes:length:"), unsafe.SliceData(flavor.data), len(flavor.data))
		runtime.KeepAlive(flavor.data)
		if kind == 0 || data == 0 || !objc.Send[bool](object, objc.RegisterName("setData:forType:"), data, kind) {
			return ErrClipboardUnavailable
		}
	}
	return nil
}

// validateDeliveryFocus applies the same policy when binding and when posting.
func validateDeliveryFocus(api *nativeAPI, element uintptr, state snapshot) error {
	return validateDeliveryFocusAtStage(api, element, state, "capture")
}

func validateDeliveryFocusAtStage(api *nativeAPI, element uintptr, state snapshot, stage string) error {
	defer api.observeDirectMetadata()()
	if state.directFinal && state.editableRoot != 0 {
		return validateActiveEditableRoot(api, element, state.editableRoot, state.processID, state.window, stage, state.axTimeout)
	}
	if state.directFinal && !state.focusOnly && state.pasteText && state.marker == 0 {
		return validateDirectFinalPasteElement(api, element, stage)
	}
	if state.directFinal && state.marker != 0 && !state.unicodeText {
		return validateDirectFinalMarkerTarget(api, element, stage)
	}
	if state.directFinal {
		// A valid replacement primitive does not override an explicit focus,
		// protection or editability denial. Keep the stronger checks below too.
		if err := validateDirectFinalPasteElement(api, element, stage); err != nil {
			return err
		}
	}
	if state.directFinal && state.unicodeText {
		if err := validateUnicodeDeliveryRole(api, element, stage); err != nil {
			return err
		}
	}
	if state.ownedText && (state.focusOnly || state.pasteText && state.marker == 0) {
		role, err := api.requiredAttribute(element, "AXRole")
		if err != nil {
			return err
		}
		defer api.cfRelease(role)
		if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
			return ErrNotEditable
		}
		switch {
		case api.stringEquals(role, "AXWindow"), api.stringEquals(role, "AXGroup"),
			api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXUnknown"):
			if err := api.secureState(element); err != nil {
				return err
			}
			if _, err := api.editableAttribute(element); err != nil {
				return err // An explicit AXIsEditable=false still vetoes paste.
			}
			enabled, known, err := api.boolAttribute(element, "AXEnabled")
			if err != nil {
				return err
			}
			if known && !enabled {
				return ErrNotEditable
			}
			return nil
		}
	}
	switch {
	case state.focusOnly:
		return validateIMECaptureElement(api, element)
	case state.pasteText && state.marker == 0:
		return validatePasteElement(api, element)
	default:
		return validateEditableElement(api, element)
	}
}

func validateUnicodeDeliveryRole(api *nativeAPI, element uintptr, stage string) error {
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		reason := "lookup_failed"
		if errors.Is(err, ErrNoFocusedElement) {
			reason = "no_focus"
		}
		return rejectDelivery(err, stage, "unknown", reason)
	}
	defer api.cfRelease(role)
	if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
		return rejectDelivery(ErrNotEditable, stage, "unknown", "invalid_attribute")
	}
	switch {
	case api.stringEquals(role, "AXTextField"), api.stringEquals(role, "AXTextArea"),
		api.stringEquals(role, "AXTextView"), api.stringEquals(role, "AXSearchField"),
		api.stringEquals(role, "AXComboBox"), api.stringEquals(role, "AXWebArea"),
		api.stringEquals(role, "AXGroup"), api.stringEquals(role, "AXScrollArea"),
		api.stringEquals(role, "AXWindow"):
		return nil
	default:
		return rejectDelivery(ErrNotEditable, stage, "other", "unsupported_role")
	}
}

// validateDirectFinalPasteElement permits one direct-final paste for a focused
// text editor or constrained text container without writable AX text attributes.
// It is separate from the older ownedText route so focus-only IME and other
// owned delivery requests do not inherit the added direct-final roles.
func validateDirectFinalPasteElement(api *nativeAPI, element uintptr, stage string) error {
	_, _, err := validateDirectFinalPasteElementWithReason(api, element, stage)
	return err
}

// validateDirectFinalPasteElementWithReason returns a fixed fallback reason
// when a focused text editor has no AX replacement setter or text operation.
// That is a paste candidate for direct-final delivery, not proof that the
// editor is read-only.
func validateDirectFinalPasteElementWithReason(api *nativeAPI, element uintptr, stage string) (fallback, roleClass string, err error) {
	return classifyDirectElement(api, element, stage, false)
}

func protectionFailureReason(err error) string {
	if reason := DeliveryDiagnostics(err).Reason; reason != "" {
		return reason
	}
	switch {
	case errors.Is(err, ErrSecureInput):
		return "secure_input"
	case errors.Is(err, context.DeadlineExceeded):
		return "expired"
	case errors.Is(err, ErrNotEditable):
		return "not_editable"
	default:
		return "lookup_failed"
	}
}

func classifyDirectElement(api *nativeAPI, element uintptr, stage string, paste bool) (fallback, roleClass string, err error) {
	defer api.observeDirectMetadata()()
	if element == 0 {
		return "", "unknown", rejectDelivery(ErrInvalidTarget, stage, "unknown", "no_focus")
	}
	if err := api.checkProtectedPath(element, paste); err != nil {
		reason := protectionFailureReason(err)
		return "", "unknown", rejectDelivery(err, stage, "unknown", reason)
	}
	return classifyDirectLeaf(api, element, stage)
}

// The caller supplies protection evidence. Keep all role and explicit
// denial checks identical for full-path and same-editor observations.
func classifyDirectLeaf(api *nativeAPI, element uintptr, stage string) (fallback, roleClass string, err error) {
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		reason := "lookup_failed"
		if errors.Is(err, ErrNoFocusedElement) {
			reason = "no_focus"
		}
		return "", "unknown", rejectDelivery(err, stage, "unknown", reason)
	}
	defer api.cfRelease(role)
	if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
		return "", "unknown", rejectDelivery(ErrNotEditable, stage, "unknown", "invalid_attribute")
	}
	roleClass, roleAllowed := "other", false
	switch {
	case api.stringEquals(role, "AXTextField"), api.stringEquals(role, "AXTextArea"),
		api.stringEquals(role, "AXTextView"), api.stringEquals(role, "AXSearchField"),
		api.stringEquals(role, "AXComboBox"):
		roleClass, roleAllowed = "editor", true
	case api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXGroup"),
		api.stringEquals(role, "AXScrollArea"), api.stringEquals(role, "AXWindow"),
		api.stringEquals(role, "AXUnknown"):
		roleClass, roleAllowed = "container", true
	}
	if !roleAllowed {
		return "", roleClass, rejectDelivery(ErrNotEditable, stage, roleClass, "unsupported_role")
	}
	editable, err, reason := api.deliveryEditableAttribute(element)
	if err != nil {
		return "", roleClass, rejectDelivery(err, stage, roleClass, reason)
	}
	readOnly, err := api.readOnlyAttribute(element)
	if err != nil {
		reason := "lookup_failed"
		if errors.Is(err, ErrNotEditable) {
			reason = "invalid_attribute"
		}
		return "", roleClass, rejectDelivery(err, stage, roleClass, reason)
	}
	if readOnly {
		return "", roleClass, rejectDelivery(ErrNotEditable, stage, roleClass, "readonly_true")
	}
	enabled, known, err := api.deliveryBooleanAttribute(element, "AXEnabled")
	if err != nil || (known && !enabled) {
		if err != nil {
			return "", roleClass, rejectDelivery(err, stage, roleClass, deliveryAttributeReason(err))
		}
		return "", roleClass, rejectDelivery(ErrNotEditable, stage, roleClass, "disabled")
	}
	focused, known, err := api.deliveryBooleanAttribute(element, "AXFocused")
	if err != nil {
		return "", roleClass, rejectDelivery(err, stage, roleClass, deliveryAttributeReason(err))
	}
	// Electron/Chromium opaque containers returned by AXFocusedUIElement
	// commonly report AXFocused=false even while their frontmost window owns
	// keyboard focus. Keep the strict check for concrete editor controls only.
	if known && !focused && roleClass != "container" {
		return "", roleClass, rejectDelivery(ErrNotEditable, stage, roleClass, "unfocused")
	}
	if roleClass == "editor" && !editable && stage == "capture" {
		// The caller has already ruled out a usable selected-text setter.
		return "setter_unavailable", roleClass, nil
	}
	return "", roleClass, nil
}

func directFinalRoleClass(api *nativeAPI, element uintptr) string {
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return "other"
	}
	defer api.cfRelease(role)
	if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
		return "other"
	}
	switch {
	case api.stringEquals(role, "AXTextField"), api.stringEquals(role, "AXTextArea"),
		api.stringEquals(role, "AXTextView"), api.stringEquals(role, "AXSearchField"),
		api.stringEquals(role, "AXComboBox"), api.stringEquals(role, "AXStaticText"):
		return "editor"
	case api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXGroup"),
		api.stringEquals(role, "AXScrollArea"), api.stringEquals(role, "AXWindow"),
		api.stringEquals(role, "AXUnknown"):
		return "container"
	default:
		return "other"
	}
}

func directFinalEditableRootReference(api *nativeAPI, element uintptr, pid int32, timeout time.Duration) (uintptr, error) {
	root, err := api.optionalAttribute(element, "AXEditableAncestor")
	if err != nil || root == 0 {
		return 0, err
	}
	if api.cfGetTypeID(root) != api.axElementGetTypeID() {
		api.cfRelease(root)
		return 0, nil
	}
	if err := setElementAXTimeout(api, root, timeout); err != nil {
		api.cfRelease(root)
		return 0, err
	}
	var rootPID int32
	if code := api.getPID(root, &rootPID); code != axErrorSuccess {
		api.cfRelease(root)
		return 0, nativeAXError("get editable root PID", code)
	}
	if rootPID != pid {
		api.cfRelease(root)
		return 0, ErrTargetChanged
	}
	return root, nil
}

// Marker operations need an explicit editor signal. When AX omits the range,
// the marker itself is revalidated by confirmSnapshot and remains the selection
// identity for the single native text operation.
func validateDirectFinalMarkerTarget(api *nativeAPI, element uintptr, stage string) error {
	if element == 0 {
		return rejectDelivery(ErrInvalidTarget, stage, "unknown", "no_focus")
	}
	if err := api.secureState(element); err != nil {
		reason := protectionFailureReason(err)
		return rejectDelivery(err, stage, "unknown", reason)
	}
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return rejectDelivery(err, stage, "unknown", "lookup_failed")
	}
	if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
		api.cfRelease(role)
		return rejectDelivery(ErrNotEditable, stage, "unknown", "invalid_attribute")
	}
	textRole := api.stringEquals(role, "AXTextField") || api.stringEquals(role, "AXTextArea") ||
		api.stringEquals(role, "AXTextView") || api.stringEquals(role, "AXSearchField") ||
		api.stringEquals(role, "AXComboBox")
	api.cfRelease(role)
	if !textRole {
		return rejectDelivery(ErrNotEditable, stage, "other", "unsupported_role")
	}
	editable, known, err := api.deliveryBooleanAttribute(element, "AXIsEditable")
	if err != nil {
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	if known && !editable {
		return rejectDelivery(ErrNotEditable, stage, "editor", "editable_false")
	}
	if !known {
		settable, _, err := api.attributeWritability(element, "AXSelectedText")
		if err != nil {
			return rejectDelivery(err, stage, "editor", "lookup_failed")
		}
		if !settable {
			return rejectDelivery(ErrNotEditable, stage, "editor", "setter_unavailable")
		}
	}
	readOnly, err := api.readOnlyAttribute(element)
	if err != nil {
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	if readOnly {
		return rejectDelivery(ErrNotEditable, stage, "editor", "readonly_true")
	}
	enabled, known, err := api.deliveryBooleanAttribute(element, "AXEnabled")
	if err != nil {
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	if known && !enabled {
		return rejectDelivery(ErrNotEditable, stage, "editor", "disabled")
	}
	focused, known, err := api.deliveryBooleanAttribute(element, "AXFocused")
	if err != nil {
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	if known && !focused {
		return rejectDelivery(ErrNotEditable, stage, "editor", "unfocused")
	}
	operation, err := hasTextOperation(api, element)
	if err != nil {
		return rejectDelivery(err, stage, "editor", "lookup_failed")
	}
	if !operation {
		return rejectDelivery(ErrNotEditable, stage, "editor", "missing_selection")
	}
	return nil
}

func axRoleIs(api *nativeAPI, element uintptr, want string) bool {
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return false
	}
	defer api.cfRelease(role)
	return api.cfGetTypeID(role) == api.cfStringGetTypeID() && api.stringEquals(role, want)
}

// captureActiveEditableRoot retains only the root that the focused AX element
// itself reports as its current editable ancestor. The root must be focused,
// enabled, unprotected, and inside the already bound window.
func captureActiveEditableRoot(api *nativeAPI, focused uintptr, pid int32, window uintptr, timeout time.Duration) (uintptr, error) {
	root, err := api.optionalAttribute(focused, "AXEditableAncestor")
	if err != nil {
		return 0, rejectDelivery(err, "capture", "other", "lookup_failed")
	}
	if root == 0 {
		return 0, rejectDelivery(ErrNotEditable, "capture", "other", "not_editable")
	}
	if api.cfGetTypeID(root) != api.axElementGetTypeID() {
		api.cfRelease(root)
		return 0, rejectDelivery(ErrNotEditable, "capture", "other", "invalid_attribute")
	}
	if err := validateActiveEditableRoot(api, focused, root, pid, window, "capture", timeout); err != nil {
		api.cfRelease(root)
		return 0, err
	}
	return root, nil
}

// validateActiveEditableRoot proves that the exact focused static text still
// reports the retained active editor root. The focused element remains the
// snapshot identity; this root supplies only the editor and selection proof.
func validateActiveEditableRoot(api *nativeAPI, focused, expectedRoot uintptr, pid int32, window uintptr, stage string, timeout time.Duration) error {
	if focused == 0 || expectedRoot == 0 || !axRoleIs(api, focused, "AXStaticText") {
		return rejectDelivery(ErrTargetChanged, stage, "other", "target_changed")
	}
	if err := api.secureState(focused); err != nil {
		reason := protectionFailureReason(err)
		return rejectDelivery(err, stage, "other", reason)
	}
	focusedFlag, known, err := api.deliveryBooleanAttribute(focused, "AXFocused")
	if err != nil {
		return rejectDelivery(err, stage, "other", deliveryAttributeReason(err))
	}
	if known && !focusedFlag {
		return rejectDelivery(ErrNotEditable, stage, "other", "unfocused")
	}
	ancestor, err := api.optionalAttribute(focused, "AXEditableAncestor")
	if err != nil {
		return rejectDelivery(err, stage, "other", "lookup_failed")
	}
	if ancestor == 0 {
		return rejectDelivery(ErrTargetChanged, stage, "other", "target_changed")
	}
	defer api.cfRelease(ancestor)
	if api.cfGetTypeID(ancestor) != api.axElementGetTypeID() || api.cfEqual(ancestor, expectedRoot) == 0 {
		return rejectDelivery(ErrTargetChanged, stage, "other", "target_changed")
	}
	if api.cfGetTypeID(expectedRoot) != api.axElementGetTypeID() {
		return rejectDelivery(ErrNotEditable, stage, "other", "invalid_attribute")
	}
	if err := setElementAXTimeout(api, expectedRoot, timeout); err != nil {
		return rejectDelivery(err, stage, "editor", "lookup_failed")
	}
	var rootPID int32
	if code := api.getPID(expectedRoot, &rootPID); code != axErrorSuccess || rootPID != pid {
		return rejectDelivery(ErrTargetChanged, stage, "editor", "target_changed")
	}
	if err := api.secureState(expectedRoot); err != nil {
		reason := protectionFailureReason(err)
		return rejectDelivery(err, stage, "editor", reason)
	}
	role, err := api.requiredAttribute(expectedRoot, "AXRole")
	if err != nil {
		return rejectDelivery(err, stage, "unknown", "lookup_failed")
	}
	if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
		api.cfRelease(role)
		return rejectDelivery(ErrNotEditable, stage, "unknown", "invalid_attribute")
	}
	rootRoleAllowed := api.stringEquals(role, "AXTextField") || api.stringEquals(role, "AXTextArea") ||
		api.stringEquals(role, "AXTextView") || api.stringEquals(role, "AXSearchField") ||
		api.stringEquals(role, "AXComboBox") || api.stringEquals(role, "AXWebArea") ||
		api.stringEquals(role, "AXGroup") || api.stringEquals(role, "AXScrollArea")
	api.cfRelease(role)
	if !rootRoleAllowed {
		return rejectDelivery(ErrNotEditable, stage, "other", "unsupported_role")
	}
	if _, err, reason := api.deliveryEditableAttribute(expectedRoot); err != nil {
		return rejectDelivery(err, stage, "editor", reason)
	}
	readOnly, err := api.readOnlyAttribute(expectedRoot)
	if err != nil {
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	if readOnly {
		return rejectDelivery(ErrNotEditable, stage, "editor", "readonly_true")
	}
	enabled, known, err := api.deliveryBooleanAttribute(expectedRoot, "AXEnabled")
	if err != nil || (known && !enabled) {
		if err == nil {
			err = ErrNotEditable
		}
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	isFocused, known, err := api.deliveryBooleanAttribute(expectedRoot, "AXFocused")
	if err != nil {
		return rejectDelivery(err, stage, "editor", deliveryAttributeReason(err))
	}
	if known && !isFocused {
		return rejectDelivery(ErrNotEditable, stage, "editor", "unfocused")
	}
	currentWindow, err := pasteFocusedWindow(api, pid, expectedRoot, timeout)
	if err != nil {
		return rejectDelivery(err, stage, "editor", "target_changed")
	}
	defer api.cfRelease(currentWindow)
	if window == 0 || api.cfEqual(currentWindow, window) == 0 {
		return rejectDelivery(ErrFocusedWindowChanged, stage, "editor", "target_changed")
	}
	return nil
}

func directFinalTextNeedsControlRejection(role, bundleID string) bool {
	if isTerminalBundleIdentifier(bundleID) {
		return true
	}
	switch role {
	case "AXTextArea", "AXTextView":
		return false
	default:
		return true
	}
}

func isTerminalBundleIdentifier(bundleID string) bool {
	switch bundleID {
	case "com.apple.Terminal", "com.googlecode.iterm2", "com.github.wez.wezterm",
		"com.mitchellh.ghostty", "org.alacritty":
		return true
	default:
		return false
	}
}

func hasDirectFinalControl(text string) bool {
	for _, r := range text {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return true
		}
	}
	return false
}

// validateDirectFinalText rejects control-bearing text before either Unicode
// events or clipboard mutation when the target is a weak container or terminal.
// Native multiline text editors can preserve the complete transcript.
func validateDirectFinalText(api *nativeAPI, state snapshot, text, stage string) error {
	if !state.directFinal || !hasDirectFinalControl(text) {
		return nil
	}
	roleElement := state.element
	if state.editableRoot != 0 {
		roleElement = state.editableRoot
	}
	roleValue, err := api.requiredAttribute(roleElement, "AXRole")
	if err != nil {
		return rejectDelivery(err, stage, "unknown", "lookup_failed")
	}
	if api.cfGetTypeID(roleValue) != api.cfStringGetTypeID() {
		api.cfRelease(roleValue)
		return rejectDelivery(ErrNotEditable, stage, "unknown", "invalid_attribute")
	}
	role := ""
	for _, candidate := range []string{"AXTextArea", "AXTextView", "AXTextField", "AXSearchField", "AXComboBox", "AXWebArea", "AXGroup", "AXScrollArea", "AXWindow", "AXStaticText"} {
		if api.stringEquals(roleValue, candidate) {
			role = candidate
			break
		}
	}
	api.cfRelease(roleValue)
	bundleID, ok := api.bundleID(state.processID)
	if !ok {
		return rejectDelivery(ErrTargetChanged, stage, "unknown", "target_changed")
	}
	if directFinalTextNeedsControlRejection(role, bundleID) {
		return ErrUnsupportedText
	}
	return nil
}

func bundleIdentifierForProcess(pid int32) (string, bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return "", false
	}
	defer pool.Send(objc.RegisterName("drain"))
	app := runningApplication(pid)
	if app == 0 {
		return "", false
	}
	return cstrings.NSStringToString(app.Send(objc.RegisterName("bundleIdentifier"))), true
}

func deliveryAttributeReason(err error) string {
	if reason := DeliveryDiagnostics(err).Reason; reason != "" {
		return reason
	}
	if errors.Is(err, ErrNotEditable) {
		return "invalid_attribute"
	}
	return "lookup_failed"
}

func (api *nativeAPI) deliveryEditableAttribute(element uintptr) (bool, error, string) {
	v, known, err := api.deliveryBooleanAttribute(element, "AXIsEditable")
	if err != nil {
		return false, err, deliveryAttributeReason(err)
	}
	if known && !v {
		return false, ErrNotEditable, "editable_false"
	}
	return v, nil, ""
}

func (api *nativeAPI) deliveryBooleanAttribute(element uintptr, name string) (value, known bool, err error) {
	ref, err := api.optionalAttribute(element, name)
	if err != nil || ref == 0 {
		return false, false, err
	}
	defer api.cfRelease(ref)
	if api.cfGetTypeID(ref) != api.cfBooleanGetTypeID() {
		if name == "AXContainsProtectedContent" {
			return false, true, rejectDelivery(ErrProtectionUnknown, "", "", "protection_invalid")
		}
		return false, true, rejectDelivery(ErrNotEditable, "", "", "invalid_attribute")
	}
	return api.cfBooleanGetValue(ref) != 0, true, nil
}

// Some custom editor hosts expose read-only state separately from
// AXIsEditable. Missing state is not a read-only assertion; malformed state
// fails closed.
func (api *nativeAPI) readOnlyAttribute(element uintptr) (bool, error) {
	value, _, err := api.deliveryBooleanAttribute(element, "AXReadOnly")
	return value, err
}

func validatePasteElement(api *nativeAPI, element uintptr) error {
	return validateFocusedTextTarget(api, element, false)
}

// An AXSelectedText setter disqualifies the paste-only route. It is positive
// editor evidence when an independent copy has ruled out borrowing instead.
func validateFocusedTextTarget(api *nativeAPI, element uintptr, allowSetter bool) error {
	if err := api.secureState(element); err != nil {
		return err
	}
	readOnly, err := api.readOnlyAttribute(element)
	if err != nil {
		return err
	}
	if readOnly {
		return ErrNotEditable
	}
	textRole, err := editorRole(api, element)
	if err != nil {
		return err
	}
	editable, err := api.editableAttribute(element)
	if err != nil {
		return err
	}
	enabled, known, err := api.boolAttribute(element, "AXEnabled")
	if err != nil || (known && !enabled) {
		if err != nil {
			return err
		}
		return ErrNotEditable
	}
	focused, focusKnown, err := api.boolAttribute(element, "AXFocused")
	if err != nil || !focusKnown || !focused {
		if err != nil {
			return err
		}
		return ErrNotEditable
	}
	if !textRole {
		if !editable {
			return errContainerOnly
		}
		protected, known, err := api.boolAttribute(element, "AXContainsProtectedContent")
		if err != nil {
			return err
		}
		if !known || protected {
			return ErrSecureInput
		}
	}
	settable, _, err := api.attributeWritability(element, "AXSelectedText")
	if err != nil {
		return err
	}
	if settable {
		if allowSetter {
			return nil
		}
		return ErrUnsupportedTarget
	}
	settable, _, err = api.attributeWritability(element, "AXValue")
	if err != nil {
		return err
	}
	if !settable && !editable {
		// Some hosts expose their focused editable root without AXIsEditable
		// or writable setters. A selectable/readable text role alone also
		// describes read-only content, so require the host's editable root.
		root, err := api.optionalAttribute(element, "AXEditableAncestor")
		if err != nil {
			return err
		}
		if root == 0 {
			return ErrNotEditable
		}
		defer api.cfRelease(root)
		if api.cfEqual(root, element) == 0 {
			return ErrNotEditable
		}
	}
	marker, _, err := textCapability(api, element)
	if marker != 0 {
		api.cfRelease(marker)
		return ErrUnsupportedTarget
	}
	return err
}

// Capture a window for the paste route as well as the focused element. An
// application root, Finder desktop, or background app cannot own this route.
func pasteFocusedWindow(api *nativeAPI, pid int32, element uintptr, timeout time.Duration) (uintptr, error) {
	if pid <= 0 || int32(os.Getpid()) == pid || !externalPasteApplication(pid) {
		return 0, ErrNotEditable
	}
	root := api.createApplication(pid)
	if root == 0 {
		return 0, ErrNoFrontmostApp
	}
	defer api.cfRelease(root)
	if err := setElementAXTimeout(api, root, timeout); err != nil {
		return 0, err
	}
	window, err := api.requiredAttribute(root, "AXFocusedWindow")
	if err != nil {
		return 0, err
	}
	for _, node := range []uintptr{root, window} {
		protected, err := api.nodeProtection(node)
		if err != nil || protected {
			api.cfRelease(window)
			if err != nil {
				return 0, err
			}
			return 0, ErrSecureInput
		}
	}
	if api.cfGetTypeID(window) != api.axElementGetTypeID() {
		api.cfRelease(window)
		return 0, ErrInvalidTarget
	}
	role, err := api.requiredAttribute(window, "AXRole")
	if err != nil {
		api.cfRelease(window)
		return 0, err
	}
	isWindow := api.cfGetTypeID(role) == api.cfStringGetTypeID() && api.stringEquals(role, "AXWindow")
	api.cfRelease(role)
	if !isWindow {
		api.cfRelease(window)
		return 0, ErrInvalidTarget
	}
	var owner int32
	if api.getPID(window, &owner) != axErrorSuccess || owner != pid {
		api.cfRelease(window)
		return 0, ErrTargetChanged
	}
	err = checkResponderWindow(api, element, window)
	if err != nil {
		api.cfRelease(window)
		return 0, err
	}
	return window, nil
}

func externalPasteApplication(pid int32) bool {
	const regularApplicationPolicy = 0 // NSApplicationActivationPolicyRegular
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return false
	}
	defer pool.Send(objc.RegisterName("drain"))
	app := runningApplication(pid)
	if app == 0 || objc.Send[int](app, objc.RegisterName("activationPolicy")) != regularApplicationPolicy {
		return false
	}
	bundleID := cstrings.NSStringToString(app.Send(objc.RegisterName("bundleIdentifier")))
	bundleID = strings.ToLower(bundleID)
	switch bundleID {
	case "", "com.apple.finder", "com.apple.dock", "com.apple.loginwindow", "com.apple.spotlight",
		"com.apple.controlcenter", "com.apple.notificationcenterui", "com.apple.windowmanager", "dev.mimac.app":
		return false
	default:
		return !strings.HasPrefix(bundleID, "dev.mimac.app.")
	}
}

func (api *nativeAPI) stringEquals(value uintptr, name string) bool {
	str, err := api.makeString(name)
	if err != nil {
		return false
	}
	defer api.cfRelease(str)
	return api.cfEqual(value, str) != 0
}
