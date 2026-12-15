//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	axErrorInvalidUIElement = -25202
	relayAXTimeout          = 100 * time.Millisecond
	maxRelayUTF16           = 16 * 1024
)

type axRelayEditor struct {
	markedTextField
	window       uintptr
	processStart float64
}

func captureRelayEditor(pinnedPID int32) (relayEditor, bool) {
	editor, safe, _, _ := captureRelayEditorDetailed(pinnedPID, false)
	return editor, safe
}

func captureRelayEditorDetailed(pinnedPID int32, prepare bool) (relayEditor, bool, string, error) {
	api, err := loadNativeAPI()
	if err != nil {
		return nil, false, "read_failed", err
	}
	if api.isProcessTrusted() == 0 {
		return nil, false, "permission", ErrPermissionDenied
	}
	if secureEventInputEnabled(api) {
		return nil, false, "protected_input", ErrSecureInput
	}
	pid, err := frontmostProcessID()
	if err != nil {
		return nil, false, "no_focus", err
	}
	if pinnedPID != 0 && pinnedPID != pid {
		return nil, false, "target_changed", ErrTargetChanged
	}
	element, owner, err := focusedElementWithTimeout(api, pid, relayAXTimeout)
	var prepareErr error
	if prepare && pinnedPID != 0 && (errors.Is(err, ErrNoFocusedElement) ||
		(err == nil && focusIsContainer(api, element))) && rendererSwitchForProcess(pid) != "" {
		next, nextOwner, nextErr := prepareRendererForFrontmostWindow(context.Background(), api, pinnedPID, false)
		prepareErr = nextErr
		if nextErr == nil {
			if element != 0 {
				api.cfRelease(element)
			}
			element, owner, err = next, nextOwner, nil
		}
	}
	if err != nil {
		return nil, false, relayCaptureBlock(err), errors.Join(err, prepareErr)
	}
	field := &axRelayEditor{markedTextField: markedTextField{
		api: api, element: element, pid: owner, frontmostPID: frontmostProcessID,
	}}
	failure := func(err error) (relayEditor, bool, string, error) {
		field.close()
		return nil, false, relayCaptureBlock(err), errors.Join(err, prepareErr)
	}
	if owner != pid {
		return failure(ErrTargetChanged)
	}
	if err := setElementAXTimeout(api, element, relayAXTimeout); err != nil {
		return failure(err)
	}
	if err := api.secureState(element); err != nil {
		return failure(err)
	}
	textRole, err := editorRole(api, element)
	if err != nil {
		return failure(err)
	}
	editable, err := api.editableAttribute(element)
	if err != nil {
		return failure(err)
	}
	if !textRole && !editable {
		return failure(errContainerOnly)
	}
	safe := markedTextCapabilityElementStatus(api, element) == MarkedTextWatchActive
	if !safe {
		if err := validatePasteElement(api, element); err != nil {
			return failure(err)
		}
	}
	field.window, err = pasteFocusedWindow(api, pid, element, relayAXTimeout)
	if err != nil {
		return failure(err)
	}
	field.processStart = runningApplicationStart(pid)
	if field.processStart == 0 || !field.stillFocused() {
		return failure(ErrTargetChanged)
	}
	field.rangeAttribute, err = api.makeString("AXTextInputMarkedRange")
	if err != nil {
		return failure(err)
	}
	field.stringAttribute, err = api.makeString("AXStringForRange")
	if err != nil {
		return failure(err)
	}
	return field, safe, "editable", prepareErr
}

func relayCaptureBlock(err error) string {
	switch {
	case errors.Is(err, errContainerOnly):
		return "container_only"
	case errors.Is(err, ErrNotEditable), errors.Is(err, ErrUnsupportedTarget):
		return "explicit_deny"
	case errors.Is(err, ErrNoFocusedElement):
		return "no_focus"
	case errors.Is(err, ErrSecureInput), errors.Is(err, ErrTargetChanged), errors.Is(err, ErrPermissionDenied):
		return deliveryBlock(err)
	default:
		return "read_failed"
	}
}

func (e *axRelayEditor) invalidated(readErr error) bool {
	var ax *axCallError
	if !errors.As(readErr, &ax) || ax.code != axErrorInvalidUIElement {
		return false
	}
	// A secure-state read also queries ancestors. Verify the field itself
	// is gone before retiring its reference.
	role, err := e.api.optionalAttribute(e.element, "AXRole")
	if role != 0 {
		e.api.cfRelease(role)
	}
	return errors.As(err, &ax) && ax.code == axErrorInvalidUIElement
}

func (e *axRelayEditor) close() {
	if e.window != 0 {
		e.api.cfRelease(e.window)
	}
	e.markedTextField.close()
}

func (e *axRelayEditor) sameProcess(other relayEditor) bool {
	next, ok := other.(*axRelayEditor)
	return ok && e.pid == next.pid && e.processStart == next.processStart
}

func (e *axRelayEditor) sameWindow(other relayEditor) bool {
	next, ok := other.(*axRelayEditor)
	return ok && e.sameProcess(next) && e.window != 0 && next.window != 0 && e.api.cfEqual(e.window, next.window) != 0
}

func (e *axRelayEditor) same(other relayEditor) bool {
	next, ok := other.(*axRelayEditor)
	return ok && e.sameWindow(next) && e.api.cfEqual(e.element, next.element) != 0
}

func (e *axRelayEditor) inputCounters() (uint32, uint32) {
	const hidSystem = 1
	const keyDown, keyUp = 10, 11
	const leftDown, rightDown, otherDown = 1, 3, 25
	return e.api.eventCounter(hidSystem, keyDown) + e.api.eventCounter(hidSystem, keyUp),
		e.api.eventCounter(hidSystem, leftDown) + e.api.eventCounter(hidSystem, rightDown) + e.api.eventCounter(hidSystem, otherDown)
}

func (e *axRelayEditor) userKeyHeld() bool {
	const hidSystem = 1
	for code := uint16(0); code < 128; code++ {
		switch code {
		case 54, 55, 56, 57, 58, 59, 60, 61, 62, 63: // modifiers
			continue
		}
		if e.api.eventKeyState(hidSystem, code) {
			return true
		}
	}
	return false
}

func (e *axRelayEditor) safe() error {
	if secureEventInputEnabled(e.api) {
		return ErrSecureInput
	}
	var pid int32
	if code := e.api.getPID(e.element, &pid); code == axErrorInvalidUIElement {
		return &axCallError{code: code, cause: ErrTargetChanged}
	} else if code != axErrorSuccess || pid != e.pid {
		return ErrTargetChanged
	}
	if e.processStart != 0 && runningApplicationStart(e.pid) != e.processStart {
		return ErrTargetChanged
	}
	return e.api.secureState(e.element)
}

func (e *axRelayEditor) selection() (nativeRange, error) {
	value, err := selectedRange(e.api, e.element)
	if err != nil {
		return nativeRange{}, err
	}
	defer e.api.cfRelease(value)
	pos, ok := readNativeRange(e.api, value)
	if !ok || pos.location < 0 || pos.length < 0 || pos.location > maxRelayUTF16 || pos.length > maxRelayUTF16 {
		return nativeRange{}, ErrInvalidTarget
	}
	return pos, nil
}

func (e *axRelayEditor) relayMarkedRange() (nativeRange, error) {
	marked, err := e.markedRange()
	if errors.Is(err, errMarkedRangeUnsupported) {
		return nativeRange{}, nil
	}
	return marked, err
}

func (e *axRelayEditor) read() (relayDocument, error) {
	if err := e.safe(); err != nil {
		return relayDocument{}, err
	}
	marked, err := e.relayMarkedRange()
	if err != nil {
		return relayDocument{}, err
	}
	if marked.length != 0 {
		text, err := e.readMarkedRangeText(marked)
		if err != nil && !errors.Is(err, errMarkedTextUnsupported) {
			return relayDocument{}, err
		}
		again, err := e.relayMarkedRange()
		if err != nil || marked != again || e.safe() != nil {
			return relayDocument{}, ErrTargetChanged
		}
		// Caption display can use the bounded tail. Commit attribution uses
		// only a complete marked span with the original selection's anchor.
		return relayDocument{marked: text, composing: true, start: int(min(marked.location, maxRelayUTF16+1)), length: int(min(marked.length, 257))}, nil
	}
	pos, err := e.selection()
	if err != nil {
		// A paste-only leaf can be positively identified while withholding
		// its selection. This is never evidence of an unchanged source.
		if errors.Is(err, ErrNotEditable) && e.stillFocused() && validatePasteElement(e.api, e.element) == nil {
			return relayDocument{unreadableValue: true, unreadableSelection: true}, nil
		}
		return relayDocument{}, err
	}
	text, valueErr := e.value()
	unreadable := errors.Is(valueErr, ErrUnsupportedTarget)
	if valueErr != nil && !unreadable {
		return relayDocument{}, valueErr
	}
	selected, err := e.selection()
	again, markedErr := e.relayMarkedRange()
	if err != nil || selected != pos || markedErr != nil || again.length != 0 || e.safe() != nil {
		return relayDocument{}, ErrTargetChanged
	}
	return relayDocument{value: text, start: int(pos.location), length: int(pos.length), unreadableValue: unreadable}, nil
}

func (e *axRelayEditor) verifyDraft(anchor int, text string) bool {
	n := int64(len(utf16.Encode([]rune(text))))
	if anchor < 0 || n <= 0 || n > 256 || e.safe() != nil {
		return false
	}
	atCommit := func() bool {
		marked, err := e.markedRange()
		if err != nil || marked.length != 0 {
			return false
		}
		pos, err := e.selection()
		return err == nil && pos == (nativeRange{location: int64(anchor) + n})
	}
	if !atCommit() || e.safe() != nil {
		return false
	}
	actual, err := e.readMarkedRangeText(nativeRange{location: int64(anchor), length: n})
	return err == nil && actual == text && e.safe() == nil && atCommit()
}

func (e *axRelayEditor) value() (string, error) {
	if err := e.safe(); err != nil {
		return "", err
	}
	value, err := e.api.optionalAttribute(e.element, "AXValue")
	if err != nil {
		return "", err
	}
	if value == 0 {
		if empty, ok := e.api.fieldIsEmpty(e.element); ok && empty {
			return "", nil
		}
		return "", ErrUnsupportedTarget
	}
	defer e.api.cfRelease(value)
	if e.api.cfGetTypeID(value) != e.api.cfStringGetTypeID() {
		return "", ErrUnsupportedTarget
	}
	length := e.api.cfStringGetLength(value)
	if length < 0 || length > maxRelayUTF16 {
		return "", ErrUnsupportedTarget
	}
	units := make([]uint16, length)
	if length != 0 {
		e.api.cfStringGetCharacters(value, nativeRange{length: length}, &units[0])
	}
	return string(utf16.Decode(units)), nil
}

func (e *axRelayEditor) remove(before, after relayDocument, text string, destination relayEditor, expected relayDocument) bool {
	dest, ok := destination.(*axRelayEditor)
	added := utf16.Encode([]rune(text))
	if !ok || e.safe() != nil || after.composing || before.unreadableValue || after.unreadableValue ||
		!relayReplacementValueMatches(before, after, added) ||
		validateEditableElement(e.api, e.element) != nil {
		return false
	}
	// Keep this to the same native selected-text transport used for standard
	// fields. Marker ranges and event-based transports cannot delete off focus.
	marker, unicodeText, err := textCapability(e.api, e.element)
	if marker != 0 {
		e.api.cfRelease(marker)
	}
	if err != nil || marker != 0 || unicodeText {
		return false
	}
	rangeAttr, err := e.api.makeString("AXSelectedTextRange")
	if err != nil {
		return false
	}
	defer e.api.cfRelease(rangeAttr)
	textAttr, err := e.api.makeString("AXSelectedText")
	if err != nil {
		return false
	}
	defer e.api.cfRelease(textAttr)
	empty, err := e.api.makeString("")
	if err != nil {
		return false
	}
	defer e.api.cfRelease(empty)
	var writable uint8
	if e.api.isAttributeSettable(e.element, rangeAttr, &writable) != axErrorSuccess || writable == 0 {
		return false
	}
	span := nativeRange{location: int64(before.start), length: int64(len(added))}
	selected := e.api.axValueCreate(axValueCFRange, unsafe.Pointer(&span))
	if selected == 0 {
		return false
	}
	defer e.api.cfRelease(selected)
	selection := nativeRange{location: int64(after.start), length: int64(after.length)}
	restore := e.api.axValueCreate(axValueCFRange, unsafe.Pointer(&selection))
	if restore == 0 {
		return false
	}
	defer e.api.cfRelease(restore)
	if !dest.matchesFocused(expected) || !e.matches(after) || e.safe() != nil ||
		e.api.setAttributeValue(e.element, rangeAttr, selected) != axErrorSuccess {
		return false
	}
	guard := after
	guard.start, guard.length = int(span.location), int(span.length)
	// Recheck the entire document and exact selection after selecting the
	// span. A rejected or ambiguous deletion never triggers a second write.
	if !dest.matchesFocused(expected) || !e.matches(guard) || e.safe() != nil ||
		e.api.setAttributeValue(e.element, textAttr, empty) != axErrorSuccess {
		if e.matches(guard) {
			e.api.setAttributeValue(e.element, rangeAttr, restore)
		}
		return false
	}
	remaining, err := e.read()
	return err == nil && !remaining.composing && remaining.value == before.value
}

func (e *axRelayEditor) matches(expected relayDocument) bool {
	current, err := e.read()
	return err == nil && current == expected
}

func (e *axRelayEditor) matchesFocused(expected relayDocument) bool {
	return e.stillFocused() && e.matches(expected)
}

func (e *axRelayEditor) stillFocused() bool {
	if e.focusStatus() != MarkedTextWatchActive {
		return false
	}
	window, err := pasteFocusedWindow(e.api, e.pid, e.element, relayAXTimeout)
	if err != nil {
		return false
	}
	defer e.api.cfRelease(window)
	return e.api.cfEqual(window, e.window) != 0
}

func (e *axRelayEditor) insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (bool, bool) {
	status, clipboard, _ := e.deliver(expected, text, keep, pasteAllowed, false)
	return status == DeliveryConfirmedInserted, clipboard
}

func (e *axRelayEditor) deliver(expected relayDocument, text string, keep bool, guard func() bool, owned bool) (DeliveryStatus, bool, error) {
	target, err := captureFinalDictationTarget(captureRequest{ownedText: owned})
	if err != nil {
		return DeliveryBlockedBeforeSend, false, err
	}
	defer target.Close()
	state := target.target.snapshot
	if state.processID != e.pid || state.processStart != e.processStart ||
		e.api.cfEqual(state.window, e.window) == 0 || e.api.cfEqual(state.element, e.element) == 0 ||
		!e.matchesFocused(expected) || !guard() {
		return DeliveryBlockedBeforeSend, false, ErrTargetChanged
	}
	clipboard, err := target.target.insertFinalGuarded(text, keep, guard)
	return DictationDeliveryStatus(err), clipboard, err
}
