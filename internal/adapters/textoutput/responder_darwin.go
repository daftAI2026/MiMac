//go:build darwin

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
	if err := checkDirectFinalBudget(api); err != nil {
		return finish(err)
	}
	err := firstDirectRead(api, state, func() error {
		return checkPasteResponder(api, state, text)
	})
	err = retryPasteResponder(api, state, text, err)
	return finish(err)
}

func retryPasteResponder(api *nativeAPI, state *snapshot, text string, err error) error {
	if !IsTransientFocusError(err) || state.directFinalReads != 0 {
		return err
	}
	return retryPasteResponderRead(api, state, err, func() error {
		return checkPasteResponder(api, state, text)
	})
}

func retryPasteResponderRead(api *nativeAPI, state *snapshot, err error, read func() error) error {
	if !IsTransientFocusError(err) || state.directFinalReads != 0 || read == nil {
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
	fresh := *state
	fresh.element, fresh.editableRoot, fresh.directFinalRoot, fresh.selection = 0, 0, 0, 0
	fresh.element, pid, err = focusedElementWithTimeout(api, pid, state.axTimeout)
	if err != nil {
		return err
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
	defer api.observeDirectMetadata()()
	if err = checkResponderWindow(api, fresh.element, state.window); err != nil {
		return err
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
		_, fresh.directFinalRole, err = classifyDirectElement(api, fresh.element, "revalidate", true)
		if err != nil {
			return err
		}
		directCaptureCheckStep(api, "editable_root")
		fresh.directFinalRoot, err = directFinalEditableRootReference(api, fresh.element, pid, state.axTimeout)
		if err != nil {
			return err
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
				} else {
					directCaptureCheckReject(api, "identity_unknown")
				}
				return ErrFocusedElementChanged
			}
		}
	}
	if err = pasteSelection(api, *state, &fresh, selectionElement); err != nil {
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
	anchor := directFinalAnchor{processID: pid, processStart: state.processStart, window: state.window}
	if err = confirmDirectFinalAnchor(api, anchor, state.axTimeout); err != nil {
		return err
	}
	// A responder accepted by the PID-only rule cannot become the new
	// strict target if the clipboard later turns out to contain promises.
	fresh.directPasteOnly = fresh.directSelectionGap || fresh.directRequiresRoot || state.directPasteOnly || api.cfEqual(state.element, fresh.element) == 0 ||
		(state.selection == 0 && fresh.selection != 0)
	keep = true
	releaseCFReferences(api, state.element, state.editableRoot, state.directFinalRoot, state.selection)
	*state = fresh
	if state.directFinalLive != nil {
		*state.directFinalLive = fresh
	}
	return nil
}

// The caller has checked the process, window, focus and protection path.
// Only a concrete focused editor can bridge an absent attribute. A matching
// ancestor alone cannot prove that the focused control stayed the same.
func samePasteEditor(api *nativeAPI, state, fresh *snapshot, element uintptr) bool {
	// A previous PID-only adoption may have replaced the locked editor.
	if state.directPasteOnly && !state.directSelectionGap {
		return false
	}
	return state.directFinalRole == "editor" && fresh.directFinalRole == "editor" &&
		state.editableRoot == 0 && fresh.editableRoot == 0 && element == fresh.element &&
		element != 0 && api.cfEqual(state.element, element) != 0
}

// Keep the frozen evidence across a gap so the next gate can still detect
// drift. Each successful read owns one reference, including a retained copy.
func pasteSelection(api *nativeAPI, state snapshot, fresh *snapshot, element uintptr) error {
	if state.directSelectionGap && !samePasteEditor(api, &state, fresh, element) {
		return ErrFocusedElementChanged
	}
	read := func(frozen uintptr, lookup func() (uintptr, error)) (uintptr, error) {
		current, err := lookup()
		if err != nil || current != 0 || frozen == 0 {
			return current, err
		}
		if !state.directFinal || state.directFinalRoute != "pid_paste" || state.requireEmptyField ||
			(state.directFinalStep != "before_borrow" && state.directFinalStep != "before_post") ||
			!api.directReserveRetry || !samePasteEditor(api, &state, fresh, element) ||
			api.eventCounter == nil || api.directDeadline.IsZero() || state.directFinalDeadline != api.directDeadline || state.directInput != api.directInput {
			return 0, nil
		}
		if err := checkDirectFinalBudget(api); err != nil {
			return 0, err
		}
		current, err = lookup()
		if err != nil || current != 0 {
			return current, err
		}
		if err := checkDirectFinalBudget(api); err != nil {
			return 0, err
		}
		fresh.directSelectionGap = true
		return api.cfRetain(frozen), nil
	}
	directCaptureCheckStep(api, "selection")
	current, err := read(state.selection, func() (uintptr, error) {
		return selectedRangeIfAvailable(api, element, true)
	})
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
			api.cfRelease(current)
			return rejectDelivery(ErrSelectionChanged, "", state.directFinalRole, "range_changed")
		}
	}
	fresh.selection = current
	if state.marker != 0 {
		directCaptureCheckStep(api, "marker")
		marker, err := read(state.marker, func() (uintptr, error) {
			return api.optionalAttribute(element, "AXSelectedTextMarkerRange")
		})
		if err != nil {
			return err
		}
		if marker == 0 {
			return ErrNoFocusedElement
		}
		same := api.cfEqual(marker, state.marker) != 0
		api.cfRelease(marker)
		if !same {
			directCaptureCheckReject(api, "marker_changed")
			return rejectDelivery(ErrSelectionChanged, "", fresh.directFinalRole, "marker_changed")
		}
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
