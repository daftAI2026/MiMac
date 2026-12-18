//go:build darwin

package textoutput

import (
	"errors"
	"time"
)

// Keep the failing node private to this capture. An invalid parent cannot
// establish destruction of the concrete field that owned the original focus.
type invalidDirectNode struct {
	error
	element uintptr
}

func (e *invalidDirectNode) Unwrap() error { return e.error }

func directNodeError(element uintptr, err error) error {
	if ax, ok := err.(*axCallError); ok && ax.code == axErrorInvalidUIElement {
		return &invalidDirectNode{err, element}
	}
	return err
}

type confirmCaptureAnchor func(*nativeAPI, directFinalAnchor, time.Duration) error

// The caller owns fresh until this returns successfully. Transfer only the
// original identity and selection evidence, never a partial transport choice.
func rebuildDirectCapability(api *nativeAPI, old snapshot, fresh uintptr, cause error, confirm confirmCaptureAnchor) (snapshot, error) {
	var failed *invalidDirectNode
	if confirm == nil || old.directFinalStep != "capability" || old.directFinalSent || old.directFinalReads != 0 ||
		!errors.As(cause, &failed) || failed.element != old.element || old.directFinalRoot == 0 || old.editableRoot != 0 ||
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
	role, err := api.requiredAttribute(old.element, "AXRole")
	releaseCFReferences(api, role)
	if DeliveryDiagnostics(err).AXCode != axErrorInvalidUIElement {
		return snapshot{}, ErrFocusedElementChanged
	}
	anchor := directFinalAnchor{processID: old.processID, processStart: old.processStart, window: old.window}
	if err := confirm(api, anchor, old.axTimeout); err != nil {
		return snapshot{}, err
	}
	defer api.observeDirectMetadata()()
	if err := checkResponderWindow(api, fresh, old.window); err != nil {
		return snapshot{}, err
	}
	root, err := directFinalEditableRootReference(api, fresh, old.processID, old.axTimeout)
	if err != nil {
		return snapshot{}, err
	}
	defer releaseCFReferences(api, root)
	if root == 0 || api.cfEqual(root, old.directFinalRoot) == 0 {
		return snapshot{}, ErrFocusedElementChanged
	}
	if err := checkResponderWindow(api, root, old.window); err != nil {
		return snapshot{}, err
	}
	if _, kind, err := classifyDirectElement(api, root, "capture", true); err != nil {
		return snapshot{}, err
	} else if kind != "editor" {
		return snapshot{}, ErrFocusedElementChanged
	}
	candidate := snapshot{
		processID: old.processID, processStart: old.processStart, window: old.window, element: fresh,
		directFinal: true, verifyAX: old.verifyAX, ownedText: old.ownedText, requireEmptyField: old.requireEmptyField,
		directFinalStep: "capability", directFinalRoot: old.directFinalRoot,
		directFinalDeadline: old.directFinalDeadline, directInput: old.directInput, axTimeout: old.axTimeout,
		selection: old.selection, marker: old.marker, directFinalReads: 1, directFinalAXCode: axErrorInvalidUIElement,
	}
	if _, err := captureDirectCapability(api, &candidate); err != nil {
		return snapshot{}, err
	}
	reason, kind, err := classifyDirectElement(api, fresh, "capture", true)
	if err != nil {
		return snapshot{}, err
	}
	if old.selection != 0 {
		checked, err := pasteSelection(api, old, fresh)
		releaseCFReferences(api, checked)
		if err != nil {
			return snapshot{}, err
		}
	}
	if old.marker != 0 {
		marker, err := api.requiredAttribute(fresh, "AXSelectedTextMarkerRange")
		if err != nil {
			return snapshot{}, err
		}
		same := api.cfEqual(marker, old.marker) != 0
		api.cfRelease(marker)
		if !same {
			return snapshot{}, rejectDelivery(ErrSelectionChanged, "capture", kind, "marker_changed")
		}
	}
	if err := checkDirectFinalBudget(api); err != nil {
		return snapshot{}, err
	}
	candidate.directFinalRole, candidate.directFinalReason = kind, reason
	candidate.directPasteOnly, candidate.pasteText = true, true
	return candidate, nil
}
