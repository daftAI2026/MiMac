//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"math"
	"time"
	"unicode/utf16"
	"unsafe"
)

var errMarkedTextUnsupported = errors.New("textoutput: native marked text query unsupported")

// WatchMarkedText observes only the composition that begins in the original
// field. The input method owns editing and commit. A slow AX server cannot
// block audio startup. Cancel the context to retire this session's observer.
func WatchMarkedText(ctx context.Context, onDraft func(string)) {
	WatchMarkedTextWithStatus(ctx, onDraft, nil)
}

// WatchMarkedTextWithStatus reports fixed status codes for the same observer.
// Startup status may be reported on the caller; later status comes from the
// observer goroutine. Keep the callback quick and free of UI work.
func WatchMarkedTextWithStatus(ctx context.Context, onDraft func(string), onStatus func(MarkedTextWatchStatus)) {
	watchCurrentComposition(ctx, onDraft, onStatus, nil, nil)
}

// WatchDictationCommit observes one opt-in session. A verified editor commit is a copy
// for history only. The input method remains the sole writer.
func WatchDictationCommit(ctx context.Context, released func() bool, draft, committed func(string)) {
	watchCurrentComposition(ctx, draft, nil, released, committed)
}

func watchCurrentComposition(ctx context.Context, onDraft func(string), onStatus func(MarkedTextWatchStatus), released func() bool, committed func(string)) {
	if ctx == nil || ctx.Err() != nil || onDraft == nil {
		return
	}
	report := func(status MarkedTextWatchStatus) {
		if onStatus != nil && status != MarkedTextWatchNone {
			onStatus(status)
		}
	}
	api, err := loadNativeAPI()
	if err != nil {
		report(MarkedTextWatchUnavailable)
		return
	}
	if api.isProcessTrusted() == 0 {
		report(MarkedTextWatchUnavailable)
		return
	}
	if secureEventInputEnabled(api) {
		report(MarkedTextWatchSecure)
		return
	}
	pid, err := frontmostProcessID()
	if err != nil {
		report(MarkedTextWatchUnavailable)
		return
	}
	go watchMarkedField(ctx, api, pid, onDraft, onStatus, released, committed)
}

func watchMarkedField(ctx context.Context, api *nativeAPI, pid int32, onDraft func(string), onStatus func(MarkedTextWatchStatus), released func() bool, committed func(string)) {
	report := func(status MarkedTextWatchStatus) {
		if onStatus != nil && status != MarkedTextWatchNone && ctx.Err() == nil {
			onStatus(status)
		}
	}
	if ctx.Err() != nil {
		return
	}
	field, status := captureMarkedTextField(api, pid, frontmostProcessID)
	if status != MarkedTextWatchNone {
		report(status)
		return
	}
	defer field.close()
	// Ignore a pre-existing composition. Only a subsequent clean press can
	// attribute a new marked range to this tool and this editor.
	initial, err := field.markedRange()
	if err != nil {
		report(markedTextWatchStatusForError(field.errorWithFocus(err)))
		return
	}
	if initial.length > 0 {
		report(MarkedTextWatchExistingComposition)
		return
	}
	report(MarkedTextWatchActive)
	followMarkedComposition(ctx, field, onDraft, report, released, committed)
}

func followMarkedComposition(ctx context.Context, field markedTextField, onDraft func(string), report func(MarkedTextWatchStatus), released func() bool, committed func(string)) {
	last := ""
	lastComplete := false
	// A new composition first seen after release cannot be attributed to
	// this press. Only a draft already observed while held may finish.
	releasedWithoutDraft := func() bool { return last == "" && released != nil && released() }
	defer func() {
		if last != "" && ctx.Err() == nil {
			onDraft("")
		}
	}()
	timer := time.NewTicker(80 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if releasedWithoutDraft() {
				return
			}
			complete := false
			text, stable, err := field.readDraft(&complete)
			if err != nil {
				report(markedTextWatchStatusForError(err))
				return
			}
			if ctx.Err() != nil || releasedWithoutDraft() {
				return
			}
			if stable && last != text {
				if committed != nil && text == "" && last != "" && released != nil && released() {
					if lastComplete && field.confirmCommittedDraft(last) && ctx.Err() == nil {
						committed(last)
					}
					return
				}
				last = text
				onDraft(text)
			}
			if stable {
				lastComplete = complete
			}
		}
	}
}

func markedTextWatchStatusForError(err error) MarkedTextWatchStatus {
	switch {
	case err == nil:
		return MarkedTextWatchNone
	case errors.Is(err, errMarkedTextUnsupported):
		return MarkedTextWatchUnsupported
	case errors.Is(err, ErrSecureInput):
		return MarkedTextWatchSecure
	case errors.Is(err, ErrTargetChanged):
		return MarkedTextWatchFocusChanged
	case errors.Is(err, ErrNotEditable):
		return MarkedTextWatchNotEditable
	case errors.Is(err, ErrPermissionDenied):
		return MarkedTextWatchUnavailable
	default:
		return MarkedTextWatchReadError
	}
}

type markedTextField struct {
	frontmostPID                             func() (int32, error)
	api                                      *nativeAPI
	element, rangeAttribute, stringAttribute uintptr
	pid                                      int32
	anchor                                   int64
}

func captureMarkedTextField(api *nativeAPI, pid int32, frontmostPID func() (int32, error)) (markedTextField, MarkedTextWatchStatus) {
	if api == nil || pid <= 0 || frontmostPID == nil {
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	if api.isProcessTrusted == nil || api.isProcessTrusted() == 0 {
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	if secureEventInputEnabled(api) {
		return markedTextField{}, MarkedTextWatchSecure
	}
	front, err := frontmostPID()
	if err != nil || front <= 0 {
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	if front != pid {
		return markedTextField{}, MarkedTextWatchFocusChanged
	}
	element, owner, err := focusedElement(api, pid)
	if err != nil {
		return markedTextField{}, markedTextWatchStatusForError(err)
	}
	if owner != pid {
		api.cfRelease(element)
		return markedTextField{}, MarkedTextWatchFocusChanged
	}
	if api.setMessagingTimeout == nil || api.setMessagingTimeout(element, 0.25) != axErrorSuccess {
		api.cfRelease(element)
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	if err := validateMarkedTextElement(api, element); err != nil {
		api.cfRelease(element)
		return markedTextField{}, markedTextWatchStatusForError(err)
	}
	selection, err := selectedRange(api, element)
	if err != nil {
		api.cfRelease(element)
		return markedTextField{}, markedTextWatchStatusForError(err)
	}
	anchor, ok := readNativeRange(api, selection)
	api.cfRelease(selection)
	if !ok || anchor.location < 0 {
		api.cfRelease(element)
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	rangeAttribute, err := api.makeString("AXTextInputMarkedRange")
	if err != nil {
		api.cfRelease(element)
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	stringAttribute, err := api.makeString("AXStringForRange")
	if err != nil {
		api.cfRelease(rangeAttribute)
		api.cfRelease(element)
		return markedTextField{}, MarkedTextWatchUnavailable
	}
	field := markedTextField{
		api: api, frontmostPID: frontmostPID, element: element, pid: pid,
		anchor: anchor.location, rangeAttribute: rangeAttribute, stringAttribute: stringAttribute,
	}
	if status := field.focusStatus(); status != MarkedTextWatchActive {
		field.close()
		return markedTextField{}, status
	}
	return field, MarkedTextWatchNone
}

func (f *markedTextField) close() {
	if f == nil || f.api == nil {
		return
	}
	for _, value := range []uintptr{f.stringAttribute, f.rangeAttribute, f.element} {
		if value != 0 {
			f.api.cfRelease(value)
		}
	}
	f.stringAttribute, f.rangeAttribute, f.element = 0, 0, 0
}

func readNativeRange(api *nativeAPI, value uintptr) (nativeRange, bool) {
	var r nativeRange
	if value == 0 || api.cfGetTypeID(value) != api.axValueGetTypeID() || api.axValueGetType(value) != axValueCFRange {
		return r, false
	}
	ok := api.axValueGetValue(value, axValueCFRange, unsafe.Pointer(&r)) != 0
	return r, ok
}

func (f markedTextField) markedRange() (nativeRange, error) {
	var value uintptr
	code := f.api.copyAttributeValue(f.element, f.rangeAttribute, &value)
	if value != 0 {
		defer f.api.cfRelease(value)
	}
	if code == axErrorNoValue {
		return nativeRange{}, nil
	}
	if code != axErrorSuccess {
		if code == axErrorAttrUnsupported || code == axErrorNotImplemented {
			return nativeRange{}, errMarkedTextUnsupported
		}
		return nativeRange{}, nativeAXError("read marked range", code)
	}
	r, ok := readNativeRange(f.api, value)
	if !ok || r.length < 0 || (r.length > 0 && (r.location < 0 || r.location > math.MaxInt64-r.length)) {
		return nativeRange{}, ErrInvalidTarget
	}
	return r, nil
}

func (f markedTextField) focusStatus() MarkedTextWatchStatus {
	if f.api == nil || f.element == 0 || f.frontmostPID == nil || f.pid <= 0 {
		return MarkedTextWatchUnavailable
	}
	front, err := f.frontmostPID()
	if err != nil || front <= 0 {
		return MarkedTextWatchUnavailable
	}
	if front != f.pid {
		return MarkedTextWatchFocusChanged
	}
	if secureEventInputEnabled(f.api) {
		return MarkedTextWatchSecure
	}
	current, pid, err := focusedElement(f.api, front)
	if err != nil {
		return markedTextWatchStatusForError(err)
	}
	defer f.api.cfRelease(current)
	if pid != f.pid || f.api.cfEqual(current, f.element) == 0 {
		return MarkedTextWatchFocusChanged
	}
	if err := f.api.secureState(current); err != nil {
		return markedTextWatchStatusForError(err)
	}
	return MarkedTextWatchActive
}

// Read only the current field's bounded marked range. Selection movements
// outside the composition are not a source of caption text.
func (f markedTextField) draft() (string, bool, error) { return f.readDraft(nil) }

func (f markedTextField) readDraft(complete *bool) (string, bool, error) {
	if status := f.focusStatus(); status != MarkedTextWatchActive {
		return "", false, markedTextWatchError(status)
	}
	marked, err := f.markedRange()
	if err != nil {
		return "", false, f.errorWithFocus(err)
	}
	if marked.length > 0 && marked.location != f.anchor {
		return "", false, ErrTargetChanged
	}
	text, err := f.readMarkedRangeText(marked)
	if err != nil {
		return "", false, f.errorWithFocus(err)
	}
	after, err := f.markedRange()
	if err != nil {
		return "", false, f.errorWithFocus(err)
	}
	if status := f.focusStatus(); status != MarkedTextWatchActive {
		return "", false, markedTextWatchError(status)
	}
	if after != marked {
		return "", false, nil
	}
	if complete != nil {
		*complete = marked.length > 0 && marked.length <= 256
	}
	return text, true, nil
}

// errorWithFocus preserves a useful native query error only while the same
// editable target remains focused and non-secure. This lets callers distinguish
// an unsupported AX range from a focus or secure-input exit that raced it.
func (f markedTextField) errorWithFocus(err error) error {
	if status := f.focusStatus(); status != MarkedTextWatchActive {
		return markedTextWatchError(status)
	}
	return err
}

func (f markedTextField) readMarkedRangeText(r nativeRange) (string, error) {
	if r.length == 0 {
		return "", nil
	}
	// Only the bounded tail of the IME-provided range is needed for display.
	// Never read AXValue, the selection's contents, or text around the caret.
	window := r
	const maxUnits = 256
	if window.length > maxUnits {
		window.location += window.length - maxUnits
		window.length = maxUnits
	}
	arg := f.api.axValueCreate(axValueCFRange, unsafe.Pointer(&window))
	if arg == 0 {
		return "", ErrInvalidTarget
	}
	defer f.api.cfRelease(arg)
	var value uintptr
	code := f.api.copyParameterizedValue(f.element, f.stringAttribute, arg, &value)
	if value != 0 {
		defer f.api.cfRelease(value)
	}
	if code == axErrorAttrUnsupported || code == axErrorNotImplemented || code == axErrorParamUnsupported {
		return "", errMarkedTextUnsupported
	}
	if code != axErrorSuccess || value == 0 || f.api.cfGetTypeID(value) != f.api.cfStringGetTypeID() || f.api.cfStringGetLength(value) != window.length {
		return "", ErrInvalidTarget
	}
	var units [maxUnits]uint16
	f.api.cfStringGetCharacters(value, nativeRange{length: window.length}, &units[0])
	tail := units[:window.length]
	if window.location != r.location && len(tail) > 0 && tail[0] >= 0xDC00 && tail[0] <= 0xDFFF {
		tail = tail[1:] // The tail begins in the second half of a UTF-16 pair.
	}
	return string(utf16.Decode(tail)), nil
}

func markedTextWatchError(status MarkedTextWatchStatus) error {
	switch status {
	case MarkedTextWatchSecure:
		return ErrSecureInput
	case MarkedTextWatchFocusChanged:
		return ErrTargetChanged
	case MarkedTextWatchNotEditable:
		return ErrNotEditable
	case MarkedTextWatchUnsupported:
		return errMarkedTextUnsupported
	default:
		return ErrPermissionDenied
	}
}

// validateMarkedTextElement is read-only. Captions need the exact marked
// range on a focused editable element, not permission to change AXSelectedText.
func validateMarkedTextElement(api *nativeAPI, element uintptr) error {
	if element == 0 {
		return ErrInvalidTarget
	}
	if err := api.secureState(element); err != nil {
		return err
	}
	editable, err := api.optionalAttribute(element, "AXIsEditable")
	if err != nil {
		return err
	}
	if editable == 0 {
		return nil
	}
	defer api.cfRelease(editable)
	if api.cfGetTypeID(editable) != api.cfBooleanGetTypeID() || api.cfBooleanGetValue(editable) == 0 {
		return ErrNotEditable
	}
	return nil
}

// confirmCommittedDraft reads only the exact span previously published by the
// input method. A truncated draft, revised final, moved caret, secure field or
// change of focus has no attributable result.
func (f markedTextField) confirmCommittedDraft(last string) bool {
	n := int64(len(utf16.Encode([]rune(last))))
	if n == 0 || n > 256 || f.anchor < 0 || f.anchor > math.MaxInt64-n {
		return false
	}
	atCommit := func() bool {
		if f.focusStatus() != MarkedTextWatchActive {
			return false
		}
		marked, err := f.markedRange()
		if err != nil || marked.length != 0 {
			return false
		}
		selected, err := selectedRange(f.api, f.element)
		if err != nil {
			return false
		}
		defer f.api.cfRelease(selected)
		pos, ok := readNativeRange(f.api, selected)
		return ok && pos.length == 0 && pos.location == f.anchor+n
	}
	if !atCommit() {
		return false
	}
	span := nativeRange{location: f.anchor, length: n}
	text, err := f.readMarkedRangeText(span)
	return err == nil && text == last && atCommit()
}
