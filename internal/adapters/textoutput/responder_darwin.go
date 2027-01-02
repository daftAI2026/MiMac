//go:build darwin

// [INPUT] Frozen editor, selection, hardware input and original deadline.
// [OUTPUT] Revalidated paste target, with one shared retry and scoped field replacement.
// [POS] Direct paste preflight.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"time"
)

// Only a concrete text control can contradict the next focused responder.
// An AXGroup or AXWebArea may be recreated on every accessibility query.
func pinPasteEditor(api *nativeAPI, s *snapshot) error {
	root := s.directFinalRoot
	if root == 0 {
		root = s.editableRoot
	}
	s.directFinalRootEditor = false
	if root != 0 && (s.directFinalRole == "container" || s.editableRoot != 0) {
		editor, err := editorRole(api, root)
		if err != nil && !errors.Is(err, errContainerOnly) {
			return err
		}
		s.directFinalRootEditor = editor
	}
	return nil
}

func (s snapshot) pasteEditor() uintptr {
	if s.directFinalRole == "editor" && s.editableRoot == 0 {
		return s.element
	}
	if s.directFinalRootEditor {
		if s.editableRoot != 0 {
			return s.editableRoot
		}
		return s.directFinalRoot
	}
	return 0
}

func confirmPasteResponder(api *nativeAPI, state *snapshot, text string) error {
	finishCaptureCheck := beginDirectCaptureCheck(api, state)
	finish := func(err error) error {
		if finishCaptureCheck != nil {
			return finishCaptureCheck(err)
		}
		return err
	}
	directCaptureCheckStep(api, "input")
	var budgetErr error
	if state.directFinalStep == "before_borrow" || state.directFinalStep == "before_post" {
		budgetErr = beginDirectWriteProof(api, state)
	} else {
		budgetErr = checkDirectFinalBudget(api)
	}
	if budgetErr != nil {
		return finish(budgetErr)
	}
	err := firstDirectRead(api, state, func() error {
		return checkPasteResponder(api, state, text)
	})
	err = retryPasteResponder(api, state, text, err)
	return finish(err)
}

func retryPasteResponder(api *nativeAPI, state *snapshot, text string, err error) error {
	return retryPasteResponderRead(api, state, err, func() error {
		return checkPasteResponder(api, state, text)
	})
}

func retryPasteResponderRead(api *nativeAPI, state *snapshot, err error, read func() error) error {
	if !IsTransientFocusError(err) || state.directFinalReads != 0 || state.directSelectionRetryUsed || read == nil {
		return err
	}
	code := DeliveryDiagnostics(err).AXCode
	directCaptureCheckStep(api, "input")
	if budgetErr := checkDirectFinalBudget(api); budgetErr != nil {
		return &directFinalFocusReadError{cause: budgetErr, axCode: code}
	}
	startDirectRefetch(api)
	// A changed wrapper costs no retry. Only a failed AX read can come here.
	if err = read(); err != nil {
		return &directFinalFocusReadError{cause: err, refetches: 1, axCode: code}
	}
	state.directFinalReads, state.directFinalAXCode = 1, code
	if state.directFinalLive != nil {
		*state.directFinalLive = *state
	}
	return nil
}

// Reclassify the one freshly retained focus. Never query a discarded wrapper
// for permissions, protection or current selection. The process, window,
// marker, deadline and input counters belong to the original transaction.
func checkPasteResponder(api *nativeAPI, state *snapshot, text string) error {
	directCaptureCheckStep(api, "identity")
	if !state.directFinal || state.directFinalRoute != "pid_paste" || state.window == 0 || state.processStart == 0 ||
		state.capturedAt.IsZero() || time.Since(state.capturedAt) > finalTargetLifetime {
		return ErrInvalidTarget
	}
	directCaptureCheckStep(api, "permission")
	if api.isProcessTrusted() == 0 {
		return ErrPermissionDenied
	}
	directCaptureCheckStep(api, "secure_input")
	if secureEventInputEnabled(api) {
		return rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	directCaptureCheckStep(api, "foreground")
	pid, err := frontmostProcessID()
	if err != nil {
		return err
	}
	if pid != state.processID || runningApplicationStart(pid) != state.processStart {
		return ErrTargetChanged
	}
	directCaptureCheckStep(api, "focus")
	defer api.observeDirectMetadata()()
	batchedFocus, ancestorsFirst := false, false
	fresh := *state
	fresh.element, fresh.editableRoot, fresh.directFinalRoot, fresh.selection = 0, 0, 0, 0
	if api.directMetadataEnabled && api.copyMultiple != nil {
		appRoot := api.createApplication(pid)
		if appRoot == 0 {
			return ErrPermissionDenied
		}
		if err = setElementAXTimeout(api, appRoot, state.axTimeout); err != nil {
			api.cfRelease(appRoot)
			return err
		}
		// Read slow ancestors first. Only then sample current app focus
		// and the focused editor's own protection, parent and range.
		ancestorsFirst, err = prefetchBoundPastePath(api, state, appRoot)
		if err != nil {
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
			sameWin := api.cfEqual(winVal, state.window) != 0
			api.cfRelease(winVal)
			if !frontKnown || !frontmost {
				api.cfRelease(focVal)
				return ErrTargetChanged
			}
			if !sameWin {
				api.cfRelease(focVal)
				return ErrFocusedWindowChanged
			}
			var elementPID int32
			if code := api.getPID(focVal, &elementPID); code != axErrorSuccess || elementPID <= 0 {
				api.cfRelease(focVal)
				if code != axErrorSuccess {
					return nativeAXError("get focused element PID", code)
				}
				return ErrNoFocusedElement
			}
			fresh.element, pid = focVal, elementPID
			batchedFocus = true
		} else {
			fresh.element, pid, err = focusedElementWithTimeout(api, pid, state.axTimeout)
			if err != nil {
				return err
			}
		}
	} else {
		fresh.element, pid, err = focusedElementWithTimeout(api, pid, state.axTimeout)
		if err != nil {
			return err
		}
	}
	keep := false
	defer func() {
		if !keep {
			releaseCFReferences(api, fresh.element, fresh.editableRoot, fresh.directFinalRoot, fresh.selection)
		}
	}()
	if pid != state.processID {
		return ErrTargetChanged
	}
	directCaptureCheckStep(api, "window")
	if state.directInputRecheck && api.cfEqual(state.element, fresh.element) == 0 {
		return ErrFocusedElementChanged
	}
	if ancestorsFirst && (!batchedFocus || api.cfEqual(state.element, fresh.element) == 0) {
		api.resetDirectMetadata()
		ancestorsFirst = false
	}
	web := state.directFinalRole == "editor" && (state.directFinalStep == "capture_check" || state.directWebSlot != nil)
	if err = api.prefetchLeafBatch(fresh.element, state.marker != 0, web); err != nil {
		return err
	}
	if ancestorsFirst {
		// A rebuilt hierarchy must pass the ordinary full check below.
		parent, lookupErr := api.optionalAttribute(fresh.element, "AXParent")
		if lookupErr != nil {
			return lookupErr
		}
		ancestorsFirst = parent != 0 && api.cfEqual(parent, state.directParentHint) != 0
		releaseCFReferences(api, parent)
	}
	if err = checkResponderWindow(api, fresh.element, state.window); err != nil {
		return err
	}
	// Capture just checked the full path. Close that observation with
	// a fresh app and leaf batch. Both clipboard boundaries independently
	// check every ancestor. A root, static child or changed role also
	// requires the ordinary walk here.
	closingEditor := batchedFocus && state.directFinalStep == "capture_check" && api.directReserveRetry &&
		state.directFinalRole == "editor" && !state.requireEmptyField && !state.directRequiresRoot &&
		state.editableRoot == 0 && state.directFinalRoot == 0 && state.marker == 0 &&
		state.element != 0 && api.cfEqual(state.element, fresh.element) != 0 &&
		api.metadata != nil && api.metadata.matchesLeaf(api, fresh.element)
	// Lightweight before_post fast path: before_borrow already validated the
	// full ancestor chain milliseconds earlier. When the exact same opaque
	// leaf still holds focus with no frozen selection/marker, confirm its
	// safety, window, non-readonly/disabled state, text and input budget in
	// 2 IPCs instead of re-walking every intermediate ancestor.
	if state.directFinalStep == "before_post" && state.directFinalRole == "container" && state.selection == 0 && state.marker == 0 &&
		!state.requireEmptyField && state.editableRoot == 0 && state.directFinalRoot == 0 &&
		state.element != 0 && api.cfEqual(state.element, fresh.element) != 0 &&
		api.directMetadataEnabled && api.copyMultiple != nil {
		directCaptureCheckStep(api, "protection")
		if _, err = api.nodeProtection(fresh.element); err != nil {
			return err
		}
		if err = checkPasteAncestor(api, fresh.element); err != nil {
			return err
		}
		if err = validateContainerPaste(api, state, &fresh); err != nil {
			return err
		}
		directCaptureCheckStep(api, "text")
		if err = validateDirectFinalText(api, fresh, text, "revalidate"); err != nil {
			return err
		}
		directCaptureCheckStep(api, "input")
		if err = checkDirectFinalBudget(api); err != nil {
			return err
		}
		keep = true
		releaseCFReferences(api, state.element, state.editableRoot, state.directFinalRoot, state.selection)
		*state = fresh
		if state.directFinalLive != nil {
			*state.directFinalLive = fresh
		}
		return nil
	}
	directCaptureCheckStep(api, "role")
	role, err := api.requiredAttribute(fresh.element, "AXRole")
	if err != nil {
		return err
	}
	static := api.cfGetTypeID(role) == api.cfStringGetTypeID() && api.stringEquals(role, "AXStaticText")
	api.cfRelease(role)
	selectionElement := fresh.element
	if static {
		closingEditor = false
		directCaptureCheckStep(api, "protection")
		if err := api.checkProtectedPath(fresh.element, true); err != nil {
			return err
		}
		if err := checkPasteAncestor(api, fresh.element); err != nil {
			return err
		}
		directCaptureCheckStep(api, "editable_root")
		fresh.editableRoot, err = captureActiveEditableRoot(api, fresh.element, pid, state.window, state.axTimeout)
		if err != nil {
			return err
		}
		fresh.directFinalRole = "editor"
		selectionElement = fresh.editableRoot
	} else {
		directCaptureCheckStep(api, "protection")
		if closingEditor {
			if _, err = api.nodeProtection(fresh.element); err != nil {
				return err
			}
			_, fresh.directFinalRole, err = classifyDirectLeaf(api, fresh.element, "revalidate")
		} else {
			_, fresh.directFinalRole, err = classifyDirectElement(api, fresh.element, "revalidate", true)
		}
		if err != nil {
			return err
		}
		directCaptureCheckStep(api, "editable_root")
		fresh.directFinalRoot, err = directFinalEditableRootReference(api, fresh.element, pid, state.axTimeout)
		if err != nil {
			return err
		}
		if closingEditor && (fresh.directFinalRole != "editor" || fresh.directFinalRoot != 0) {
			closingEditor = false
			if err = api.checkProtectedPath(fresh.element, true); err != nil {
				return err
			}
		}
		if root := fresh.directFinalRoot; root != 0 && api.cfEqual(root, fresh.element) == 0 {
			if err := checkResponderWindow(api, root, state.window); err != nil {
				return err
			}
			if _, _, err := classifyDirectElement(api, root, "revalidate", true); err != nil {
				return err
			}
		}
	}
	if err = validateContainerPaste(api, state, &fresh); err != nil {
		return err
	}
	if fresh.directRequiresRoot {
		selectionElement = fresh.directFinalRoot
	}
	if err = pinPasteEditor(api, &fresh); err != nil {
		return err
	}
	if err = checkPasteEditorSelection(api, state, &fresh, selectionElement); err != nil {
		return err
	}
	if state.requireEmptyField {
		directCaptureCheckStep(api, "empty_field")
		if empty, known := api.fieldIsEmpty(fresh.element); !known || !empty {
			return ErrTargetChanged
		}
	}
	directCaptureCheckStep(api, "text")
	if err = validateDirectFinalText(api, fresh, text, "revalidate"); err != nil {
		return err
	}
	directCaptureCheckStep(api, "anchor")
	if closingEditor {
		if err = confirmPasteProcess(api, state); err != nil {
			return err
		}
	} else if ancestorsFirst && fresh.directFinalRole == "editor" && fresh.directFinalRoot == 0 &&
		fresh.editableRoot == 0 && !fresh.directSelectionRetryUsed && !fresh.directSelectionGap {
		if err = validateDirectFinalWindowRef(api, state.window, pid); err != nil {
			return err
		}
		if err = confirmPasteProcess(api, state); err != nil {
			return err
		}
	} else {
		anchor := directFinalAnchor{processID: pid, processStart: state.processStart, window: state.window}
		if err = confirmDirectFinalAnchor(api, anchor, state.axTimeout); err != nil {
			return err
		}
	}
	// A responder accepted by the PID-only rule cannot become the new
	// strict target if the clipboard later turns out to contain promises.
	if state.selection == 0 && fresh.selection != 0 {
		markDirectPasteOnly(&fresh, "range_adopted")
	}
	// A stable editor supplies a retained starting point, never cached
	// attributes. The capturing target releases this reference on Close.
	if closingEditor && fresh.directParentHint == 0 && state.selection != 0 && fresh.selection != 0 && !fresh.directPasteOnly && api.axElementGetTypeID != nil {
		parent, parentErr := api.optionalAttribute(fresh.element, "AXParent")
		if parentErr != nil {
			return parentErr
		}
		if parent != 0 && api.cfGetTypeID(parent) != api.axElementGetTypeID() {
			api.cfRelease(parent)
			return rejectDelivery(ErrProtectionUnknown, "revalidate", "editor", "path_invalid")
		}
		fresh.directParentHint = parent
	}
	if state.directFinalStep == "capture_check" && fresh.directWebSlot == nil {
		bindWebPasteSlot(api, &fresh)
	}
	keep = true
	releaseCFReferences(api, state.element, state.editableRoot, state.directFinalRoot, state.selection)
	*state = fresh
	if state.directFinalLive != nil {
		*state.directFinalLive = fresh
	}
	return nil
}

// The caller owns both observations and has already checked process, window
// and protection. Do not read a new range until editor identity permits it.
func checkPasteEditorSelection(api *nativeAPI, state, fresh *snapshot, selectionElement uintptr) error {
	if state.directInputRecheck && (fresh.directFinalRole != "editor" || !samePasteEditor(api, state, fresh, selectionElement)) {
		return ErrFocusedElementChanged
	}
	state.directPreviousEditor = ""
	var previousEditor string
	if old := state.pasteEditor(); old != 0 {
		current := fresh.pasteEditor()
		if current == 0 || api.cfEqual(old, current) == 0 {
			// A live second field is a conflict even at the same offset. Only
			// AXInvalidUIElement positively identifies a destroyed wrapper.
			role, _, probeErr := api.singleAttribute(old, "AXRole")
			if probeErr == nil && role == 0 {
				probeErr = ErrNoFocusedElement
			}
			releaseCFReferences(api, role)
			if DeliveryDiagnostics(probeErr).AXCode == axErrorCannotComplete {
				directCaptureCheckReject(api, "identity_unknown")
				return probeErr
			}
			if DeliveryDiagnostics(probeErr).AXCode != axErrorInvalidUIElement {
				if probeErr == nil {
					directCaptureCheckReject(api, "old_control_live")
					state.directPreviousEditor = "live"
					state.directSameLeaf, state.directSameRoot = pasteIdentityDiagnostic(api, state, fresh)
				} else {
					directCaptureCheckReject(api, "identity_unknown")
				}
				return ErrFocusedElementChanged
			}
			previousEditor = "invalidated"
		}
	}
	if state.directPasteOnly && state.directPasteOnlyReasons == 0 {
		markDirectPasteOnly(fresh, "other")
	}
	if fresh.directRequiresRoot {
		markDirectPasteOnly(fresh, "root_required")
	}
	if state.element == 0 || api.cfEqual(state.element, fresh.element) == 0 || !samePasteRootProof(api, state, fresh) {
		markDirectPasteOnly(fresh, "control_changed")
	}
	if state.directSlotRebuilt {
		// Never follow a second replacement or a field that moved after the borrow.
		if previousEditor != "" || !samePasteEditor(api, state, fresh, selectionElement) || !matchesWebPasteSlot(api, state, fresh) {
			return ErrFocusedElementChanged
		}
	} else if previousEditor == "invalidated" && matchesWebPasteSlot(api, state, fresh) {
		fresh.directSlotRebuilt = true
		fresh.directSameLeaf, fresh.directSameRoot = pasteIdentityDiagnostic(api, state, fresh)
	} else if state.directPasteOnlyReasons&pasteOnlyRangeAdopted != 0 || state.editableRoot != 0 {
		if !samePasteEditor(api, state, fresh, selectionElement) {
			fresh.directGapSkip = "identity"
			fresh.directSameLeaf, fresh.directSameRoot = pasteIdentityDiagnostic(api, state, fresh)
			fresh.directRetryReadResult = "skipped"
			copyPasteGapDiagnostics(state, *fresh)
			state.directPreviousEditor = previousEditor
			return ErrFocusedElementChanged
		}
	}
	err := pasteSelection(api, *state, fresh, selectionElement)
	// A later text or anchor failure must not start a second focus lookup.
	copyPasteGapDiagnostics(state, *fresh)
	if err != nil && previousEditor != "" {
		state.directPreviousEditor = previousEditor
	}
	return err
}

// This is a read plan, never permission to paste. The normal responder
// checks still validate every node, range, focus and explicit denial. Only
// use the ordering when every link to the app was fetched in this pass.
func prefetchBoundPastePath(api *nativeAPI, s *snapshot, app uintptr) (bool, error) {
	if (s.directFinalStep != "before_borrow" && s.directFinalStep != "before_post") ||
		s.directFinalRole != "editor" || s.element == 0 || s.selection == 0 || s.marker != 0 ||
		s.editableRoot != 0 || s.directFinalRoot != 0 || s.directRequiresRoot || s.requireEmptyField ||
		s.directPasteOnly || s.directFinalReads != 0 || !api.directReserveRetry || api.metadata == nil || s.directParentHint == 0 {
		return false, nil
	}
	err := verifyWindowAncestor(api, s.directParentHint, app)
	if err != nil && !errors.Is(err, ErrFocusedWindowChanged) && DeliveryDiagnostics(err).AXCode != axErrorInvalidUIElement {
		return false, err
	}
	if _, found := api.metadata.lookupNode(api, s.window); err != nil || !found {
		// A stale hint or window-terminated AX tree is not evidence
		// against the current responder. Start from fresh focus as usual.
		api.resetDirectMetadata()
		return false, nil
	}
	return true, nil
}

// The caller has checked the process, window, focus and protection path.
// A frozen selection may be reread only from the same verified range source.
// A matching ancestor alone cannot prove that the focused control stayed the same.
func samePasteEditor(api *nativeAPI, state, fresh *snapshot, element uintptr) bool {
	// A renderer-destroyed wrapper (control_changed) already passed the
	// old_control_live check; once the new live leaf is stable (sameLeaf),
	// keep it eligible for selection confirmation and one-shot gap retry.
	allowedPasteOnly := uint8(pasteOnlyRangeAdopted | pasteOnlyLegacyGap | pasteOnlyControlChanged)
	if state.directPasteOnly && (state.directPasteOnlyReasons == 0 || state.directPasteOnlyReasons&^allowedPasteOnly != 0) {
		return false
	}
	if state.directFinalRole != "editor" || fresh.directFinalRole != "editor" {
		return false
	}
	source := directRangeSource(*state)
	freshSource := directRangeSource(*fresh)
	if source == "none" || source != freshSource {
		return false
	}
	sameLeaf := state.element != 0 && fresh.element != 0 && api.cfEqual(state.element, fresh.element) != 0
	if source == "leaf" {
		return sameLeaf && sameDirectFinalRoot(api, state, fresh) && element != 0 && api.cfEqual(element, fresh.element) != 0
	}
	if source != "root" || state.directRequiresRoot || fresh.directRequiresRoot || state.editableRoot == 0 || fresh.editableRoot == 0 || !sameLeaf {
		return false
	}
	oldRoot, freshRoot := pasteRangeElement(state), pasteRangeElement(fresh)
	return oldRoot != 0 && freshRoot != 0 && api.cfEqual(oldRoot, freshRoot) != 0 && api.cfEqual(element, freshRoot) != 0
}

func sameDirectFinalRoot(api *nativeAPI, state, fresh *snapshot) bool {
	oldRoot, newRoot := state.directFinalRoot, fresh.directFinalRoot
	if oldRoot == 0 || newRoot == 0 {
		return oldRoot == 0 && newRoot == 0
	}
	return api.cfEqual(oldRoot, newRoot) != 0
}

func samePasteRootProof(api *nativeAPI, state, fresh *snapshot) bool {
	initialDiscovery := state.directFinalStep == "capture_check" && state.directFinalReads == 0 && state.selection == 0 &&
		state.editableRoot == 0 && state.directFinalRoot == 0
	if state.editableRoot != 0 {
		return fresh.editableRoot != 0 && api.cfEqual(state.editableRoot, fresh.editableRoot) != 0
	}
	if fresh.editableRoot != 0 {
		if state.directFinalRoot != 0 {
			return api.cfEqual(state.directFinalRoot, fresh.editableRoot) != 0
		}
		return initialDiscovery
	}
	return sameDirectFinalRoot(api, state, fresh) || initialDiscovery
}

func pasteRangeElement(state *snapshot) uintptr {
	if state == nil {
		return 0
	}
	if directRangeSource(*state) == "root" {
		if state.editableRoot != 0 {
			return state.editableRoot
		}
		return state.directFinalRoot
	}
	return state.element
}

func pasteIdentityDiagnostic(api *nativeAPI, state, fresh *snapshot) (sameLeaf, sameRoot string) {
	switch {
	case state.element == 0 || fresh.element == 0:
		sameLeaf = "unknown"
	case api.cfEqual(state.element, fresh.element) != 0:
		sameLeaf = "yes"
	default:
		sameLeaf = "no"
	}
	oldSource, freshSource := directRangeSource(*state), directRangeSource(*fresh)
	if oldSource != "root" && freshSource != "root" {
		if state.directFinalRoot == 0 && fresh.directFinalRoot == 0 {
			return sameLeaf, "not_applicable"
		}
		if state.directFinalRoot == 0 || fresh.directFinalRoot == 0 {
			return sameLeaf, "no"
		}
		if api.cfEqual(state.directFinalRoot, fresh.directFinalRoot) != 0 {
			return sameLeaf, "yes"
		}
		return sameLeaf, "no"
	}
	oldRoot, newRoot := pasteRangeElement(state), pasteRangeElement(fresh)
	switch {
	case oldRoot == 0 || newRoot == 0:
		sameRoot = "unknown"
	case api.cfEqual(oldRoot, newRoot) != 0:
		sameRoot = "yes"
	default:
		sameRoot = "no"
	}
	return sameLeaf, sameRoot
}

func markDirectPasteOnly(state *snapshot, reason string) {
	if state == nil {
		return
	}
	state.directPasteOnly = true
	switch reason {
	case "range_adopted":
		state.directPasteOnlyReasons |= pasteOnlyRangeAdopted
	case "control_changed":
		state.directPasteOnlyReasons |= pasteOnlyControlChanged
	case "root_required":
		state.directPasteOnlyReasons |= pasteOnlyRootRequired
	case "other":
		state.directPasteOnlyReasons |= pasteOnlyOther
	case "legacy_gap":
		state.directPasteOnlyReasons |= pasteOnlyLegacyGap
	default:
		state.directPasteOnlyReasons |= pasteOnlyOther
	}
}

func copyPasteGapDiagnostics(state *snapshot, fresh snapshot) {
	if state == nil {
		return
	}
	state.directPasteOnly, state.directPasteOnlyReasons = fresh.directPasteOnly, fresh.directPasteOnlyReasons
	state.directGapSkip, state.directSameLeaf, state.directSameRoot = fresh.directGapSkip, fresh.directSameLeaf, fresh.directSameRoot
	state.directRetryReadResult, state.directSelectionRetryUsed = fresh.directRetryReadResult, fresh.directSelectionRetryUsed
}

func pasteGapSkipReason(api *nativeAPI, state, fresh *snapshot, element uintptr) string {
	if !state.directFinal || state.directFinalRoute != "pid_paste" {
		return "not_direct"
	}
	if state.requireEmptyField {
		return "empty_field"
	}
	// Closing capture may confirm a missing range once on the exact
	// original concrete editor. It cannot adopt a different responder,
	// reread a marker, or assume a highlighted selection is unchanged.
	switch state.directFinalStep {
	case "capture_check":
		if state.directPasteOnly || state.marker != 0 || state.selection == 0 ||
			directRangeSource(*state) != "leaf" || !samePasteEditor(api, state, fresh, element) {
			return "wrong_step"
		}
	case "before_borrow", "before_post":
	default:
		return "wrong_step"
	}
	if state.directFinalReads != 0 || state.directSelectionRetryUsed || !api.directReserveRetry {
		return "retry_used"
	}
	if api.eventCounter == nil {
		return "no_counter"
	}
	if api.directDeadline.IsZero() || state.directFinalDeadline != api.directDeadline {
		return "expired"
	}
	if state.directInput != api.directInput {
		return "input_changed"
	}
	allowedReasons := uint8(pasteOnlyRangeAdopted | pasteOnlyLegacyGap | pasteOnlyControlChanged)
	if state.directPasteOnly && (state.directPasteOnlyReasons == 0 || state.directPasteOnlyReasons&^allowedReasons != 0) {
		switch {
		case state.directPasteOnlyReasons&pasteOnlyRootRequired != 0:
			return "root_required"
		default:
			return "other"
		}
	}
	if !samePasteEditor(api, state, fresh, element) {
		return "identity"
	}
	return "none"
}

func pasteGapCanReuse(api *nativeAPI, state, fresh *snapshot, element uintptr, missingReason string) bool {
	if !state.directFinal || state.directFinalRoute != "pid_paste" || state.requireEmptyField ||
		api.eventCounter == nil || state.editableRoot != 0 || directRangeSource(*state) != "leaf" ||
		!samePasteEditor(api, state, fresh, element) {
		return false
	}
	switch state.directFinalStep {
	case "before_borrow", "before_post":
		if state.directPasteOnlyReasons&^pasteOnlyLegacyGap == 0 {
			return missingReason == "missing_selection" || missingReason == "marker_changed"
		}
	case "capture_check":
	default:
		return false
	}
	// A caret can disappear from AX even though the same editor still owns
	// it. Keep it for comparison if it reappears. Cmd+V uses the live caret,
	// never this offset. Do not infer a replacement range or a marker.
	if missingReason != "missing_selection" || state.marker != 0 || state.selection == 0 ||
		state.directPasteOnlyReasons&^(pasteOnlyRangeAdopted|pasteOnlyLegacyGap) != 0 {
		return false
	}
	before, ok := readNativeRange(api, state.selection)
	return ok && before.location >= 0 && before.length == 0
}

func pasteSelection(api *nativeAPI, state snapshot, fresh *snapshot, element uintptr) error {
	if state.directSelectionGap && !fresh.directSlotRebuilt && !samePasteEditor(api, &state, fresh, element) {
		fresh.directSameLeaf, fresh.directSameRoot = "no", "unknown"
		fresh.directGapSkip, fresh.directRetryReadResult = "identity", "skipped"
		return ErrFocusedElementChanged
	}
	read := func(frozen uintptr, lookup func() (uintptr, error), missingReason string) (uintptr, error) {
		current, err := lookup()
		if err != nil || current != 0 || frozen == 0 || state.directInputRecheck {
			return current, err
		}
		// The new field may not expose its caret until after the clipboard
		// handoff. Preserve only a collapsed caret for the scheduled pre-post
		// comparison. A second miss, a highlight or a different range blocks.
		if fresh.directSlotRebuilt && !state.directSlotRebuilt && state.directFinalStep == "before_borrow" && missingReason == "missing_selection" {
			if before, ok := readNativeRange(api, frozen); ok && before.location >= 0 && before.length == 0 {
				fresh.directSelectionRetryUsed = true
				return api.cfRetain(frozen), nil
			}
		}
		fresh.directRetryReadResult = "not_attempted"
		fresh.directGapSkip = pasteGapSkipReason(api, &state, fresh, element)
		fresh.directSameLeaf, fresh.directSameRoot = pasteIdentityDiagnostic(api, &state, fresh)
		if missingReason == "marker_changed" && (fresh.directPasteOnlyReasons&pasteOnlyRangeAdopted != 0 || state.editableRoot != 0 || fresh.editableRoot != 0) {
			fresh.directGapSkip, fresh.directRetryReadResult = "marker_missing", "skipped"
			return 0, nil
		}
		if fresh.directGapSkip != "none" {
			if fresh.directGapSkip == "retry_used" && state.directSelectionGap && pasteGapCanReuse(api, &state, fresh, element, missingReason) {
				if err := checkDirectFinalBudget(api); err != nil {
					fresh.directGapSkip, fresh.directRetryReadResult = "expired", "failed"
					return 0, err
				}
				fresh.directRetryReadResult = "still_missing"
				return api.cfRetain(frozen), nil
			}
			fresh.directRetryReadResult = "skipped"
			return 0, nil
		}
		if err := checkDirectFinalBudget(api); err != nil {
			fresh.directGapSkip, fresh.directRetryReadResult = "expired", "failed"
			return 0, err
		}
		if api == nil || api.isSecureEventInputOn == nil {
			fresh.directGapSkip, fresh.directRetryReadResult = "protection", "failed"
			return 0, rejectDelivery(ErrProtectionUnknown, "revalidate", "editor", "protection_missing")
		}
		if secureEventInputEnabled(api) {
			fresh.directGapSkip, fresh.directRetryReadResult = "protection", "failed"
			return 0, rejectDelivery(ErrSecureInput, "revalidate", "editor", "secure_event")
		}
		fresh.directSelectionRetryUsed = true
		current, err = lookup()
		if err != nil {
			fresh.directRetryReadResult = "failed"
			return current, err
		}
		if current == 0 {
			if err := checkDirectFinalBudget(api); err != nil {
				fresh.directGapSkip, fresh.directRetryReadResult = "expired", "failed"
				return 0, err
			}
			if pasteGapCanReuse(api, &state, fresh, element, missingReason) {
				fresh.directSelectionGap = true
				markDirectPasteOnly(fresh, "legacy_gap")
				fresh.directRetryReadResult = "still_missing"
				return api.cfRetain(frozen), nil
			}
			fresh.directRetryReadResult = "still_missing"
			return 0, nil
		}
		if err := checkDirectFinalBudget(api); err != nil {
			fresh.directGapSkip, fresh.directRetryReadResult = "expired", "failed"
			api.cfRelease(current)
			return 0, err
		}
		fresh.directRetryReadResult = "recovered"
		return current, nil
	}
	directCaptureCheckStep(api, "selection")
	current, err := read(state.selection, func() (uintptr, error) {
		return selectedRangeIfAvailable(api, element, true)
	}, "missing_selection")
	if err != nil {
		return err
	}
	if state.selection != 0 {
		if current == 0 {
			return rejectDelivery(ErrSelectionChanged, "", state.directFinalRole, "missing_selection")
		}
		before, beforeOK := readNativeRange(api, state.selection)
		after, afterOK := readNativeRange(api, current)
		if !beforeOK || !afterOK || before.location < 0 || before.length < 0 || before != after {
			if fresh.directRetryReadResult == "recovered" {
				fresh.directRetryReadResult = "changed"
			}
			api.cfRelease(current)
			return rejectDelivery(ErrSelectionChanged, "", state.directFinalRole, "range_changed")
		}
	}
	fresh.selection = current
	if state.selection == 0 && current != 0 {
		markDirectPasteOnly(fresh, "range_adopted")
	}
	if state.marker != 0 {
		directCaptureCheckStep(api, "marker")
		marker, err := read(state.marker, func() (uintptr, error) {
			return api.optionalAttribute(element, "AXSelectedTextMarkerRange")
		}, "marker_changed")
		if err != nil {
			return err
		}
		if marker == 0 {
			return rejectDelivery(ErrSelectionChanged, "", state.directFinalRole, "marker_changed")
		}
		same := api.cfEqual(marker, state.marker) != 0
		api.cfRelease(marker)
		if !same {
			fresh.directRetryReadResult = "changed"
			directCaptureCheckReject(api, "marker_changed")
			return rejectDelivery(ErrSelectionChanged, "", fresh.directFinalRole, "marker_changed")
		}
	}
	// The caller has already rejected live or unknown previous editors.
	// Even after a positive invalidation and equal range/marker, two
	// concrete fields can share an editable ancestor. Neither a range
	// nor that ancestor identifies the replacement as the original field.
	if !fresh.directSlotRebuilt && state.directFinal && state.directFinalRoute == "pid_paste" && state.selection != 0 &&
		state.directFinalRole == "editor" && fresh.directFinalRole == "editor" &&
		directRangeSource(state) == "leaf" && directRangeSource(*fresh) == "leaf" &&
		api.cfEqual(state.element, fresh.element) == 0 {
		fresh.directSameLeaf, fresh.directSameRoot = pasteIdentityDiagnostic(api, &state, fresh)
		return ErrFocusedElementChanged
	}
	return nil
}

func checkResponderWindow(api *nativeAPI, element, window uintptr) error {
	if window == 0 {
		return ErrFocusedWindowChanged
	}
	if api.cfEqual(element, window) != 0 {
		return nil
	}
	reported, err := api.optionalAttribute(element, "AXWindow")
	if err != nil {
		return err
	}
	if reported != 0 {
		defer api.cfRelease(reported)
		if api.cfGetTypeID(reported) != api.axElementGetTypeID() || api.cfEqual(reported, window) == 0 {
			return ErrFocusedWindowChanged
		}
		return nil
	}
	return verifyWindowAncestor(api, element, window)
}

// Layout ancestors do not themselves have keyboard focus. Reject actionable
// ancestors and explicit denials. Focus is checked on the actual responder
// and on a separately reported editable ancestor.
func checkPasteAncestor(api *nativeAPI, node uintptr) error {
	role, err := api.optionalAttribute(node, "AXRole")
	if err != nil {
		return err
	}
	if role != 0 {
		defer api.cfRelease(role)
		for _, deny := range []string{"AXButton", "AXMenu", "AXMenuBar", "AXMenuItem", "AXMenuButton", "AXPopUpButton"} {
			if api.stringEquals(role, deny) {
				return ErrNotEditable
			}
		}
	}
	if _, err, _ := api.deliveryEditableAttribute(node); err != nil {
		return err
	}
	if readOnly, err := api.readOnlyAttribute(node); err != nil {
		return err
	} else if readOnly {
		return ErrNotEditable
	}
	if enabled, known, err := api.deliveryBooleanAttribute(node, "AXEnabled"); err != nil {
		return err
	} else if known && !enabled {
		return ErrNotEditable
	}
	return nil
}
