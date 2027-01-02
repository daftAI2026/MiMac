//go:build darwin

// [INPUT] 同一窗口的属性、已捕获编辑器、输入复核与文本
// [OUTPUT] 选区身份确认、单次原生写入和分阶段计时回执
// [POS] 原生焦点、选区与文本操作。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	cfStringEncodingUTF8    = uint32(0x08000100)
	axErrorSuccess          = int32(0)
	axErrorCannotComplete   = int32(-25204)
	axErrorAttrUnsupported  = int32(-25205)
	axErrorNotImplemented   = int32(-25208)
	axErrorAPIDisabled      = int32(-25211)
	axErrorNoValue          = int32(-25212)
	axErrorParamUnsupported = int32(-25213)
	axValueCFRange          = uint32(4)
	cfNumberSInt64Type      = int64(4)
)

type nativeAPI struct {
	copyMultiple       func(uintptr, uintptr, uint32, *uintptr) int32
	cfRetain           func(uintptr) uintptr
	cfNullGetTypeID    func() uintptr
	metadata           *directMetadata
	directCaptureCheck *directCaptureCheckTrace
	preflightPostEvent func() bool
	requestPostEvent   func() bool
	eventSourceCreate  func(int32) uintptr
	eventCreate        func(uintptr, uint16, bool) uintptr
	eventSetUnicode    func(uintptr, uint64, *uint16)
	eventGetUnicode    func(uintptr, uint64, *uint64, *uint16)
	eventSetFlags      func(uintptr, uint64)
	eventPostToPID     func(int32, uintptr)
	eventCounter       func(int32, uint32) uint32
	eventKeyState      func(int32, uint16) bool
	axElementGetTypeID func() uintptr

	createApplication           func(int32) uintptr
	copyAttributeValue          func(uintptr, uintptr, *uintptr) int32
	setMessagingTimeout         func(uintptr, float32) int32
	cfStringGetTypeID           func() uintptr
	cfStringGetLength           func(uintptr) int64
	cfStringGetCharacters       func(uintptr, nativeRange, *uint16)
	cfNumberGetTypeID           func() uintptr
	cfNumberGetValue            func(uintptr, int64, unsafe.Pointer) uint8
	copyParameterizedNames      func(uintptr, *uintptr) int32
	copyParameterizedValue      func(uintptr, uintptr, uintptr, *uintptr) int32
	getPID                      func(uintptr, *int32) int32
	isAttributeSettable         func(uintptr, uintptr, *uint8) int32
	setAttributeValue           func(uintptr, uintptr, uintptr) int32
	isProcessTrusted            func() uint8
	isProcessTrustedWithOptions func(uintptr) uint8
	cfDictionaryCreateMutable   func(uintptr, int64, uintptr, uintptr) uintptr
	cfDictionarySetValue        func(uintptr, uintptr, uintptr)
	cfStringCreateCString       func(uintptr, *byte, uint32) uintptr
	cfStringCreateBytes         func(uintptr, *byte, int64, uint32, uint8) uintptr
	cfEqual                     func(uintptr, uintptr) uint8
	cfRelease                   func(uintptr)
	cfGetTypeID                 func(uintptr) uintptr
	cfBooleanGetTypeID          func() uintptr
	cfBooleanGetValue           func(uintptr) uint8
	cfArrayCreateMutable        func(uintptr, int64, uintptr) uintptr
	cfArrayAppendValue          func(uintptr, uintptr)
	cfArrayGetCount             func(uintptr) int64
	cfArrayGetValueAtIndex      func(uintptr, int64) uintptr
	cfArrayGetTypeID            func() uintptr
	axValueGetTypeID            func() uintptr
	axValueGetType              func(uintptr) uint32
	axValueGetValue             func(uintptr, uint32, unsafe.Pointer) uint8
	axValueCreate               func(uint32, unsafe.Pointer) uintptr
	isSecureEventInputOn        func() uint8
	copyNativePointer           func(*uintptr, uintptr, uintptr) uintptr
	trustedCheckPromptKey       uintptr
	cfBooleanTrue               uintptr
	cfBooleanFalse              uintptr
	arrayCallbacks              uintptr
	dictionaryKeyCallbacks      uintptr
	dictionaryValueCallbacks    uintptr
	directInput                 [2]uint32
	directGuard                 *ClipboardGuard
	directMetadataEnabled       bool
	directAXDepth               int
	directDeadline              time.Time
	directWriteRemaining        int64
	directClock                 directWriteClock
	directReserveRetry          bool
	bundleID                    func(int32) (string, bool)

	// Framework handles must outlive every registered function pointer.
	frameworks []uintptr
}

var nativeRuntime struct {
	once sync.Once
	api  *nativeAPI
	err  error
}

type systemNative struct{}

func defaultNative() native { return systemNative{} }

func hasAccessibilityAccess() bool {
	api, err := loadNativeAPI()
	return err == nil && api.isProcessTrusted() != 0
}

func requestAccessibilityAccess() bool {
	api, err := loadNativeAPI()
	if err != nil {
		return false
	}
	if api.isProcessTrusted() != 0 {
		return true
	}
	options := api.cfDictionaryCreateMutable(0, 1, api.dictionaryKeyCallbacks, api.dictionaryValueCallbacks)
	if options == 0 {
		return false
	}
	defer api.cfRelease(options)
	api.cfDictionarySetValue(options, api.trustedCheckPromptKey, api.cfBooleanTrue)
	return api.isProcessTrustedWithOptions(options) != 0
}

func (systemNative) capture(ctx context.Context, request captureRequest) (_ snapshot, resultErr error) {
	state := snapshot{directFinal: request.directFinal, directFinalStep: "anchor"}
	if request.directFinal {
		defer func() {
			resultErr = annotateDirectFinalError(resultErr, state, "capture", "capture_focus", state.directFinalRoute)
		}()
	}
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	api, err := loadNativeAPI()
	if err != nil {
		return snapshot{}, err
	}
	if request.directFinal {
		api = budgetDirectFinalAX(api, request.axTimeout)
		if origin := request.clickOrigin; origin != nil {
			api.directDeadline = origin.directFinalDeadline
			api.directGuard = origin.directGuard
		}
		state.directFinalDeadline = api.directDeadline
		defer func() { state.directFinalAXDepth = api.directAXDepth }()
	}
	if api.isProcessTrusted() == 0 {
		return snapshot{}, ErrPermissionDenied
	}
	if secureEventInputEnabled(api) {
		return snapshot{}, rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}

	frontPID, err := frontmostProcessID()
	if err != nil {
		return snapshot{}, err
	}
	if request.pid > 0 && frontPID != request.pid {
		return snapshot{}, ErrTargetChanged
	}
	if (request.ownedText || request.directFinal) && !externalPasteApplication(frontPID) {
		return snapshot{}, ErrNotEditable
	}
	// The anchor and capability belong to one initial observation. Their
	// window and application references frequently form the editor's tail.
	// Drop it before any refetch or independent focus check.
	var endPass1Meta func()
	if request.directFinal {
		endPass1Meta = api.observeDirectMetadata()
		defer func() {
			if endPass1Meta != nil {
				endPass1Meta()
				endPass1Meta = nil
			}
		}()
	}
	var anchor directFinalAnchor
	var element uintptr
	var elementPID int32
	if request.directFinal {
		var reads int
		anchor, element, elementPID, reads, state.directFinalAXCode, state.directFinalStep, err = captureDirectFinalAnchorAndFocus(api, frontPID, request.axTimeout)
		if state.directFinalAXCode != 0 {
			state.directFinalFirstAXStep = state.directFinalStep
		}
		recordDirectFinalAXStep(&state, state.directFinalStep, err)
		if err != nil {
			return snapshot{}, err
		}
		state.directFinalReads = reads
		if reads != 0 {
			api.resetDirectMetadata()
		}
	} else {
		element, elementPID, err = focusedElementWithTimeout(api, frontPID, request.axTimeout)
		if request.pid > 0 && request.prepareEditor &&
			(errors.Is(err, ErrNoFocusedElement) || (err == nil && focusIsContainer(api, element))) {
			if element != 0 {
				api.cfRelease(element)
			}
			// Electron keeps renderer accessibility off until an assistive
			// technology requests it. Only try its documented per-process switch
			// from the Apple/Hex dictation start and only for that exact process/window.
			// Failure is best-effort: recognition does not depend on an AX text target.
			element, elementPID, err = prepareRendererForFrontmostWindow(ctx, api, request.pid, true)
		}
	}
	if err != nil {
		return snapshot{}, err
	}
	state = snapshot{
		directFinalStep: "capability",
		processID:       elementPID, element: element, axTimeout: request.axTimeout,
		requireEmptyField: request.captureEmptyField, verifyAX: request.finalDelivery,
		focusOnly: request.focusOnly, ownedText: request.ownedText, directFinal: request.directFinal,
		directFinalReads: state.directFinalReads, directFinalAXCode: state.directFinalAXCode,
		directFinalFirstAXStep: state.directFinalFirstAXStep,
		directFinalDeadline:    api.directDeadline, directInput: api.directInput,
	}
	if request.directFinal {
		state.directPointer = primaryPointerCounts(api)
		if api.eventCounter != nil {
			state.directWheel = api.eventCounter(1, 22)
		}
		matrixCaptureFault(api)
		state.processStart, state.window = anchor.processStart, anchor.window
		anchor.window = 0 // The snapshot now owns the retained window.
	}
	releaseElement := true
	releaseEditableRoot := true
	defer func() {
		if releaseElement {
			var editableRoot uintptr
			if releaseEditableRoot {
				editableRoot = state.editableRoot
			}
			releaseCFReferences(api, state.window, editableRoot, state.directFinalRoot, state.directParentHint, element)
		}
	}()
	if frontPID != elementPID {
		return snapshot{}, ErrTargetChanged
	}
	if !request.directFinal {
		if err := setElementAXTimeout(api, element, request.axTimeout); err != nil {
			return snapshot{}, err
		}
	}
	if request.focusOnly {
		if err := validateDeliveryFocus(api, element, state); err != nil {
			return snapshot{}, err
		}
		state.window, err = pasteFocusedWindow(api, elementPID, element, request.axTimeout)
		if err != nil {
			return snapshot{}, err
		}
	} else if request.directFinal {
		probe := func() error { return readDirectCapability(api, &state) }
		if err := firstDirectRead(api, &state, probe); err != nil {
			// Discard the failed pass. Keep the replacement leaf's own
			// one-use selection slot until binding, as on the first attempt.
			api.resetDirectMetadata()
			if err := retryDirectFinalRead(api, &state, &element, err, probe, confirmDirectFinalAnchor); err != nil {
				return snapshot{}, err
			}
		}
	} else if editableErr := validateEditableElement(api, element); editableErr != nil {
		if !request.finalDelivery || !request.ownedText || !errors.Is(editableErr, ErrNotEditable) || DeliveryDiagnostics(editableErr).Reason == "invalid_attribute" {
			return snapshot{}, editableErr
		}
		state.pasteText = true
		if err := validateDeliveryFocus(api, element, state); err != nil {
			return snapshot{}, err
		}
	}
	if (request.finalDelivery && !request.directFinal) || request.focusOnly {
		state.processStart = runningApplicationStart(elementPID)
		if state.processStart == 0 {
			return snapshot{}, ErrTargetChanged
		}
	}
	if request.finalDelivery {
		state.capturedAt = time.Now()
		if state.window == 0 {
			state.window, err = pasteFocusedWindow(api, elementPID, element, request.axTimeout)
			if err != nil {
				return snapshot{}, err
			}
		}
	}
	if !request.directFinal && !state.focusOnly && !state.pasteText {
		state.marker, state.unicodeText, err = textCapability(api, element)
		if err != nil {
			return snapshot{}, err
		}
		if state.ownedText && state.unicodeText {
			state.pasteText = true
		}
	}
	releaseMarker := true
	defer func() {
		if releaseMarker && state.marker != 0 {
			api.cfRelease(state.marker)
		}
	}()
	state.directFinalStep = "selection"
	selectionElement := element
	if state.directRequiresRoot {
		selectionElement = state.directFinalRoot
	}
	if state.editableRoot != 0 {
		selectionElement = state.editableRoot
	}
	selection, err := selectedRangeIfAvailable(api, selectionElement, true)
	if err != nil && request.directFinal {
		recordDirectFinalAXStep(&state, "selection", err)
		if endPass1Meta != nil {
			endPass1Meta()
			endPass1Meta = nil
		}
		var retriedSelection uintptr
		err = retryDirectFinalCaptureOperation(api, &state, &element, err, func() error {
			selectionElement = element
			if state.directRequiresRoot {
				selectionElement = state.directFinalRoot
			}
			if state.editableRoot != 0 {
				selectionElement = state.editableRoot
			}
			retriedSelection, err = selectedRangeIfAvailable(api, selectionElement, true)
			return err
		})
		if err == nil {
			selection = retriedSelection
		} else if retriedSelection != 0 {
			api.cfRelease(retriedSelection)
		}
	}
	if err != nil {
		return snapshot{}, err
	}
	state.selection = selection
	releaseSelection := true
	defer func() {
		if releaseSelection && selection != 0 {
			api.cfRelease(selection)
		}
	}()
	if selection == 0 && !state.pasteText && !state.focusOnly {
		if request.finalDelivery && request.directFinal && state.marker == 0 {
			state.pasteText = true
			if err := validateDeliveryFocus(api, element, state); err != nil {
				return snapshot{}, err
			}
		} else if request.finalDelivery && request.directFinal && state.marker != 0 && !state.unicodeText {
			// The marker remains the authoritative replacement selection when a
			// custom editor exposes AXTextOperation but no CFRange selection.
		} else {
			return snapshot{}, ErrNotEditable
		}
	}
	if request.captureEmptyField {
		state.fieldEmpty, state.fieldEmptyKnown = api.fieldIsEmpty(element)
	}
	if state.focusOnly {
		state.marker, err = api.optionalAttribute(element, "AXSelectedTextMarkerRange")
		if err != nil {
			return snapshot{}, err
		}
		state.imeField = hasIMECaptureField(api, state)
	}

	if (state.unicodeText || state.pasteText) && !api.preflightPostEvent() {
		return snapshot{}, ErrPostEventPermissionDenied
	}
	if request.directFinal {
		state.directFinalRoute = directFinalTransport(state)
	}

	if endPass1Meta != nil {
		endPass1Meta()
		endPass1Meta = nil
	}
	// Fail closed if the foreground process, focused element, or selection moved
	// while the initial snapshot was being assembled.
	if state.directFinal {
		state.directFinalStep = "capture_check"
		finishCaptureCheck := beginDirectCaptureCheck(api, &state)
		if state.directFinalRoute == "pid_paste" {
			directCaptureCheckStep(api, "role")
			err = firstDirectRead(api, &state, func() error { return pinPasteEditor(api, &state) })
		}
		if err != nil {
			err = retryPasteResponder(api, &state, "", err)
		} else {
			err = directFinalConfirmOrRefetch(api, &state, "")
		}
		if finishCaptureCheck != nil {
			err = finishCaptureCheck(err)
		}
		element, selection = state.element, state.selection
	} else {
		err = confirmSnapshot(api, state)
	}
	if err != nil {
		return snapshot{}, err
	}
	state.directFinalAXDepth = api.directAXDepth
	releaseElement = false
	releaseEditableRoot = false
	releaseSelection = false
	releaseMarker = false
	return state, nil
}

type directFinalAnchor struct {
	processID    int32
	processStart float64
	window       uintptr
}

var errDirectFinalRebindRequired = errors.New("textoutput: direct-final target requires a validated rebind")

type directFinalFocusReadError struct {
	cause     error
	refetches int
	axCode    int32
}

func (e *directFinalFocusReadError) Error() string               { return e.cause.Error() }
func (e *directFinalFocusReadError) Unwrap() error               { return e.cause }
func (e *directFinalFocusReadError) DeliveryFocusRefetches() int { return e.refetches }
func (e *directFinalFocusReadError) DeliveryAXCode() int32       { return e.axCode }

// Only the initial capability read supplies an anchor verifier. Once we
// start binding selection evidence, a retry must match the original field.
func retryDirectFinalCaptureOperation(api *nativeAPI, state *snapshot, element *uintptr, cause error, operation func() error) error {
	return retryDirectFinalRead(api, state, element, cause, operation, nil)
}

func retryDirectFinalRead(api *nativeAPI, state *snapshot, element *uintptr, cause error, operation func() error, confirm confirmCaptureAnchor) error {
	if cause == nil || operation == nil || state == nil || element == nil || !state.directFinal || state.directFinalReads >= 1 ||
		!IsTransientFocusError(cause) {
		return cause
	}
	var trigger *axCallError
	if !errors.As(cause, &trigger) {
		return cause
	}
	triggerCode := trigger.code
	if err := checkDirectFinalBudget(api); err != nil {
		return &directFinalFocusReadError{cause: err, axCode: triggerCode}
	}
	remaining := state.axTimeout
	if !api.directDeadline.IsZero() {
		remaining = min(remaining, time.Until(api.directDeadline))
	}
	if remaining <= 0 {
		return &directFinalFocusReadError{cause: context.DeadlineExceeded, axCode: triggerCode}
	}
	anchor := directFinalAnchor{processID: state.processID, processStart: state.processStart, window: state.window}
	fresh, pid, err := focusedElementWithTimeout(api, state.processID, remaining)
	if err != nil {
		return &directFinalFocusReadError{cause: err, refetches: 1, axCode: triggerCode}
	}
	keep := false
	defer func() {
		if !keep {
			api.cfRelease(fresh)
		}
	}()
	if confirm != nil {
		if pid != state.processID {
			return &directFinalFocusReadError{cause: ErrFocusedElementChanged, refetches: 1, axCode: triggerCode}
		}
		candidate, err := rebuildDirectCapability(api, *state, fresh, triggerCode, confirm)
		if err != nil {
			return &directFinalFocusReadError{cause: err, refetches: 1, axCode: triggerCode}
		}
		releaseCFReferences(api, state.directFinalRoot, *element)
		*element, *state, keep = fresh, candidate, true
		return nil
	}
	if pid != state.processID || api.cfEqual(fresh, *element) == 0 {
		return &directFinalFocusReadError{cause: ErrFocusedElementChanged, refetches: 1, axCode: triggerCode}
	}
	// Release this observation before confirming the foreground anchor.
	end := api.observeDirectMetadata()
	if err := api.secureState(fresh); err != nil {
		end()
		return &directFinalFocusReadError{cause: err, refetches: 1, axCode: triggerCode}
	}
	old := *element
	*element, state.element = fresh, fresh
	state.directFinalReads, state.directFinalAXCode = 1, triggerCode
	keep = true
	if old != 0 {
		api.cfRelease(old)
	}
	err = operation()
	end()
	if err != nil {
		return &directFinalFocusReadError{cause: err, refetches: 1, axCode: triggerCode}
	}
	if err := confirmDirectFinalAnchor(api, anchor, remaining); err != nil {
		return &directFinalFocusReadError{cause: err, refetches: 1, axCode: triggerCode}
	}
	return checkDirectFinalBudget(api)
}

func captureDirectFinalAnchorAndFocus(api *nativeAPI, pid int32, timeout time.Duration) (directFinalAnchor, uintptr, int32, int, int32, string, error) {
	if pid <= 0 {
		return directFinalAnchor{}, 0, 0, 0, 0, "anchor", ErrNoFrontmostApp
	}
	if api.directMetadataEnabled && api.copyMultiple != nil {
		frontPID, err := frontmostProcessID()
		if err != nil {
			return directFinalAnchor{}, 0, 0, 0, 0, "anchor", err
		}
		if frontPID != pid {
			return directFinalAnchor{}, 0, 0, 0, 0, "anchor", ErrTargetChanged
		}
		started := runningApplicationStart(pid)
		if started == 0 {
			return directFinalAnchor{}, 0, 0, 0, 0, "anchor", ErrTargetChanged
		}
		endMeta := api.observeDirectMetadata()
		root := api.createApplication(pid)
		if root == 0 {
			endMeta()
			return directFinalAnchor{}, 0, 0, 0, 0, "anchor", ErrNoFrontmostApp
		}
		if err := setElementAXTimeout(api, root, timeout); err != nil {
			api.cfRelease(root)
			endMeta()
			return directFinalAnchor{}, 0, 0, 0, 0, "anchor", err
		}
		api.directReserveRetry = true
		window, frontmost, frontKnown, focused, usedBatch, err := api.readDirectAppBatch(root, true)
		api.directReserveRetry = false
		if usedBatch && err == nil {
			secErr := api.secureState(root)
			api.cfRelease(root)
			if secErr != nil {
				releaseCFReferences(api, window, focused)
				endMeta()
				return directFinalAnchor{}, 0, 0, 0, 0, "anchor", secErr
			}
			if !frontKnown || !frontmost {
				releaseCFReferences(api, window, focused)
				endMeta()
				return directFinalAnchor{}, 0, 0, 0, 0, "anchor", ErrTargetChanged
			}
			reads, trigger, err := validateCapturedWindow(api, window, pid)
			if err != nil {
				releaseCFReferences(api, window, focused)
				endMeta()
				return directFinalAnchor{}, 0, 0, reads, trigger, "anchor", err
			}
			var elementPID int32
			if code := api.getPID(focused, &elementPID); code != axErrorSuccess || elementPID <= 0 {
				releaseCFReferences(api, window, focused)
				endMeta()
				if code != axErrorSuccess {
					return directFinalAnchor{}, 0, 0, reads, trigger, "focus", nativeAXError("get focused element PID", code)
				}
				return directFinalAnchor{}, 0, 0, reads, trigger, "focus", ErrNoFocusedElement
			}
			endMeta()
			return directFinalAnchor{processID: pid, processStart: started, window: window}, focused, elementPID, reads, trigger, "anchor", nil
		}
		api.cfRelease(root)
		releaseCFReferences(api, window, focused)
		endMeta()
		if usedBatch && !IsTransientFocusError(err) {
			step := "anchor"
			if errors.Is(err, ErrNoFocusedElement) {
				step = "focus"
			}
			return directFinalAnchor{}, 0, 0, 0, 0, step, err
		}
		api.resetDirectMetadata()
	}
	anchor, err := captureDirectFinalAnchor(api, pid, timeout)
	if err != nil {
		return directFinalAnchor{}, 0, 0, 0, 0, "anchor", err
	}
	element, elementPID, reads, axCode, err := focusedDirectFinalElement(api, pid, timeout)
	if err != nil {
		api.cfRelease(anchor.window)
		return directFinalAnchor{}, 0, 0, reads, axCode, "focus", err
	}
	return anchor, element, elementPID, reads, axCode, "focus", nil
}

// The application already returned both the window and the focused element.
// Spend the single refetch on that window only, keeping the original element,
// input counters and deadline. Cached attribute errors must not survive it.
func validateCapturedWindow(api *nativeAPI, window uintptr, pid int32) (int, int32, error) {
	err := validateDirectFinalWindowRef(api, window, pid)
	if err == nil || DeliveryDiagnostics(err).AXCode != axErrorCannotComplete {
		return 0, 0, err
	}
	if err := checkDirectFinalBudget(api); err != nil {
		return 0, axErrorCannotComplete, err
	}
	api.resetDirectMetadata()
	if err := validateDirectFinalWindowRef(api, window, pid); err != nil {
		return 1, axErrorCannotComplete, &directFinalFocusReadError{cause: err, refetches: 1, axCode: axErrorCannotComplete}
	}
	return 1, axErrorCannotComplete, nil
}

func validateDirectFinalWindowRef(api *nativeAPI, window uintptr, pid int32) error {
	if api.cfGetTypeID(window) != api.axElementGetTypeID() {
		return ErrInvalidTarget
	}
	var windowPID int32
	if code := api.getPID(window, &windowPID); code != axErrorSuccess || windowPID != pid {
		if code != axErrorSuccess {
			return nativeAXError("get focused window PID", code)
		}
		return ErrTargetChanged
	}
	role, err := api.requiredAttribute(window, "AXRole")
	if err != nil {
		return err
	}
	valid := api.cfGetTypeID(role) == api.cfStringGetTypeID() && api.stringEquals(role, "AXWindow")
	api.cfRelease(role)
	if !valid {
		return ErrInvalidTarget
	}
	return api.secureState(window)
}

func captureDirectFinalAnchor(api *nativeAPI, pid int32, timeout time.Duration) (directFinalAnchor, error) {
	if pid <= 0 {
		return directFinalAnchor{}, ErrNoFrontmostApp
	}
	frontPID, err := frontmostProcessID()
	if err != nil {
		return directFinalAnchor{}, err
	}
	if frontPID != pid {
		return directFinalAnchor{}, ErrTargetChanged
	}
	started := runningApplicationStart(pid)
	if started == 0 {
		return directFinalAnchor{}, ErrTargetChanged
	}
	window, err := directFinalFocusedWindow(api, pid, timeout)
	if err != nil {
		return directFinalAnchor{}, err
	}
	return directFinalAnchor{processID: pid, processStart: started, window: window}, nil
}

func directFinalFocusedWindow(api *nativeAPI, pid int32, timeout time.Duration) (uintptr, error) {
	defer api.observeDirectMetadata()()
	root := api.createApplication(pid)
	if root == 0 {
		return 0, ErrNoFrontmostApp
	}
	defer api.cfRelease(root)
	if err := setElementAXTimeout(api, root, timeout); err != nil {
		return 0, err
	}
	window, front, known, _, usedBatch, err := api.readDirectAppBatch(root, false)
	if usedBatch {
		if err != nil {
			return 0, err
		}
		if err := api.secureState(root); err != nil {
			api.cfRelease(window)
			return 0, err
		}
		if err := validateDirectFinalWindowRef(api, window, pid); err != nil {
			api.cfRelease(window)
			return 0, err
		}
		if !known || !front {
			api.cfRelease(window)
			return 0, ErrTargetChanged
		}
		return window, nil
	}
	if err := api.secureState(root); err != nil {
		return 0, err
	}
	window, err = api.requiredAttribute(root, "AXFocusedWindow")
	if err != nil {
		return 0, err
	}
	if err := validateDirectFinalWindowRef(api, window, pid); err != nil {
		api.cfRelease(window)
		return 0, err
	}
	// NSWorkspace can still expose the previous activation while the host
	// is busy. Check the anchored application itself before accepting it.
	front, known, err = api.deliveryBooleanAttribute(root, "AXFrontmost")
	if err != nil || !known || !front {
		api.cfRelease(window)
		if err != nil {
			return 0, err
		}
		return 0, ErrTargetChanged
	}
	return window, nil
}

func confirmDirectFinalAnchor(api *nativeAPI, expected directFinalAnchor, timeout time.Duration) error {
	if expected.processID <= 0 || expected.processStart == 0 || expected.window == 0 {
		return ErrInvalidTarget
	}
	if secureEventInputEnabled(api) {
		return rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	frontPID, err := frontmostProcessID()
	if err != nil {
		return err
	}
	if frontPID != expected.processID || runningApplicationStart(expected.processID) != expected.processStart {
		return ErrTargetChanged
	}
	window, err := directFinalFocusedWindow(api, expected.processID, timeout)
	if err != nil {
		return err
	}
	sameWindow := api.cfEqual(window, expected.window) != 0
	api.cfRelease(window)
	if !sameWindow {
		return ErrFocusedWindowChanged
	}
	frontPID, err = frontmostProcessID()
	if err != nil {
		return err
	}
	if frontPID != expected.processID || runningApplicationStart(expected.processID) != expected.processStart {
		return ErrTargetChanged
	}
	return checkDirectFinalBudget(api)
}

func focusedDirectFinalElement(api *nativeAPI, pid int32, timeout time.Duration) (uintptr, int32, int, int32, error) {
	if err := checkDirectFinalBudget(api); err != nil {
		return 0, 0, 0, 0, err
	}
	timeout = min(timeout, time.Until(api.directDeadline))
	// Reserve part of the original lease for a single CannotComplete retry.
	// The bridge reapplies timeouts per attribute, including the app root.
	api.directReserveRetry = true
	return focusedDirectFinalElementWith(timeout, func(remaining time.Duration) (uintptr, int32, error) {
		if err := checkDirectFinalBudget(api); err != nil {
			return 0, 0, err
		}
		defer func() { api.directReserveRetry = false }()
		return focusedElementWithTimeout(api, pid, remaining)
	})
}

func focusedDirectFinalElementWith(timeout time.Duration, read func(time.Duration) (uintptr, int32, error)) (uintptr, int32, int, int32, error) {
	if timeout <= 0 || read == nil {
		return 0, 0, 0, 0, &directFinalFocusReadError{cause: ErrInvalidTarget}
	}
	started := time.Now()
	element, pid, err := read(timeout)
	if err == nil {
		return element, pid, 0, 0, nil
	}
	var ax *axCallError
	if !errors.As(err, &ax) || (ax.code != axErrorInvalidUIElement && ax.code != axErrorCannotComplete) {
		return 0, 0, 0, 0, &directFinalFocusReadError{cause: err}
	}
	triggerAXCode := ax.code
	remaining := timeout - time.Since(started)
	if remaining <= 0 {
		return 0, 0, 0, triggerAXCode, &directFinalFocusReadError{cause: err, axCode: triggerAXCode}
	}
	element, pid, retryErr := read(remaining)
	if retryErr != nil {
		return 0, 0, 1, triggerAXCode, &directFinalFocusReadError{cause: retryErr, refetches: 1, axCode: triggerAXCode}
	}
	return element, pid, 1, triggerAXCode, nil
}

func directFinalTransport(state snapshot) string {
	switch {
	case state.unicodeText:
		return "unicode_event"
	case state.pasteText:
		return "pid_paste"
	case state.marker != 0:
		return "ax_text_operation"
	default:
		return "ax_selected_text"
	}
}

func directFinalConfirmOrRefetch(api *nativeAPI, state *snapshot, text string) error {
	if state.directFinal && state.directFinalRoute == "pid_paste" {
		return confirmPasteResponder(api, state, text)
	}
	confirm := func() error { return confirmSnapshot(api, *state) }
	err := firstDirectRead(api, state, confirm)
	if state.directFinalRoute == "ax_text_operation" && state.directFinalStep == "write" && errors.Is(err, ErrSelectionChanged) &&
		DeliveryDiagnostics(err).Reason == "missing_selection" {
		return confirmMissingMarkerRange(api, state, err, confirm)
	}
	return directFinalRecoverBeforeSend(api, state, text, err)
}

// Call only from checks that cannot have changed the document. A fresh
// snapshot consumes the sole retry even if a later preflight fails.
func directFinalRecoverBeforeSend(api *nativeAPI, state *snapshot, text string, err error) error {
	if err == nil || !state.directFinal || state.directInputRecheck || state.directFinalReads >= 1 || (!IsTransientFocusError(err) && !errors.Is(err, errDirectFinalRebindRequired)) {
		return err
	}
	if budgetErr := checkDirectFinalBudget(api); budgetErr != nil {
		return &directFinalFocusReadError{cause: budgetErr, axCode: DeliveryDiagnostics(err).AXCode}
	}
	startDirectRefetch(api)
	trigger := DeliveryDiagnostics(err).AXCode
	updated, refetchErr := rebindDirectFinalSnapshot(api, *state, text, state.axTimeout, trigger)
	if refetchErr != nil {
		return &directFinalFocusReadError{cause: refetchErr, refetches: 1, axCode: trigger}
	}
	adoptDirectFinalSnapshot(api, state, updated)
	return nil
}

func rebindDirectFinalSnapshot(api *nativeAPI, expected snapshot, text string, timeout time.Duration, triggerAXCode int32) (snapshot, error) {
	if !expected.directFinal || expected.directFinalReads >= 1 || expected.processID <= 0 ||
		expected.processStart == 0 || expected.window == 0 || expected.capturedAt.IsZero() ||
		time.Since(expected.capturedAt) > finalTargetLifetime {
		return snapshot{}, ErrTargetChanged
	}
	if timeout <= 0 {
		return snapshot{}, ErrTargetChanged
	}
	directCaptureCheckStep(api, "permission")
	if api.isProcessTrusted() == 0 {
		return snapshot{}, ErrPermissionDenied
	}
	directCaptureCheckStep(api, "secure_input")
	if secureEventInputEnabled(api) {
		return snapshot{}, rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	anchor := directFinalAnchor{processID: expected.processID, processStart: expected.processStart, window: expected.window}
	directCaptureCheckStep(api, "anchor")
	if err := confirmDirectFinalAnchor(api, anchor, timeout); err != nil {
		return snapshot{}, err
	}
	directCaptureCheckStep(api, "focus")
	element, pid, err := focusedElementWithTimeout(api, expected.processID, timeout)
	if err != nil {
		return snapshot{}, err
	}
	window, selection, marker, editableRoot, directRoot := uintptr(0), uintptr(0), uintptr(0), uintptr(0), uintptr(0)
	keep := false
	defer func() {
		if !keep {
			releaseCFReferences(api, window, selection, marker, editableRoot, directRoot, element)
		}
	}()
	if pid != expected.processID {
		return snapshot{}, ErrTargetChanged
	}
	if err := setElementAXTimeout(api, element, timeout); err != nil {
		return snapshot{}, err
	}
	directCaptureCheckStep(api, "editable_root")
	defer api.observeDirectMetadata()()
	elementSame := api.cfEqual(element, expected.element) != 0
	if !elementSame {
		if !directFinalSameEditorRoot(api, expected, element) {
			return snapshot{}, ErrFocusedElementChanged
		}
		if expected.directFinalRole == "editor" && expected.selection == 0 && expected.marker == 0 {
			return snapshot{}, ErrSelectionChanged
		}
	}
	directCaptureCheckStep(api, "protection")
	roleClass, fallback := "", ""
	if expected.editableRoot != 0 && axRoleIs(api, element, "AXStaticText") {
		if err := validateActiveEditableRoot(api, element, expected.editableRoot, expected.processID, expected.window, "revalidate", timeout); err != nil {
			return snapshot{}, err
		}
		roleClass, fallback = "editor", "setter_unavailable"
		editableRoot, err = captureActiveEditableRoot(api, element, expected.processID, expected.window, timeout)
		if err != nil {
			return snapshot{}, err
		}
		if api.cfEqual(editableRoot, expected.editableRoot) == 0 {
			return snapshot{}, ErrTargetChanged
		}
	} else {
		fallback, roleClass, err = validateDirectFinalPasteElementWithReason(api, element, "revalidate")
		if err != nil {
			return snapshot{}, err
		}
		if expected.editableRoot != 0 {
			editableRoot, err = captureActiveEditableRoot(api, element, expected.processID, expected.window, timeout)
			if err != nil {
				return snapshot{}, err
			}
			if api.cfEqual(editableRoot, expected.editableRoot) == 0 {
				return snapshot{}, ErrTargetChanged
			}
		}
	}
	if expected.directFinalRoot != 0 || api.cfEqual(element, expected.element) != 0 {
		directCaptureCheckStep(api, "editable_root")
		directRoot, err = directFinalEditableRootReference(api, element, expected.processID, timeout)
		if err != nil {
			return snapshot{}, err
		}
		if expected.directFinalRoot != 0 && (directRoot == 0 || api.cfEqual(directRoot, expected.directFinalRoot) == 0) {
			return snapshot{}, ErrTargetChanged
		}
	}
	directCaptureCheckStep(api, "window")
	window, err = directFinalFocusedWindow(api, expected.processID, timeout)
	if err != nil {
		return snapshot{}, err
	}
	if api.cfEqual(window, expected.window) == 0 {
		return snapshot{}, ErrFocusedWindowChanged
	}
	selectionElement := element
	if editableRoot != 0 {
		selectionElement = editableRoot
	}
	directCaptureCheckStep(api, "selection")
	selection, err = selectedRangeIfAvailable(api, selectionElement, true)
	if err != nil {
		return snapshot{}, err
	}
	if expected.selection == 0 {
		if selection != 0 {
			return snapshot{}, ErrSelectionChanged
		}
	} else if selection == 0 || api.cfEqual(selection, expected.selection) == 0 {
		return snapshot{}, ErrSelectionChanged
	}
	if expected.marker != 0 {
		directCaptureCheckStep(api, "marker")
		marker, err = api.requiredAttribute(element, "AXSelectedTextMarkerRange")
		if err != nil {
			return snapshot{}, err
		}
		if api.cfEqual(marker, expected.marker) == 0 {
			directCaptureCheckReject(api, "marker_changed")
			return snapshot{}, ErrSelectionChanged
		}
	}
	if expected.requireEmptyField {
		directCaptureCheckStep(api, "empty_field")
		empty, known := api.fieldIsEmpty(element)
		if !known || !empty {
			return snapshot{}, ErrTargetChanged
		}
	}
	updated := expected
	updated.element, updated.window, updated.selection = element, window, selection
	updated.marker, updated.editableRoot, updated.directFinalRoot = marker, editableRoot, directRoot
	updated.directFinalRole, updated.directFinalReason = roleClass, fallback
	updated.directFinalReads = 1
	if triggerAXCode != 0 {
		updated.directFinalAXCode = triggerAXCode
	}
	if text != "" {
		directCaptureCheckStep(api, "text")
		if err := validateDirectFinalText(api, updated, text, "revalidate"); err != nil {
			return snapshot{}, err
		}
	}
	if err := confirmSnapshot(api, updated); err != nil {
		return snapshot{}, err
	}
	if (updated.unicodeText || updated.pasteText) && !api.preflightPostEvent() {
		return snapshot{}, ErrPostEventPermissionDenied
	}
	keep = true
	return updated, nil
}

func adoptDirectFinalSnapshot(api *nativeAPI, state *snapshot, updated snapshot) {
	owner := state.directFinalLive
	old := *state
	if owner != nil {
		updated.directFinalLive = owner
		*owner = updated
	}
	releaseCFReferences(api, old.window, old.marker, old.editableRoot, old.directFinalRoot, old.selection, old.element)
	*state = updated
}

const (
	manualAccessibilityFocusWaitLimit = 3 * time.Second
	manualAccessibilityRetryInterval  = 50 * time.Millisecond
)

// Prepare the renderer only for the same foreground application and window.
// Relay leaves subsequent discovery to its existing read-only samples.
func prepareRendererForFrontmostWindow(ctx context.Context, api *nativeAPI, pid int32, wait bool) (uintptr, int32, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if api == nil || pid <= 0 {
		return 0, 0, ErrNoFocusedElement
	}
	frontPID, err := frontmostProcessID()
	if err != nil {
		return 0, 0, err
	}
	if frontPID != pid {
		return 0, 0, ErrTargetChanged
	}
	if secureEventInputEnabled(api) {
		return 0, 0, rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	root := api.createApplication(pid)
	if root == 0 {
		return 0, 0, ErrNoFocusedElement
	}
	defer api.cfRelease(root)
	if err := setElementAXTimeout(api, root, relayAXTimeout); err != nil {
		return 0, 0, err
	}
	window, err := api.optionalAttribute(root, "AXFocusedWindow")
	if err != nil || window == 0 {
		return 0, 0, ErrNoFocusedElement
	}
	defer api.cfRelease(window)
	var windowPID int32
	if code := api.getPID(window, &windowPID); code != axErrorSuccess || windowPID != pid {
		return 0, 0, ErrTargetChanged
	}
	started := runningApplicationStart(pid)
	if started == 0 {
		return 0, 0, ErrTargetChanged
	}
	validateOriginalWindow := func() error {
		if secureEventInputEnabled(api) {
			return rejectDelivery(ErrSecureInput, "", "", "secure_event")
		}
		currentPID, pidErr := frontmostProcessID()
		if pidErr != nil {
			return pidErr
		}
		if currentPID != pid || runningApplicationStart(pid) != started {
			return ErrTargetChanged
		}
		currentWindow, currentWindowErr := api.optionalAttribute(root, "AXFocusedWindow")
		if currentWindowErr != nil || currentWindow == 0 {
			if currentWindow != 0 {
				api.cfRelease(currentWindow)
			}
			return ErrTargetChanged
		}
		matches := manualAccessibilityWindowMatches(window, currentWindow, api.cfEqual)
		api.cfRelease(currentWindow)
		if !matches {
			return ErrTargetChanged
		}
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	if err := validateOriginalWindow(); err != nil {
		return 0, 0, err
	}
	rendererSwitch := rendererSwitchForProcess(pid)
	if wait && rendererSwitch != "" {
		// A root role read can start building the renderer tree before
		// enhanced accessibility finishes activating. Do it once on the
		// key-down worker. Only a fresh focus at final can authorize a write.
		role, _ := api.optionalAttribute(root, "AXRole")
		releaseCFReferences(api, role)
	}
	requestErr := enableRendererAX(api, root, rendererSwitch, validateOriginalWindow)
	if requestErr != nil && !rendererRequestMayHaveApplied(rendererSwitch, requestErr) {
		return 0, 0, requestErr
	}

	if !wait {
		if err := validateOriginalWindow(); err != nil {
			return 0, 0, err
		}
		element, owner, readErr := focusedElementWithTimeout(api, pid, relayAXTimeout)
		if readErr != nil {
			return 0, 0, errors.Join(requestErr, readErr)
		}
		return element, owner, nil
	}
	// The renderer may publish its tree asynchronously. Retry reads only
	// for this PID and original AXFocusedWindow; audio stays on its own worker.
	// Chromium-based renderers can finish activating after two seconds,
	// including when their public setter returns before the tree is ready.
	element, owner, readErr := waitForRendererAccessibilityElement(
		ctx, manualAccessibilityFocusWaitLimit,
		validateOriginalWindow,
		func() (uintptr, int32, error) {
			element, owner, err := focusedElementWithTimeout(api, pid, relayAXTimeout)
			if err == nil && (owner != pid || focusIsContainer(api, element)) {
				api.cfRelease(element)
				return 0, 0, ErrNoFocusedElement
			}
			return element, owner, err
		},
	)
	if readErr != nil {
		return 0, 0, errors.Join(requestErr, readErr)
	}
	return element, owner, nil
}

func waitForRendererAccessibilityElement(
	ctx context.Context, waitLimit time.Duration,
	validate func() error,
	focused func() (uintptr, int32, error),
) (uintptr, int32, error) {
	deadline := time.Now().Add(waitLimit)
	timer := time.NewTimer(waitLimit)
	defer timer.Stop()
	ticker := time.NewTicker(manualAccessibilityRetryInterval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		if !time.Now().Before(deadline) {
			return 0, 0, ErrNoFocusedElement
		}
		if err := validate(); err != nil {
			return 0, 0, err
		}
		element, pid, err := focused()
		if err == nil {
			return element, pid, nil
		}
		if !errors.Is(err, ErrNoFocusedElement) {
			return 0, 0, err
		}
		select {
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		case <-timer.C:
			return 0, 0, ErrNoFocusedElement
		case <-ticker.C:
		}
	}
}

func manualAccessibilityWindowMatches(before, after uintptr, equal func(uintptr, uintptr) uint8) bool {
	return before != 0 && after != 0 && equal != nil && equal(before, after) != 0
}

func (systemNative) checkFocus(state snapshot) error {
	api, err := loadNativeAPI()
	if err != nil {
		return err
	}
	return confirmSnapshot(api, state)
}

func (systemNative) sameField(a, b snapshot) bool {
	api, err := loadNativeAPI()
	return err == nil && a.processID == b.processID && api.cfEqual(a.element, b.element) != 0
}

func (systemNative) sameSelection(a, b snapshot) bool {
	api, err := loadNativeAPI()
	if err != nil || a.processID != b.processID || a.selection == 0 || b.selection == 0 ||
		api.cfEqual(a.element, b.element) == 0 || api.cfEqual(a.selection, b.selection) == 0 {
		return false
	}
	if a.marker == 0 || b.marker == 0 {
		return a.marker == 0 && b.marker == 0
	}
	return api.cfEqual(a.marker, b.marker) != 0
}

// verifiedStillEmpty checks the retained origin element directly without
// requiring it to remain focused. It reads only AXNumberOfCharacters and fails
// closed if the original process or editable element is no longer verifiable.
func (systemNative) verifiedStillEmpty(expected snapshot) bool {
	if expected.processID <= 0 || expected.element == 0 || !expected.requireEmptyField ||
		!expected.fieldEmptyKnown || !expected.fieldEmpty {
		return false
	}
	api, err := loadNativeAPI()
	if err != nil || api.isProcessTrusted() == 0 || secureEventInputEnabled(api) {
		return false
	}
	var pid int32
	if code := api.getPID(expected.element, &pid); code != axErrorSuccess || pid != expected.processID {
		return false
	}
	if err := setElementAXTimeout(api, expected.element, 250*time.Millisecond); err != nil {
		return false
	}
	if err := validateEditableElement(api, expected.element); err != nil {
		return false
	}
	empty, known := api.fieldIsEmpty(expected.element)
	return known && empty
}

// classifyField compares the captured AX application and element with the
// current focus. It never reads selected text, field contents, or history.
func (systemNative) classifyField(expected snapshot) DictationFieldIdentity {
	if expected.processID <= 0 || expected.element == 0 {
		return DictationFieldUnknown
	}
	api, err := loadNativeAPI()
	if err != nil || api.isProcessTrusted() == 0 || secureEventInputEnabled(api) {
		return DictationFieldUnknown
	}
	frontPID, err := frontmostProcessID()
	if err != nil {
		return DictationFieldUnknown
	}
	if frontPID != expected.processID {
		return DictationFieldSwitched
	}
	current, pid, err := focusedElement(api, frontPID)
	if err != nil {
		return DictationFieldUnknown
	}
	defer api.cfRelease(current)
	if pid != expected.processID || api.secureState(current) != nil {
		return DictationFieldUnknown
	}
	if api.cfEqual(current, expected.element) != 0 {
		return DictationFieldSame
	}
	if validateEditableElement(api, current) == nil {
		return DictationFieldSwitched
	}
	return DictationFieldUnknown
}

func (systemNative) insert(state snapshot, text string) (err error) {
	transport := directFinalTransport(state)
	state.directFinalStep = "write"
	var api *nativeAPI
	defer func() {
		if state.directFinal {
			state.recordDirectWrite(api, transport)
		}
		err = annotateDirectFinalError(err, state, "post", directFinalOperation(transport), transport)
	}()
	api, err = loadNativeAPI()
	if err != nil {
		return err
	}
	if state.directFinal {
		api = resumeDirectFinalAX(api, state)
		if err := beginDirectWriteProof(api, &state); err != nil {
			return err
		}
	}
	if err := directFinalRecoverBeforeSend(api, &state, text, validateDirectFinalText(api, state, text, "revalidate")); err != nil {
		return err
	}
	if api.isProcessTrusted() == 0 {
		return ErrPermissionDenied
	}
	confirmWrite := func() error {
		if state.directFinal && state.marker != 0 && state.directFinalRoute == "ax_text_operation" {
			matrixMarkerFault(api)
		}
		var err error
		if state.directFinal {
			err = directFinalConfirmOrRefetch(api, &state, text)
		} else {
			err = confirmSnapshot(api, state)
		}
		if err != nil {
			return err
		}
		return state.directGuard.checkRecovery()
	}
	if state.unicodeText {
		return insertUnicodeText(api, &state, text, confirmWrite)
	}
	if state.marker != 0 {
		if !state.verifyAX {
			return insertTextOperation(api, &state, text, confirmWrite)
		}
		before, readable := pasteReadback(api, state)
		err := insertTextOperation(api, &state, text, confirmWrite)
		if err != nil && !errors.Is(err, ErrInsertionUnconfirmed) && !errors.Is(err, errReplacementAccepted) {
			return err
		}
		if readable && awaitTextReadback(api, state, before, text) {
			return nil
		}
		return errors.Join(ErrSentUnverified, ErrInsertionUnconfirmed, err)
	}
	// Standard AppKit controls accept AXSelectedText on the captured element.
	// Transport is chosen at capture, never retried after a possible write.
	attribute, err := api.makeString("AXSelectedText")
	if err != nil {
		return err
	}
	defer api.cfRelease(attribute)
	value, err := api.makeUTF8String(text)
	if err != nil {
		return err
	}
	defer api.cfRelease(value)
	var verify func() error
	// The verification closure retains the selected range and element. Build
	// a new closure after a rebind, before making the sole setter request.
	for {
		if state.verifyAX {
			verify, err = prepareSelectedTextVerification(api, state, text, value)
		}
		if err == nil {
			err = confirmSnapshot(api, state)
		}
		if err == nil {
			break
		}
		if err = directFinalRecoverBeforeSend(api, &state, text, err); err != nil {
			return err
		}
	}
	// Do all allocation before the final foreground/focus/selection check. Once
	// it passes, the next native operation is the single set request.
	if state.directFinal {
		if err := checkDirectFinalBudget(api); err != nil {
			return err
		}
	}
	if err := state.directGuard.checkRecovery(); err != nil {
		return err
	}
	return completeSelectedTextWrite(api, state.element, attribute, value, verify)
}

func directFinalOperation(transport string) string {
	switch transport {
	case "ax_selected_text", "ax_text_operation", "unicode_event", "pid_paste":
		return transport
	default:
		return "capture_focus"
	}
}

func annotateDirectFinalError(err error, state snapshot, stage, operation, transport string) error {
	if err == nil || !state.directFinal {
		return err
	}
	// Losing focus after a constrained capture must not turn an unknown
	// protection bit into permission for an automatic recovery copy.
	if state.directRequiresRoot && !state.directFinalSent && !errors.Is(err, ErrSecureInput) && !errors.Is(err, ErrProtectionUnknown) {
		err = errors.Join(err, ErrProtectionUnknown)
	}
	inner := DeliveryDiagnostics(err)
	if inner.HasRejection {
		if inner.Stage != "" {
			stage = inner.Stage
		}
		if inner.Operation != "" {
			operation = inner.Operation
		}
	}
	role := inner.Role
	if role == "" {
		role = state.directFinalRole
	}
	if role == "" {
		role = "unknown"
	}
	reason := inner.Reason
	if reason == "" {
		switch {
		case errors.Is(err, ErrSecureInput):
			reason = "secure_input"
		case errors.Is(err, context.DeadlineExceeded):
			reason = "expired"
		case errors.Is(err, ErrUnsupportedText):
			reason = "unsupported_text"
		case errors.Is(err, ErrClipboardChanged):
			reason = "clipboard_changed"
		case errors.Is(err, ErrPermissionDenied), errors.Is(err, ErrPostEventPermissionDenied):
			reason = "permission"
		case errors.Is(err, ErrTargetChanged), errors.Is(err, ErrFocusedElementChanged), errors.Is(err, ErrFocusedWindowChanged):
			reason = "target_changed"
		case errors.Is(err, ErrNoFocusedElement), errors.Is(err, ErrNoFrontmostApp):
			reason = "no_focus"
		case errors.Is(err, ErrNotEditable):
			reason = "not_editable"
		default:
			reason = "lookup_failed"
		}
	}
	if operation == "" {
		operation = directFinalOperation(transport)
	}
	if transport == "" {
		transport = "unknown"
	}
	d := DeliveryDiagnostic{Stage: stage, Operation: operation, Role: role, FinalTransport: transport, Step: state.directFinalStep,
		HasRejection: DictationDeliveryStatus(err) == DeliveryBlockedBeforeSend, Sent: state.directFinalSent, Readback: "none",
		FocusRefetches: max(inner.FocusRefetches, state.directFinalReads), AXDepth: state.directFinalAXDepth, RefetchAdopted: state.directFinalReads > 0,
		FirstAXCode: state.directFinalAXCode, LastAXCode: inner.AXCode, RefetchSkip: "none", FirstAXStep: state.directFinalFirstAXStep}
	d.ClipboardSnapshotMS = state.clipboardSnapshotMS
	d.Timing = state.directTiming
	d.recordPasteDiagnostics(state)
	// Scroll counters only annotate the failure. They cannot block a write.
	if d.HasRejection && !d.Sent && state.directFinalLive != nil {
		if api, e := loadNativeAPI(); e == nil && api.eventCounter != nil {
			d.ObservedScroll = api.eventCounter(1, 22) != state.directWheel
			d.ObservedClick = api.eventCounter(1, 1) != state.directPointer.down
		}
	}
	d.CaptureCheckStep = state.captureCheck.CaptureCheckStep
	d.CaptureCheckReject = state.captureCheck.CaptureCheckReject
	d.CaptureCheckAXCalls = state.captureCheck.CaptureCheckAXCalls
	d.CaptureCheckSlowestMS = state.captureCheck.CaptureCheckSlowestMS
	d.CaptureCheckStartRemainingMS = state.captureCheck.CaptureCheckStartRemainingMS
	var retry *directFinalFocusReadError
	if d.FirstAXCode == 0 && errors.As(err, &retry) {
		d.FirstAXCode = retry.axCode
	}
	if d.FirstAXCode == 0 {
		d.FirstAXCode = inner.AXCode
	}
	if d.LastAXCode == 0 {
		d.LastAXCode = d.FirstAXCode
	}
	d.AXCode = d.LastAXCode
	d.RemainingMS = time.Until(state.directFinalDeadline).Milliseconds()
	if d.HasRejection {
		d.Reason = reason
		switch {
		case errors.Is(err, context.DeadlineExceeded) || !state.directFinalDeadline.IsZero() && !time.Now().Before(state.directFinalDeadline):
			d.RefetchSkip = "expired"
		case d.Step == "anchor":
			d.RefetchSkip = "no_anchor"
		case d.FocusRefetches > 0:
			d.RefetchSkip = "already_retried"
		case errors.Is(err, errDirectInputChanged):
			d.RefetchSkip = "input_changed"
		default:
			d.RefetchSkip = "not_transient"
		}
	} else if errors.Is(err, ErrSentUnverified) || errors.Is(err, ErrInsertionUnconfirmed) {
		d.Sent = true
		d.Readback = "unverified"
	}
	if d.Sent {
		d.RemainingMS = state.directFinalRemaining
		d.Step = "readback"
		d.RefetchSkip = "sent"
	}
	return &directFinalReceipt{cause: err, detail: d.Sanitized()}
}

func completeSelectedTextWrite(api *nativeAPI, element, attribute, value uintptr, verify func() error) error {
	var setErr error
	if code := api.setAttributeValue(element, attribute, value); code != axErrorSuccess {
		setErr = nativeAXError("set AXSelectedText", code)
	}
	// A live deadline means the direct wrapper rejected the request before
	// dispatch. A matching value can only confirm a setter we actually called.
	if verify == nil || !api.directDeadline.IsZero() {
		return setErr
	}
	if readErr := verify(); readErr != nil {
		return errors.Join(ErrSentUnverified, ErrInsertionUnconfirmed, setErr, readErr)
	}
	return nil
}

func (systemNative) close(state snapshot) error {
	if api, err := loadNativeAPI(); err == nil {
		releaseCFReferences(api, state.window, state.marker, state.editableRoot, state.directFinalRoot, state.directParentHint, state.selection, state.element)
		return nil
	} else {
		// A snapshot cannot exist until the native API was loaded. Keep an
		// explicit error if a future implementation changes that invariant.
		return err
	}
}

func releaseCFReferences(api *nativeAPI, refs ...uintptr) {
	for _, ref := range refs {
		if ref != 0 {
			api.cfRelease(ref)
		}
	}
}

func loadNativeAPI() (*nativeAPI, error) {
	nativeRuntime.once.Do(func() {
		frameworkPaths := []string{
			"/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation",
			"/System/Library/Frameworks/ApplicationServices.framework/Frameworks/HIServices.framework/HIServices",
			"/System/Library/Frameworks/AppKit.framework/AppKit",
			"/System/Library/Frameworks/Carbon.framework/Frameworks/HIToolbox.framework/HIToolbox",
			"/usr/lib/libSystem.B.dylib",
			"/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics",
		}
		handles := make([]uintptr, 0, len(frameworkPaths))
		for _, path := range frameworkPaths {
			handle, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
			if err != nil {
				for _, loaded := range handles {
					_ = purego.Dlclose(loaded)
				}
				nativeRuntime.err = fmt.Errorf("%w: load framework %s: %w", ErrNativeUnavailable, path, err)
				return
			}
			handles = append(handles, handle)
		}

		api := &nativeAPI{frameworks: handles, bundleID: bundleIdentifierForProcess}
		bindings := []struct {
			library int
			dst     any
			symbol  string
		}{
			{1, &api.createApplication, "AXUIElementCreateApplication"},
			{1, &api.axElementGetTypeID, "AXUIElementGetTypeID"},
			{1, &api.copyAttributeValue, "AXUIElementCopyAttributeValue"},
			{1, &api.copyMultiple, "AXUIElementCopyMultipleAttributeValues"},
			{0, &api.cfRetain, "CFRetain"},
			{0, &api.cfNullGetTypeID, "CFNullGetTypeID"},
			{1, &api.setMessagingTimeout, "AXUIElementSetMessagingTimeout"},
			{0, &api.cfStringGetTypeID, "CFStringGetTypeID"},
			{0, &api.cfStringGetLength, "CFStringGetLength"},
			{0, &api.cfStringGetCharacters, "CFStringGetCharacters"},
			{0, &api.cfNumberGetTypeID, "CFNumberGetTypeID"},
			{0, &api.cfNumberGetValue, "CFNumberGetValue"},
			{1, &api.copyParameterizedNames, "AXUIElementCopyParameterizedAttributeNames"},
			{1, &api.copyParameterizedValue, "AXUIElementCopyParameterizedAttributeValue"},
			{1, &api.getPID, "AXUIElementGetPid"},
			{1, &api.isAttributeSettable, "AXUIElementIsAttributeSettable"},
			{1, &api.setAttributeValue, "AXUIElementSetAttributeValue"},
			{1, &api.isProcessTrusted, "AXIsProcessTrusted"},
			{1, &api.isProcessTrustedWithOptions, "AXIsProcessTrustedWithOptions"},
			{0, &api.cfDictionaryCreateMutable, "CFDictionaryCreateMutable"},
			{0, &api.cfDictionarySetValue, "CFDictionarySetValue"},
			{0, &api.cfStringCreateCString, "CFStringCreateWithCString"},
			{0, &api.cfStringCreateBytes, "CFStringCreateWithBytes"},
			{0, &api.cfEqual, "CFEqual"},
			{0, &api.cfRelease, "CFRelease"},
			{0, &api.cfGetTypeID, "CFGetTypeID"},
			{0, &api.cfBooleanGetTypeID, "CFBooleanGetTypeID"},
			{0, &api.cfBooleanGetValue, "CFBooleanGetValue"},
			{0, &api.cfArrayCreateMutable, "CFArrayCreateMutable"},
			{0, &api.cfArrayAppendValue, "CFArrayAppendValue"},
			{0, &api.cfArrayGetCount, "CFArrayGetCount"},
			{0, &api.cfArrayGetValueAtIndex, "CFArrayGetValueAtIndex"},
			{0, &api.cfArrayGetTypeID, "CFArrayGetTypeID"},
			{1, &api.axValueGetTypeID, "AXValueGetTypeID"},
			{1, &api.axValueGetType, "AXValueGetType"},
			{1, &api.axValueGetValue, "AXValueGetValue"},
			{1, &api.axValueCreate, "AXValueCreate"},
			{3, &api.isSecureEventInputOn, "IsSecureEventInputEnabled"},
			{4, &api.copyNativePointer, "memcpy"},
			{5, &api.preflightPostEvent, "CGPreflightPostEventAccess"},
			{5, &api.requestPostEvent, "CGRequestPostEventAccess"},
			{5, &api.eventSourceCreate, "CGEventSourceCreate"},
			{5, &api.eventCreate, "CGEventCreateKeyboardEvent"},
			{5, &api.eventSetUnicode, "CGEventKeyboardSetUnicodeString"},
			{5, &api.eventGetUnicode, "CGEventKeyboardGetUnicodeString"},
			{5, &api.eventSetFlags, "CGEventSetFlags"},
			{5, &api.eventPostToPID, "CGEventPostToPid"},
			{5, &api.eventCounter, "CGEventSourceCounterForEventType"},
			{5, &api.eventKeyState, "CGEventSourceKeyState"},
		}
		for _, binding := range bindings {
			address, err := purego.Dlsym(handles[binding.library], binding.symbol)
			if err != nil {
				for _, loaded := range handles {
					_ = purego.Dlclose(loaded)
				}
				nativeRuntime.err = fmt.Errorf("%w: resolve %s: %w", ErrNativeUnavailable, binding.symbol, err)
				return
			}
			purego.RegisterFunc(binding.dst, address)
		}
		for _, binding := range []struct {
			library     int
			symbol      string
			destination *uintptr
			dereference bool
		}{
			{1, "kAXTrustedCheckOptionPrompt", &api.trustedCheckPromptKey, true},
			{0, "kCFBooleanTrue", &api.cfBooleanTrue, true},
			{0, "kCFBooleanFalse", &api.cfBooleanFalse, true},
			{0, "kCFTypeArrayCallBacks", &api.arrayCallbacks, false},
			{0, "kCFTypeDictionaryKeyCallBacks", &api.dictionaryKeyCallbacks, false},
			{0, "kCFTypeDictionaryValueCallBacks", &api.dictionaryValueCallbacks, false},
		} {
			address, err := purego.Dlsym(handles[binding.library], binding.symbol)
			if err != nil {
				for _, loaded := range handles {
					_ = purego.Dlclose(loaded)
				}
				nativeRuntime.err = fmt.Errorf("%w: resolve %s: %w", ErrNativeUnavailable, binding.symbol, err)
				return
			}
			if address == 0 {
				for _, loaded := range handles {
					_ = purego.Dlclose(loaded)
				}
				nativeRuntime.err = fmt.Errorf("%w: resolve %s: null symbol address", ErrNativeUnavailable, binding.symbol)
				return
			}
			if binding.dereference {
				api.copyNativePointer(binding.destination, address, unsafe.Sizeof(*binding.destination))
			} else {
				*binding.destination = address
			}
		}
		if api.trustedCheckPromptKey == 0 || api.cfBooleanTrue == 0 || api.cfBooleanFalse == 0 || api.arrayCallbacks == 0 ||
			api.dictionaryKeyCallbacks == 0 || api.dictionaryValueCallbacks == 0 {
			for _, loaded := range handles {
				_ = purego.Dlclose(loaded)
			}
			nativeRuntime.err = fmt.Errorf("%w: missing accessibility prompt constants", ErrNativeUnavailable)
			return
		}
		nativeRuntime.api = api
	})
	if nativeRuntime.err != nil {
		return nil, nativeRuntime.err
	}
	return matrixClickAPI(nativeRuntime.api), nil
}

func (api *nativeAPI) makeString(value string) (uintptr, error) {
	if value == "" || strings.IndexByte(value, 0) >= 0 {
		return 0, fmt.Errorf("%w: invalid native attribute name", ErrInvalidTarget)
	}
	bytes := append([]byte(value), 0)
	result := api.cfStringCreateCString(0, &bytes[0], cfStringEncodingUTF8)
	runtime.KeepAlive(bytes)
	if result == 0 {
		return 0, fmt.Errorf("%w: create native attribute name", ErrNativeUnavailable)
	}
	return result, nil
}

func (api *nativeAPI) makeUTF8String(value string) (uintptr, error) {
	if err := validateText(value); err != nil {
		return 0, err
	}
	if value == "" {
		return 0, ErrInvalidTarget
	}
	bytes := []byte(value)
	result := api.cfStringCreateBytes(0, &bytes[0], int64(len(bytes)), cfStringEncodingUTF8, 0)
	runtime.KeepAlive(bytes)
	if result == 0 {
		return 0, fmt.Errorf("%w: create native text", ErrNativeUnavailable)
	}
	return result, nil
}

func (api *nativeAPI) singleAttribute(element uintptr, name string) (uintptr, int32, error) {
	attribute, err := api.makeString(name)
	if err != nil {
		return 0, 0, err
	}
	defer api.cfRelease(attribute)
	var value uintptr
	code := api.copyAttributeValue(element, attribute, &value)
	if code == axErrorAttrUnsupported || code == axErrorNoValue {
		return 0, code, nil
	}
	if code != axErrorSuccess {
		return 0, code, nativeAXError("copy "+name, code)
	}
	if value == 0 {
		return 0, code, nil
	}
	return value, code, nil
}

// fieldIsEmpty reads only the numeric AXNumberOfCharacters attribute. It
// deliberately does not fetch AXValue, which could contain user-entered text.
func (api *nativeAPI) fieldIsEmpty(element uintptr) (bool, bool) {
	count, known := api.fieldCharacterCount(element)
	return known && count == 0, known
}

func (api *nativeAPI) fieldCharacterCount(element uintptr) (int64, bool) {
	value, err := api.optionalAttribute(element, "AXNumberOfCharacters")
	if err != nil || value == 0 {
		return 0, false
	}
	defer api.cfRelease(value)
	if api.cfGetTypeID(value) != api.cfNumberGetTypeID() {
		return 0, false
	}
	var count int64
	if api.cfNumberGetValue(value, cfNumberSInt64Type, unsafe.Pointer(&count)) == 0 || count < 0 {
		return 0, false
	}
	return count, true
}

func (api *nativeAPI) requiredAttribute(element uintptr, name string) (uintptr, error) {
	value, err := api.optionalAttribute(element, name)
	if err != nil {
		return 0, err
	}
	if value == 0 {
		return 0, ErrNoFocusedElement
	}
	return value, nil
}

func (api *nativeAPI) secureState(element uintptr) error {
	return api.checkProtectedPath(element, false)
}

func (api *nativeAPI) checkProtectedPath(element uintptr, paste bool) error {
	return api.validateProtectionPath(element, paste, nil)
}

func (api *nativeAPI) nodeProtection(element uintptr) (bool, error) {
	return api.readNodeProtection(element, nil)
}

// Optional additional evidence for retaining a transcript. A protected
// node or a read failure always vetoes retention before this check.
type protectionEvidence func(api *nativeAPI, node, role uintptr, known bool) bool

func (api *nativeAPI) readNodeProtection(element uintptr, evidence protectionEvidence) (bool, error) {
	subrole, err := api.optionalAttribute(element, "AXSubrole")
	if err != nil {
		return false, err
	}
	if subrole != 0 {
		defer api.cfRelease(subrole)
		if api.cfGetTypeID(subrole) != api.cfStringGetTypeID() {
			return false, rejectDelivery(ErrProtectionUnknown, "", "", "protection_invalid")
		}
		if api.stringEquals(subrole, "AXSecureTextField") {
			return true, rejectDelivery(ErrSecureInput, "", "", "secure_field")
		}
	}
	role, err := api.optionalAttribute(element, "AXRole")
	if err != nil {
		return false, err
	}
	if role != 0 {
		defer api.cfRelease(role)
		if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
			return false, rejectDelivery(ErrProtectionUnknown, "", "", "protection_invalid")
		}
		if api.stringEquals(role, "AXSecureTextField") {
			return true, rejectDelivery(ErrSecureInput, "", "", "secure_field")
		}
	}
	protected, known, err := api.boolAttribute(element, "AXContainsProtectedContent")
	if err != nil && !errors.Is(err, ErrProtectionUnknown) {
		return false, errors.Join(ErrProtectionUnknown, err)
	}
	if protected && err == nil {
		return true, rejectDelivery(ErrSecureInput, "", "", "protected_content")
	}
	if err != nil || evidence == nil {
		return protected, err
	}
	return !evidence(api, element, role, known), nil
}

func (api *nativeAPI) boolAttribute(element uintptr, name string) (bool, bool, error) {
	return api.deliveryBooleanAttribute(element, name)
}

// A missing setter and its fallback are one capability decision on the same
// focus. Release the metadata before any refetch, selection or focus recheck.
func captureDirectCapability(api *nativeAPI, state *snapshot) (probeMarker bool, err error) {
	defer api.observeDirectMetadata()()
	element := state.element
	err = validateEditableElement(api, element)
	if state.directFinal && state.verifyAX && errors.Is(err, ErrProtectionUnknown) && DeliveryDiagnostics(err).Reason == "protection_missing" {
		return false, constrainContainerPaste(api, state, 0, "capture")
	}
	if !errors.Is(err, ErrNotEditable) || DeliveryDiagnostics(err).Reason == "invalid_attribute" || !state.verifyAX {
		return false, err
	}
	if axRoleIs(api, element, "AXStaticText") {
		// The caller must still prove an active editable root.
		state.pasteText = true
		return false, nil
	}
	reason, role, err := validateDirectFinalPasteElementWithReason(api, element, "capture")
	if err != nil {
		return false, err
	}
	state.directFinalReason, state.directFinalRole = reason, role
	// Only an explicitly editable control can still have a marker operation.
	probeMarker = role == "editor" && reason == ""
	state.pasteText = !probeMarker
	return probeMarker, nil
}

func validateEditableElement(api *nativeAPI, element uintptr) error {
	defer api.observeDirectMetadata()()
	if element == 0 {
		return ErrInvalidTarget
	}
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
	if !textRole && !editable {
		return errContainerOnly
	}
	enabled, known, err := api.boolAttribute(element, "AXEnabled")
	if err != nil {
		return err
	}
	if known && !enabled {
		return ErrNotEditable
	}
	if !textRole {
		protected, known, err := api.boolAttribute(element, "AXContainsProtectedContent")
		if err != nil {
			return err
		}
		if !known {
			return rejectDelivery(ErrProtectionUnknown, "", "", "protection_missing")
		}
		if protected {
			return rejectDelivery(ErrSecureInput, "", "", "protected_content")
		}
	}
	settable, _, err := api.attributeWritability(element, "AXSelectedText")
	if err != nil {
		return err
	}
	if !settable {
		return ErrNotEditable
	}
	return nil
}

func (api *nativeAPI) editableAttribute(element uintptr) (bool, error) {
	v, known, err := api.deliveryBooleanAttribute(element, "AXIsEditable")
	if err == nil && known && !v {
		return false, ErrNotEditable
	}
	return v, err
}

func (api *nativeAPI) attributeWritability(element uintptr, name string) (settable, known bool, err error) {
	attribute, err := api.makeString(name)
	if err != nil {
		return false, false, err
	}
	defer api.cfRelease(attribute)
	var writable uint8
	switch code := api.isAttributeSettable(element, attribute, &writable); code {
	case axErrorSuccess:
		return writable != 0, true, nil
	case axErrorAttrUnsupported, axErrorNoValue:
		return false, false, nil
	default:
		return false, false, nativeAXError("check "+name+" writability", code)
	}
}

func selectedRange(api *nativeAPI, element uintptr) (uintptr, error) {
	return selectedRangeIfAvailable(api, element, false)
}

func selectedRangeIfAvailable(api *nativeAPI, element uintptr, allowMissing bool) (uintptr, error) {
	value, err := api.optionalAttribute(element, "AXSelectedTextRange")
	if err != nil {
		return 0, err
	}
	if value == 0 {
		if allowMissing {
			return 0, nil
		}
		return 0, ErrNotEditable
	}
	if api.cfGetTypeID(value) != api.axValueGetTypeID() || api.axValueGetType(value) != axValueCFRange {
		api.cfRelease(value)
		return 0, ErrNotEditable
	}
	return value, nil
}

func focusedElement(api *nativeAPI, pid int32) (uintptr, int32, error) {
	return focusedElementWithTimeout(api, pid, 0)
}

func focusedElementWithTimeout(api *nativeAPI, pid int32, timeout time.Duration) (uintptr, int32, error) {
	root := api.createApplication(pid)
	if root == 0 {
		return 0, 0, ErrPermissionDenied
	}
	defer api.cfRelease(root)
	if err := setElementAXTimeout(api, root, timeout); err != nil {
		return 0, 0, err
	}
	element, err := api.focusedAttribute(root)
	if err != nil {
		return 0, 0, err
	}
	var elementPID int32
	if code := api.getPID(element, &elementPID); code != axErrorSuccess || elementPID <= 0 {
		api.cfRelease(element)
		if code != axErrorSuccess {
			return 0, 0, nativeAXError("get focused element PID", code)
		}
		return 0, 0, ErrNoFocusedElement
	}
	return element, elementPID, nil
}

func (api *nativeAPI) focusedAttribute(root uintptr) (uintptr, error) {
	attribute, err := api.makeString("AXFocusedUIElement")
	if err != nil {
		return 0, err
	}
	defer api.cfRelease(attribute)
	var value uintptr
	code := api.copyAttributeValue(root, attribute, &value)
	switch {
	case code == axErrorAttrUnsupported || code == axErrorNoValue || (code == axErrorSuccess && value == 0):
		return 0, &axCallError{code: code, cause: ErrNoFocusedElement}
	case code != axErrorSuccess:
		return 0, nativeAXError("copy AXFocusedUIElement", code)
	default:
		return value, nil
	}
}

func setElementAXTimeout(api *nativeAPI, element uintptr, timeout time.Duration) error {
	if api == nil || element == 0 || timeout <= 0 {
		return nil
	}
	if code := api.setMessagingTimeout(element, float32(timeout.Seconds())); code != axErrorSuccess {
		return nativeAXError("set AX messaging timeout", code)
	}
	return nil
}

func confirmSnapshot(api *nativeAPI, expected snapshot) error {
	return confirmSnapshotWithTimeout(api, expected, expected.axTimeout)
}

func confirmSnapshotWithTimeout(api *nativeAPI, expected snapshot, timeout time.Duration) error {
	directCaptureCheckStep(api, "identity")
	if expected.processStart != 0 && runningApplicationStart(expected.processID) != expected.processStart {
		return ErrTargetChanged
	}
	if expected.verifyAX && time.Since(expected.capturedAt) > finalTargetLifetime {
		return ErrTargetChanged
	}
	// Lightweight prepare fast path for direct-final unicode_event: capture_check
	// already walked the full ancestor chain milliseconds earlier. Confirm app
	// frontmost/window/protection, exact focused leaf equality, leaf safety,
	// selection/marker and hardware input budget in 2 IPCs instead of re-walking
	// 30+ intermediate DOM ancestors before sending.
	if expected.directFinal && !expected.directInputRecheck && expected.unicodeText && expected.directFinalStep == "prepare" &&
		expected.window != 0 && expected.element != 0 && expected.editableRoot == 0 &&
		api.directMetadataEnabled && api.copyMultiple != nil {
		directCaptureCheckStep(api, "permission")
		if api.isProcessTrusted() == 0 {
			return ErrPermissionDenied
		}
		directCaptureCheckStep(api, "secure_input")
		if secureEventInputEnabled(api) {
			return rejectDelivery(ErrSecureInput, "", "", "secure_event")
		}
		directCaptureCheckStep(api, "foreground")
		frontPID, err := frontmostProcessID()
		if err != nil {
			return err
		}
		if frontPID != expected.processID {
			return ErrTargetChanged
		}
		directCaptureCheckStep(api, "focus")
		defer api.observeDirectMetadata()()
		appRoot := api.createApplication(expected.processID)
		if appRoot == 0 {
			return ErrPermissionDenied
		}
		if err = setElementAXTimeout(api, appRoot, timeout); err != nil {
			api.cfRelease(appRoot)
			return err
		}
		winVal, frontmost, frontKnown, focVal, usedBatch, batchErr := api.readDirectAppBatch(appRoot, true)
		var appSecErr error
		if usedBatch && batchErr == nil {
			appSecErr = api.secureState(appRoot)
		}
		api.cfRelease(appRoot)
		if usedBatch {
			if batchErr != nil {
				releaseCFReferences(api, winVal, focVal)
				return batchErr
			}
			if appSecErr != nil {
				releaseCFReferences(api, winVal, focVal)
				return appSecErr
			}
			sameWin := api.cfEqual(winVal, expected.window) != 0
			api.cfRelease(winVal)
			if !frontKnown || !frontmost {
				api.cfRelease(focVal)
				return ErrTargetChanged
			}
			if !sameWin {
				api.cfRelease(focVal)
				return ErrFocusedWindowChanged
			}
			defer api.cfRelease(focVal)
			var elementPID int32
			if code := api.getPID(focVal, &elementPID); code != axErrorSuccess || elementPID != expected.processID {
				if code != axErrorSuccess {
					return nativeAXError("get focused element PID", code)
				}
				return ErrTargetChanged
			}
			if api.cfEqual(focVal, expected.element) == 0 {
				if directFinalSameEditorRoot(api, expected, focVal) {
					return errDirectFinalRebindRequired
				}
				return ErrFocusedElementChanged
			}
			directCaptureCheckStep(api, "window")
			if err = api.prefetchDirectLeaf(focVal, expected.marker != 0); err != nil {
				return err
			}
			// Focus can move between the application and leaf batches while
			// the old editor still exposes the same range and marker. Use
			// the leaf evidence we already fetched. Opaque containers may
			// legitimately report false even when the window owns focus.
			if expected.directFinalRole == "editor" {
				if focused, known, readErr := api.deliveryBooleanAttribute(focVal, "AXFocused"); readErr != nil {
					return readErr
				} else if known && !focused {
					return ErrFocusedElementChanged
				}
			}
			if err = checkResponderWindow(api, focVal, expected.window); err != nil {
				return err
			}
			directCaptureCheckStep(api, "protection")
			if _, err = api.nodeProtection(focVal); err != nil {
				return err
			}
			if err = checkPasteAncestor(api, focVal); err != nil {
				return err
			}
			allowMissingSelection := expected.pasteText || expected.focusOnly ||
				expected.directFinal && expected.marker != 0 && !expected.unicodeText
			directCaptureCheckStep(api, "selection")
			selection, err := selectedRangeIfAvailable(api, focVal, allowMissingSelection)
			if err != nil {
				return err
			}
			sameSelection := expected.selection == selection
			if selection != 0 {
				sameSelection = expected.selection != 0 && api.cfEqual(selection, expected.selection) != 0
				api.cfRelease(selection)
			}
			if !sameSelection {
				return ErrSelectionChanged
			}
			if expected.marker != 0 {
				directCaptureCheckStep(api, "marker")
				marker, err := api.requiredAttribute(focVal, "AXSelectedTextMarkerRange")
				if err != nil {
					return err
				}
				sameMarker := api.cfEqual(marker, expected.marker) != 0
				api.cfRelease(marker)
				if !sameMarker {
					directCaptureCheckReject(api, "marker_changed")
					return ErrSelectionChanged
				}
			}
			if expected.requireEmptyField {
				directCaptureCheckStep(api, "empty_field")
				empty, known := api.fieldIsEmpty(focVal)
				if !known || !empty {
					return ErrTargetChanged
				}
			}
			return checkDirectFinalBudget(api)
		}
	}
	directCaptureCheckStep(api, "focus")
	element, err := focusedSnapshotElement(api, expected, timeout)
	if err != nil {
		return err
	}
	defer api.cfRelease(element)
	defer api.observeDirectMetadata()()
	if err := api.prefetchDirectLeaf(element, expected.marker != 0); err != nil {
		return err
	}
	directCaptureCheckStep(api, "protection")
	if err := validateDeliveryFocusAtStage(api, element, expected, "revalidate"); err != nil {
		return err
	}
	selectionElement := element
	if expected.editableRoot != 0 {
		selectionElement = expected.editableRoot
	}
	allowMissingSelection := expected.pasteText || expected.focusOnly ||
		expected.directFinal && expected.marker != 0 && !expected.unicodeText
	directCaptureCheckStep(api, "selection")
	selection, err := selectedRangeIfAvailable(api, selectionElement, allowMissingSelection)
	if err != nil {
		return err
	}
	sameSelection := expected.selection == selection
	if selection != 0 {
		sameSelection = expected.selection != 0 && api.cfEqual(selection, expected.selection) != 0
		api.cfRelease(selection)
	}
	// The editor can briefly omit its numeric range even while the
	// original marker remains valid. Check that marker before reporting a gap.
	markerWrite := expected.directFinal && expected.directFinalRoute == "ax_text_operation" && expected.directFinalStep == "write" && expected.marker != 0
	missing := markerWrite && expected.selection != 0 && selection == 0
	if !sameSelection && !missing {
		if markerWrite {
			return rejectDelivery(ErrSelectionChanged, "", expected.directFinalRole, "range_changed")
		}
		return ErrSelectionChanged
	}
	if expected.marker != 0 {
		directCaptureCheckStep(api, "marker")
		marker, err := api.requiredAttribute(element, "AXSelectedTextMarkerRange")
		if err != nil {
			return err
		}
		sameMarker := api.cfEqual(marker, expected.marker) != 0
		api.cfRelease(marker)
		if !sameMarker {
			directCaptureCheckReject(api, "marker_changed")
			if markerWrite {
				return rejectDelivery(ErrSelectionChanged, "", expected.directFinalRole, "marker_changed")
			}
			return ErrSelectionChanged
		}
	}
	if missing {
		return rejectDelivery(ErrSelectionChanged, "", expected.directFinalRole, "missing_selection")
	}
	if expected.requireEmptyField {
		directCaptureCheckStep(api, "empty_field")
		empty, known := api.fieldIsEmpty(element)
		if !known || !empty {
			return ErrTargetChanged
		}
	}
	if expected.window != 0 && !expected.directFinal {
		directCaptureCheckStep(api, "window")
		window, err := pasteFocusedWindow(api, expected.processID, element, timeout)
		if err != nil {
			return err
		}
		sameWindow := api.cfEqual(window, expected.window) != 0
		api.cfRelease(window)
		if !sameWindow {
			return ErrFocusedWindowChanged
		}
		if err := api.secureState(element); err != nil {
			return err
		}
	}
	// Process identity is checked again after the final AX element and selection
	// reads, immediately before the caller asks this same captured element to
	// accept the requested text or selection change.
	if expected.directFinal {
		directCaptureCheckStep(api, "anchor")
		anchor := directFinalAnchor{processID: expected.processID, processStart: expected.processStart, window: expected.window}
		if err := confirmDirectFinalAnchor(api, anchor, timeout); err != nil {
			return err
		}
	} else {
		finalPID, err := frontmostProcessID()
		if err != nil {
			return err
		}
		if finalPID != expected.processID ||
			(expected.processStart != 0 && runningApplicationStart(expected.processID) != expected.processStart) {
			return ErrTargetChanged
		}
	}
	return nil
}

// focusedSnapshotElement returns a retained reference to the same focused field.
func focusedSnapshotElement(api *nativeAPI, expected snapshot, timeout time.Duration) (uintptr, error) {
	directCaptureCheckStep(api, "permission")
	if api.isProcessTrusted() == 0 {
		return 0, ErrPermissionDenied
	}
	directCaptureCheckStep(api, "secure_input")
	if secureEventInputEnabled(api) {
		return 0, rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	directCaptureCheckStep(api, "foreground")
	frontPID, err := frontmostProcessID()
	if err != nil {
		return 0, err
	}
	if frontPID != expected.processID {
		return 0, ErrTargetChanged
	}
	directCaptureCheckStep(api, "focus")
	element, pid, err := focusedElementWithTimeout(api, frontPID, timeout)
	if err != nil {
		return 0, err
	}
	if pid != expected.processID {
		api.cfRelease(element)
		return 0, ErrTargetChanged
	}
	if err := setElementAXTimeout(api, element, timeout); err != nil {
		api.cfRelease(element)
		return 0, err
	}
	if api.cfEqual(element, expected.element) == 0 {
		if !expected.directFinal || !directFinalSameEditorRoot(api, expected, element) {
			api.cfRelease(element)
			return 0, ErrFocusedElementChanged
		}
		api.cfRelease(element)
		return 0, errDirectFinalRebindRequired
	}
	return element, nil
}

func directFinalSameEditorRoot(api *nativeAPI, expected snapshot, current uintptr) bool {
	if expected.directFinalRole != "editor" && expected.directFinalRole != "container" {
		return false
	}
	root := expected.directFinalRoot
	if root == 0 {
		root = expected.editableRoot
	}
	if root == 0 || api.secureState(current) != nil || api.secureState(root) != nil {
		return false
	}
	rootRole := directFinalRoleClass(api, root)
	if rootRole != "editor" && rootRole != "container" {
		return false
	}
	readOnly, err := api.readOnlyAttribute(root)
	if err != nil || readOnly {
		return false
	}
	if _, err, _ := api.deliveryEditableAttribute(root); err != nil {
		return false
	}
	enabled, known, err := api.deliveryBooleanAttribute(root, "AXEnabled")
	if err != nil || (known && !enabled) {
		return false
	}
	var currentRoot uintptr
	if api.cfEqual(current, root) != 0 {
		currentRoot = root
	} else {
		var err error
		currentRoot, err = api.optionalAttribute(current, "AXEditableAncestor")
		if err != nil || currentRoot == 0 {
			if currentRoot != 0 {
				api.cfRelease(currentRoot)
			}
			return false
		}
		defer api.cfRelease(currentRoot)
	}
	if api.cfEqual(currentRoot, root) == 0 {
		return false
	}
	currentRole := directFinalRoleClass(api, current)
	if expected.directFinalRole == "editor" && currentRole != "editor" {
		return false
	}
	// A changed exact field must keep a known selected range or marker. A
	// weak container may have neither; its verified editable root is the only
	// permitted identity bridge within the frozen process/window anchor.
	if expected.directFinalRole == "editor" && expected.selection == 0 && expected.marker == 0 {
		return false
	}
	return true
}

func frontmostProcessID() (int32, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	poolClass := objc.GetClass("NSAutoreleasePool")
	workspaceClass := objc.GetClass("NSWorkspace")
	if poolClass == 0 || workspaceClass == 0 {
		return 0, fmt.Errorf("%w: AppKit frontmost-process API", ErrNativeUnavailable)
	}
	pool := objc.ID(poolClass).Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
	if pool == 0 {
		return 0, fmt.Errorf("%w: create AppKit autorelease pool", ErrNativeUnavailable)
	}
	defer pool.Send(objc.RegisterName("drain"))
	workspace := objc.ID(workspaceClass).Send(objc.RegisterName("sharedWorkspace"))
	if workspace == 0 {
		return 0, fmt.Errorf("%w: read NSWorkspace", ErrNativeUnavailable)
	}
	application := objc.ID(workspace).Send(objc.RegisterName("frontmostApplication"))
	if application == 0 {
		return 0, ErrNoFrontmostApp
	}
	pid := objc.Send[int32](application, objc.RegisterName("processIdentifier"))
	if pid <= 0 {
		return 0, ErrNoFrontmostApp
	}
	return pid, nil
}

func nativeAXError(operation string, code int32) error {
	switch code {
	case axBudgetExpired:
		return context.DeadlineExceeded
	case axPressRevoked:
		return ErrTargetChanged
	case axInputChanged:
		return errDirectInputChanged
	case axMissingOperationName:
		return ErrNativeUnavailable
	}
	cause := fmt.Errorf("%w: %s (%d)", ErrNativeAX, operation, code)
	if code == axErrorAPIDisabled {
		cause = fmt.Errorf("%w: Accessibility API disabled during %s", ErrPermissionDenied, operation)
	}
	return &axCallError{code: code, cause: cause}
}

var secureEventInputMu sync.Mutex

func secureEventInputEnabled(api *nativeAPI) bool {
	secureEventInputMu.Lock()
	defer secureEventInputMu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return api.isSecureEventInputOn() != 0
}
