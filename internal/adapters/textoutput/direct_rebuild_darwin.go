//go:build darwin

// [INPUT] Captured capability and refreshed focus.
// [OUTPUT] Revalidated target and sticky identity history.
// [POS] Direct output recovery.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"time"
)

type confirmCaptureAnchor func(*nativeAPI, directFinalAnchor, time.Duration) error

// Complete all capability reads before locking a selection. Both attempts use
// this path, each with its own retained roots, routing flags and metadata.
func readDirectCapability(api *nativeAPI, s *snapshot) error {
	if err := setElementAXTimeout(api, s.element, s.axTimeout); err != nil {
		recordDirectFinalAXStep(s, "capability", err)
		return err
	}
	defer api.observeDirectMetadata()()
	if err := api.prefetchDirectLeaf(s.element, true); err != nil {
		recordDirectFinalAXStep(s, "leaf_metadata", err)
		return err
	}
	root, err := directFinalEditableRootReference(api, s.element, s.processID, s.axTimeout)
	if err != nil {
		recordDirectFinalAXStep(s, "editable_root", err)
		return err
	}
	s.directFinalRoot = root
	probe, err := captureDirectCapability(api, s)
	if err != nil {
		recordDirectFinalAXStep(s, "capability", err)
		return err
	}
	if s.directFinalRole == "" {
		s.directFinalRole = directFinalRoleClass(api, s.element)
	}
	if s.pasteText && axRoleIs(api, s.element, "AXStaticText") {
		s.editableRoot, err = captureActiveEditableRoot(api, s.element, s.processID, s.window, s.axTimeout)
		recordDirectFinalAXStep(s, "editable_root", err)
		return err
	}
	if !s.pasteText {
		s.marker, s.unicodeText, err = textCapability(api, s.element)
		if errors.Is(err, ErrUnsupportedTarget) {
			s.pasteText = true
		} else if err != nil {
			recordDirectFinalAXStep(s, "text_capability", err)
			return err
		}
		// A marker-only editor can take a whole Unicode event. An editor
		// without a setter or marker still needs the constrained paste path.
		s.pasteText = s.pasteText || s.unicodeText || probe && s.marker == 0
	}
	if axRoleIs(api, s.element, "AXUnknown") {
		releaseCFReferences(api, s.marker)
		s.marker, s.unicodeText, s.pasteText = 0, false, true
	}
	return nil
}

// A stale parent says nothing about the old leaf. When focus differs, require
// an independent invalid-element result on that leaf, never a timeout.
func requireInvalidControl(api *nativeAPI, element uintptr) error {
	role, code, err := api.singleAttribute(element, "AXRole")
	releaseCFReferences(api, role)
	if code == axErrorInvalidUIElement {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrFocusedElementChanged
}

// The caller owns fresh and the original anchor. Only a completed probe can
// transfer the new capability references into the capture.
func rebuildDirectCapability(api *nativeAPI, old snapshot, fresh uintptr, code int32, confirm confirmCaptureAnchor) (snapshot, error) {
	if !old.directFinal || !old.verifyAX || old.directFinalStep != "capability" || old.directFinalSent || old.directFinalReads != 0 ||
		!old.capturedAt.IsZero() || old.selection != 0 || old.marker != 0 || old.editableRoot != 0 ||
		old.processID <= 0 || old.processStart == 0 || old.window == 0 || api.eventCounter == nil ||
		api.directDeadline.IsZero() || old.directFinalDeadline != api.directDeadline || old.directInput != api.directInput {
		return snapshot{}, ErrFocusedElementChanged
	}
	if api.isProcessTrusted() == 0 {
		return snapshot{}, ErrPermissionDenied
	}
	if secureEventInputEnabled(api) {
		return snapshot{}, rejectDelivery(ErrSecureInput, "", "", "secure_event")
	}
	anchor := directFinalAnchor{processID: old.processID, processStart: old.processStart, window: old.window}
	if err := confirm(api, anchor, old.axTimeout); err != nil {
		return snapshot{}, err
	}
	if api.cfEqual(old.element, fresh) == 0 {
		if code != axErrorInvalidUIElement {
			return snapshot{}, ErrFocusedElementChanged
		}
		if err := requireInvalidControl(api, old.element); err != nil {
			return snapshot{}, err
		}
	}
	defer api.observeDirectMetadata()()
	if err := checkResponderWindow(api, fresh, old.window); err != nil {
		return snapshot{}, err
	}
	candidate := snapshot{
		processID: old.processID, processStart: old.processStart, window: old.window, element: fresh,
		directFinal: true, verifyAX: old.verifyAX, ownedText: old.ownedText, requireEmptyField: old.requireEmptyField,
		directFinalStep: "capability", directFinalDeadline: old.directFinalDeadline, directInput: old.directInput, directPointer: old.directPointer, directWheel: old.directWheel,
		axTimeout: old.axTimeout, directFinalReads: 1, directFinalAXCode: code, directFinalFirstAXStep: old.directFinalFirstAXStep,
	}
	keep := false
	defer func() {
		if !keep {
			releaseCFReferences(api, candidate.directFinalRoot, candidate.editableRoot, candidate.marker)
		}
	}()
	if err := readDirectCapability(api, &candidate); err != nil {
		return snapshot{}, err
	}
	// A working native setter must not bypass a denial on a fresh ancestor.
	if err := api.checkProtectedPath(fresh, true); err != nil {
		return snapshot{}, err
	}
	if root := candidate.directFinalRoot; root != 0 && api.cfEqual(root, fresh) == 0 {
		if err := checkResponderWindow(api, root, old.window); err != nil {
			return snapshot{}, err
		}
		_, kind, err := classifyDirectElement(api, root, "capture", true)
		if err != nil {
			return snapshot{}, err
		}
		// Two different live editor roots are also positive evidence of a switch.
		prior := old.directFinalRoot
		if kind == "editor" && prior != 0 && api.cfEqual(prior, old.element) == 0 && api.cfEqual(prior, root) == 0 {
			editor, err := editorRole(api, prior)
			if editor {
				return snapshot{}, ErrFocusedElementChanged
			}
			if err != nil && DeliveryDiagnostics(err).AXCode != axErrorInvalidUIElement {
				return snapshot{}, err
			}
		}
	}
	if err := checkDirectFinalBudget(api); err != nil {
		return snapshot{}, err
	}
	// Do not upgrade a paste decision if the board cannot be snapshotted.
	if candidate.pasteText && !candidate.unicodeText {
		markDirectPasteOnly(&candidate, "control_changed")
	}
	keep = true
	return candidate, nil
}
