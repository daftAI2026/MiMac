//go:build darwin

package textoutput

import (
	"errors"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	relayAXTimeout = 100 * time.Millisecond
	maxRelayUTF16  = 16 * 1024
)

type axRelayEditor struct {
	markedTextField
}

func captureRelayEditor(pinnedPID int32) (relayEditor, bool) {
	api, err := loadNativeAPI()
	if err != nil || api.isProcessTrusted() == 0 || secureEventInputEnabled(api) {
		return nil, false
	}
	pid, err := frontmostProcessID()
	if err != nil || (pinnedPID != 0 && pinnedPID != pid) {
		return nil, false
	}
	element, owner, err := focusedElementWithTimeout(api, pid, relayAXTimeout)
	if err != nil {
		return nil, false
	}
	field := markedTextField{api: api, element: element, pid: owner, frontmostPID: frontmostProcessID}
	if owner != pid || setElementAXTimeout(api, element, relayAXTimeout) != nil ||
		field.focusStatus() != MarkedTextWatchActive {
		field.close()
		return nil, false
	}
	safe := markedTextCapabilityElementStatus(api, element) == MarkedTextWatchActive
	if !safe && validatePasteElement(api, element) != nil {
		field.close()
		return nil, false
	}
	field.rangeAttribute, err = api.makeString("AXTextInputMarkedRange")
	if err != nil {
		field.close()
		return nil, false
	}
	field.stringAttribute, err = api.makeString("AXStringForRange")
	if err != nil {
		field.close()
		return nil, false
	}
	return &axRelayEditor{field}, safe
}

func (e *axRelayEditor) same(other relayEditor) bool {
	next, ok := other.(*axRelayEditor)
	return ok && e.pid == next.pid && e.api.cfEqual(e.element, next.element) != 0
}

func (e *axRelayEditor) safe() error {
	if secureEventInputEnabled(e.api) {
		return ErrSecureInput
	}
	var pid int32
	if code := e.api.getPID(e.element, &pid); code != axErrorSuccess || pid != e.pid {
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
	return e.focusStatus() == MarkedTextWatchActive
}

func (e *axRelayEditor) insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (bool, bool) {
	target, err := CaptureFinalDictationTarget()
	if err != nil {
		return false, false
	}
	defer target.Close()
	if target.target == nil || !target.target.native.sameField(target.target.snapshot, snapshot{processID: e.pid, element: e.element}) ||
		!e.matchesFocused(expected) || (!target.target.snapshot.pasteText && !pasteAllowed()) {
		return false, false
	}
	// Native Insert validates the field and selection again immediately before
	// making its one-shot request. Verify that the actual destination changed.
	clipboardHandled, err := target.target.insertFinalGuarded(text, keep, pasteAllowed)
	if err != nil && !errors.Is(err, errReplacementAccepted) && !errors.Is(err, ErrInsertionUnconfirmed) {
		return false, clipboardHandled
	}
	actual, err := e.read()
	delivered := err == nil && !actual.composing && !actual.unreadableValue &&
		relayReplacementValueMatches(expected, actual, utf16.Encode([]rune(text)))
	return delivered, clipboardHandled
}
