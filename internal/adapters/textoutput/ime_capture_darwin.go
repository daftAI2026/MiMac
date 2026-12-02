//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"time"
	"unicode/utf16"
)

// IMEDictationFocus retains the original safe input context. Delivery can
// acquire a transport only after the receiving panel has returned the keyboard.
type IMEDictationFocus struct {
	origin *Target
}

func CaptureIMEDictationFocus(pid int32) (*IMEDictationFocus, error) {
	if pid <= 0 {
		return nil, ErrNoFrontmostApp
	}
	origin, err := captureRequestWithContext(context.Background(), defaultNative(), captureRequest{
		pid: pid, axTimeout: 250 * time.Millisecond, focusOnly: true,
	})
	if err != nil {
		return nil, err
	}
	return &IMEDictationFocus{origin: origin}, nil
}

func (f *IMEDictationFocus) CheckFocus() error { return f.origin.CheckFocus() }
func (f *IMEDictationFocus) Close() error      { return f.origin.Close() }

func validateIMECaptureElement(api *nativeAPI, element uintptr) error {
	if err := api.secureState(element); err != nil {
		return err
	}
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return err
	}
	defer api.cfRelease(role)
	switch {
	case api.stringEquals(role, "AXTextField"), api.stringEquals(role, "AXTextArea"):
		return nil
	case api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXGroup"),
		api.stringEquals(role, "AXScrollArea"), api.stringEquals(role, "AXUnknown"):
		if editable, err := api.editableAttribute(element); err != nil {
			return err
		} else if editable {
			return nil
		}
	}
	return ErrNotEditable
}

func (f *IMEDictationFocus) InsertFinal(text string, keep bool) (bool, error) {
	origin := f.origin
	origin.mu.Lock()
	defer origin.mu.Unlock()
	if origin.closed || origin.submitted {
		return false, ErrNoInsertionTarget
	}
	origin.submitted = true
	saved := origin.snapshot
	if saved.selection == 0 || origin.native.checkFocus(saved) != nil {
		return false, ErrNoInsertionTarget
	}
	dest, err := captureRequestWithContext(context.Background(), origin.native, captureRequest{
		pid: saved.processID, axTimeout: saved.axTimeout, finalDelivery: true,
	})
	if err != nil {
		return false, err
	}
	defer dest.Close()
	api, err := loadNativeAPI()
	if err != nil {
		return false, err
	}
	next := dest.snapshot
	if !origin.native.sameField(saved, next) || next.selection == 0 ||
		api.cfEqual(saved.selection, next.selection) == 0 || origin.native.checkFocus(saved) != nil {
		return false, ErrTargetChanged
	}
	if !next.pasteText && !next.unicodeText {
		handled, err := dest.insertFinal(text, keep)
		if errors.Is(err, errReplacementAccepted) {
			return handled, nil
		}
		return handled, err
	}

	// Event transports acknowledge submission. Read back the exact edit
	// before treating it as delivered, and keep the one-shot result on doubt.
	raw, _ := captureRelayEditor(saved.processID)
	editor, ok := raw.(*axRelayEditor)
	if !ok {
		return false, ErrNoInsertionTarget
	}
	defer editor.close()
	if api.cfEqual(editor.element, saved.element) == 0 {
		return false, ErrTargetChanged
	}
	before, err := editor.read()
	if err != nil || before.composing || before.unreadableValue {
		return false, ErrNoInsertionTarget
	}
	stillMatches := func() bool {
		return origin.native.checkFocus(saved) == nil && editor.matchesFocused(before)
	}
	if !stillMatches() {
		return false, ErrTargetChanged
	}
	handled, err := dest.insertFinalGuarded(text, keep, stillMatches)
	if err != nil {
		return handled, err
	}
	actual, err := editor.read()
	if err != nil || !editor.stillFocused() || actual.composing || actual.unreadableValue ||
		!relayReplacementValueMatches(before, actual, utf16.Encode([]rune(text))) {
		return handled, ErrInsertionUnconfirmed
	}
	return handled, nil
}
