//go:build darwin

// [INPUT] Frozen editor, text marker and optional numeric selection.
// [OUTPUT] Verified marker operation and one pre-send range recheck.
// [POS] Native text-operation transport.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"errors"
	"math"
	"unicode/utf16"
	"unsafe"
)

// Select one transport before output. Marker-only browser fields can advertise
// writable AXSelectedText yet ignore its setter. They require a whole Unicode
// event instead. An incomplete advertised operation is still rejected.
func textCapability(api *nativeAPI, element uintptr) (uintptr, bool, error) {
	operation, err := hasTextOperation(api, element)
	if err != nil {
		return 0, false, err
	}
	marker, err := api.optionalAttribute(element, "AXSelectedTextMarkerRange")
	if err != nil {
		return 0, false, err
	}
	if marker != 0 {
		return marker, !operation, nil
	}
	if operation {
		return 0, false, ErrUnsupportedTarget
	}
	return 0, false, nil // verified AppKit selected-text setter
}

func hasTextOperation(api *nativeAPI, element uintptr) (bool, error) {
	var names uintptr
	code := api.copyParameterizedNames(element, &names)
	if names != 0 {
		defer api.cfRelease(names)
	}
	if code == axErrorAttrUnsupported || code == axErrorNoValue || code == axErrorNotImplemented || code == axErrorParamUnsupported {
		return false, nil
	}
	if code != axErrorSuccess {
		return false, nativeAXError("list parameterized attributes", code)
	}
	if names == 0 {
		return false, nil
	}
	if api.cfGetTypeID(names) != api.cfArrayGetTypeID() {
		return false, ErrNotEditable
	}
	attribute, err := api.makeString("AXTextOperation")
	if err != nil {
		return false, err
	}
	defer api.cfRelease(attribute)
	for i, count := int64(0), api.cfArrayGetCount(names); i < count; i++ {
		if api.cfEqual(api.cfArrayGetValueAtIndex(names, i), attribute) != 0 {
			return true, nil
		}
	}
	return false, nil
}

type nativeRange struct{ location, length int64 }

func insertTextOperation(api *nativeAPI, state *snapshot, text string, check func() error) error {
	if state == nil || check == nil {
		return ErrInvalidTarget
	}
	attribute, err := api.makeString("AXTextOperation")
	if err != nil {
		return err
	}
	defer api.cfRelease(attribute)
	parameters, err := textOperationParameters(api, state.marker, text)
	if err != nil {
		return err
	}
	defer api.cfRelease(parameters)
	var selected nativeRange
	if state.selection == 0 {
		if !directFinalMarkerOperationCanSkipRange(*state) {
			return ErrInvalidTarget
		}
	} else if api.axValueGetValue(state.selection, axValueCFRange, unsafe.Pointer(&selected)) == 0 || selected.location < 0 || selected.length < 0 {
		return ErrInvalidTarget
	}
	// ReplacePreserveCase retains a non-empty replacement selection. Prepare a
	// guarded caret collapse so the next dictation appends instead of replacing
	// the previous one. Empty selections already leave the caret at the end.
	var replacement, caret, selectionAttribute uintptr
	if state.selection != 0 && selected.length > 0 {
		length := int64(0)
		for _, r := range text {
			length += int64(utf16.RuneLen(r))
		}
		if selected.location > math.MaxInt64-length {
			return ErrInvalidTarget
		}
		replaced := nativeRange{selected.location, length}
		collapsed := nativeRange{selected.location + length, 0}
		replacement = api.axValueCreate(axValueCFRange, unsafe.Pointer(&replaced))
		if replacement == 0 {
			return ErrInvalidTarget
		}
		defer api.cfRelease(replacement)
		caret = api.axValueCreate(axValueCFRange, unsafe.Pointer(&collapsed))
		if caret == 0 {
			return ErrInvalidTarget
		}
		defer api.cfRelease(caret)
		selectionAttribute, err = api.makeString("AXSelectedTextRange")
		if err != nil {
			return err
		}
		defer api.cfRelease(selectionAttribute)
	}
	if err := check(); err != nil {
		return err
	}
	var result uintptr
	if state.directFinal {
		if err := checkDirectFinalBudget(api); err != nil {
			return err
		}
	}
	code := api.copyParameterizedValue(state.element, attribute, parameters, &result)
	if result != 0 {
		defer api.cfRelease(result)
	}
	if code != axErrorSuccess {
		cause := nativeAXError("replace selected text", code)
		if state.directFinal && !api.directDeadline.IsZero() {
			return cause
		}
		return errors.Join(ErrInsertionUnconfirmed, cause)
	}
	// An empty result means that no range was handled. Never read returned
	// strings and never retry through another path after this request.
	if result == 0 || api.cfGetTypeID(result) != api.cfArrayGetTypeID() || api.cfArrayGetCount(result) != 1 {
		return ErrInsertionUnconfirmed
	}
	if replacement != 0 {
		expected := snapshot{processID: state.processID, element: state.element, selection: replacement}
		if err := confirmSnapshot(api, expected); err != nil {
			return errors.Join(errReplacementAccepted, err)
		}
		if code := api.setAttributeValue(state.element, selectionAttribute, caret); code != axErrorSuccess {
			return errors.Join(errReplacementAccepted, nativeAXError("collapse replacement selection", code))
		}
	}
	return nil
}

func directFinalMarkerOperationCanSkipRange(state snapshot) bool {
	return state.directFinal && state.marker != 0 && !state.unicodeText
}

func textOperationParameters(api *nativeAPI, marker uintptr, text string) (uintptr, error) {
	parameters := api.cfDictionaryCreateMutable(0, 4, api.dictionaryKeyCallbacks, api.dictionaryValueCallbacks)
	if parameters == 0 {
		return 0, ErrInvalidTarget
	}
	keep := false
	defer func() {
		if !keep {
			api.cfRelease(parameters)
		}
	}()
	markers := api.cfArrayCreateMutable(0, 1, api.arrayCallbacks)
	if markers == 0 {
		return 0, ErrInvalidTarget
	}
	defer api.cfRelease(markers)
	api.cfArrayAppendValue(markers, marker)
	value, err := api.makeUTF8String(text)
	if err != nil {
		return 0, err
	}
	defer api.cfRelease(value)
	operation, err := api.makeString("TextOperationReplacePreserveCase")
	if err != nil {
		return 0, err
	}
	defer api.cfRelease(operation)
	for _, entry := range []struct {
		name  string
		value uintptr
	}{
		{"AXTextOperationType", operation},
		{"AXTextOperationMarkerRanges", markers},
		{"AXTextOperationReplacementString", value},
		{"AXTextOperationSmartReplace", api.cfBooleanFalse},
	} {
		key, err := api.makeString(entry.name)
		if err != nil {
			return 0, err
		}
		api.cfDictionarySetValue(parameters, key, entry.value)
		api.cfRelease(key)
	}
	keep = true
	return parameters, nil
}

// Confirm a change at the replacement span, accounting for UTF-16 selection
// length. Matching text already at the insertion point cannot confirm a write.
func prepareSelectedTextVerification(api *nativeAPI, state snapshot, text string, expected uintptr) (func() error, error) {
	return selectedTextVerification(api, state.selection, text, expected, func() (uintptr, error) {
		return focusedSnapshotElement(api, state, state.axTimeout)
	})
}

func selectedTextVerification(api *nativeAPI, selected uintptr, text string, expected uintptr, focus func() (uintptr, error)) (func() error, error) {
	selection, ok := readNativeRange(api, selected)
	if !ok || selection.location < 0 || selection.length < 0 {
		return nil, ErrInvalidTarget
	}
	replacement := nativeRange{location: selection.location}
	for _, r := range text {
		replacement.length += int64(utf16.RuneLen(r))
	}
	if selection.location > math.MaxInt64-max(selection.length, replacement.length) {
		return nil, ErrInvalidTarget
	}

	element, err := focus()
	if err != nil {
		return nil, err
	}
	defer api.cfRelease(element)
	if err := api.secureState(element); err != nil {
		return nil, err
	}
	before, known := api.selectedTextFieldLength(element)
	delta := replacement.length - selection.length
	validBaseline := known && before >= selection.location+selection.length && before-selection.length <= math.MaxInt64-replacement.length
	// When the length stays the same, only a changed span proves delivery.
	changedSpanPossible := false
	if delta == 0 && validBaseline {
		matches, err := api.selectedTextMatches(element, replacement, expected)
		changedSpanPossible = err == nil && !matches
	}

	return func() error {
		if !validBaseline || (delta == 0 && !changedSpanPossible) {
			return ErrInsertionUnconfirmed
		}
		element, err := focus()
		if err != nil {
			return err
		}
		defer api.cfRelease(element)
		if err := api.secureState(element); err != nil {
			return err
		}
		after, known := api.selectedTextFieldLength(element)
		if !known || after != before+delta {
			return ErrInsertionUnconfirmed
		}
		matches, err := api.selectedTextMatches(element, replacement, expected)
		if err != nil {
			return err
		}
		if !matches {
			return ErrInsertionUnconfirmed
		}
		return nil
	}, nil
}

func (api *nativeAPI) selectedTextMatches(element uintptr, replacement nativeRange, expected uintptr) (bool, error) {
	attribute, err := api.makeString("AXStringForRange")
	if err != nil {
		return false, err
	}
	defer api.cfRelease(attribute)
	span := api.axValueCreate(axValueCFRange, unsafe.Pointer(&replacement))
	if span == 0 {
		return false, ErrInvalidTarget
	}
	defer api.cfRelease(span)
	var actual uintptr
	code := api.copyParameterizedValue(element, attribute, span, &actual)
	if actual != 0 {
		defer api.cfRelease(actual)
	}
	if code != axErrorSuccess {
		return false, nativeAXError("read inserted text span", code)
	}
	if actual == 0 || api.cfGetTypeID(actual) != api.cfStringGetTypeID() {
		return false, ErrInsertionUnconfirmed
	}
	return api.cfEqual(actual, expected) != 0, nil
}

// Some editable controls expose a string value without AXNumberOfCharacters.
// Read its UTF-16 length without decoding or retaining the user's text.
func (api *nativeAPI) selectedTextFieldLength(element uintptr) (int64, bool) {
	if count, ok := api.fieldCharacterCount(element); ok {
		return count, true
	}
	value, err := api.optionalAttribute(element, "AXValue")
	if err != nil || value == 0 {
		return 0, false
	}
	defer api.cfRelease(value)
	if api.cfGetTypeID(value) != api.cfStringGetTypeID() {
		return 0, false
	}
	return api.cfStringGetLength(value), true
}

// confirmMissingMarkerRange repeats the proof, never the write. The first
// pass matched the marker but lacked the numeric range. No rebind, cached
// range substitution or second recovery is allowed on this path.
func confirmMissingMarkerRange(api *nativeAPI, s *snapshot, missing error, confirm func() error) error {
	if !canRecheckInput(api, s) || s.directFinalReads != 0 || s.directSelectionRetryUsed ||
		s.directFinalDeadline.IsZero() || s.marker == 0 || s.selection == 0 || s.directFinalRole != "editor" {
		return missing
	}
	if err := checkDirectFinalBudget(api); err != nil {
		return err
	}
	s.directSelectionRetryUsed = true
	err := confirm()
	switch {
	case err == nil:
		s.directRetryReadResult = "recovered"
		s.directSameLeaf = "yes"
	case DeliveryDiagnostics(err).Reason == "missing_selection":
		s.directRetryReadResult = "still_missing"
	case errors.Is(err, ErrSelectionChanged):
		s.directRetryReadResult = "changed"
	default:
		s.directRetryReadResult = "failed"
	}
	if live := s.directFinalLive; live != nil {
		copyPasteGapDiagnostics(live, *s)
	}
	return err
}
