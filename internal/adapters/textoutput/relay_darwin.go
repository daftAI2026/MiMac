//go:build darwin

// [INPUT] 前台字段、编辑根、应用通知与提交证据
// [OUTPUT] 中转交付和手动取回
// [POS] 中转目标的原生读写。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"
)

const relayAXTimeout = 100 * time.Millisecond

var errRelayDocumentChanging = errors.New("textoutput: marked range or selection changed during the AX snapshot")

type axRelayEditor struct {
	markedTextField
	window, editingRoot uintptr
	processStart        float64
	handoff             bool
}

type axRelayPressAnchor struct {
	api    *nativeAPI
	native directFinalAnchor
	input  relayInput
}

func captureRelayInput(api *nativeAPI) relayInput {
	if api == nil || api.eventCounter == nil {
		return relayInput{}
	}
	const hidSystem = 1
	const keyDown, keyUp = 10, 11
	const leftDown, rightDown, otherDown = 1, 3, 25
	return relayInput{
		keys:     api.eventCounter(hidSystem, keyDown) + api.eventCounter(hidSystem, keyUp),
		pointers: api.eventCounter(hidSystem, leftDown) + api.eventCounter(hidSystem, rightDown) + api.eventCounter(hidSystem, otherDown),
		known:    true,
	}
}

func (a *axRelayPressAnchor) sameProcess(editor relayEditor) bool {
	next, ok := editor.(*axRelayEditor)
	return ok && a != nil && a.native.processID > 0 && a.native.processStart != 0 &&
		next.pid == a.native.processID && next.processStart == a.native.processStart
}

func (a *axRelayPressAnchor) sameWindow(editor relayEditor) bool {
	next, ok := editor.(*axRelayEditor)
	return ok && a != nil && a.native.window != 0 && next.window != 0 &&
		a.api.cfEqual(a.native.window, next.window) != 0
}

func (a *axRelayPressAnchor) startInput() relayInput {
	if a == nil {
		return relayInput{}
	}
	return a.input
}

func (a *axRelayPressAnchor) currentInput() relayInput {
	if a == nil {
		return relayInput{}
	}
	return captureRelayInput(a.api)
}

func (a *axRelayPressAnchor) currentWindowMatches() bool {
	if a == nil || a.native.processID <= 0 || a.native.processStart == 0 || a.native.window == 0 ||
		runningApplicationStart(a.native.processID) != a.native.processStart {
		return false
	}
	current, err := captureDirectFinalAnchor(a.api, a.native.processID, relayAXTimeout)
	if err != nil {
		return false
	}
	same := current.processStart == a.native.processStart && a.api.cfEqual(current.window, a.native.window) != 0
	a.api.cfRelease(current.window)
	return same
}

func (a *axRelayPressAnchor) close() {
	if a != nil && a.native.window != 0 {
		a.api.cfRelease(a.native.window)
		a.native.window = 0
	}
}

func captureRelayPressAnchor(pid int32) relayPressAnchor {
	api, err := loadNativeAPI()
	if err != nil || api.isProcessTrusted() == 0 || secureEventInputEnabled(api) || api.eventCounter == nil {
		return nil
	}
	input := captureRelayInput(api)
	native, err := captureDirectFinalAnchor(api, pid, relayAXTimeout)
	if err != nil {
		return nil
	}
	return &axRelayPressAnchor{api: api, native: native, input: input}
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
		if prepareErr == nil {
			err = relayFocusReadError(pid, err)
		}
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
		return failure(relayFocusReadError(pid, err))
	}
	field.processStart = runningApplicationStart(pid)
	if field.processStart == 0 {
		return failure(ErrTargetChanged)
	}
	if err := field.revalidateCaptureFocus(pinnedPID == pid && !prepare); err != nil {
		return failure(err)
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

func relayFocusReadError(pid int32, err error) error {
	if errors.Is(err, ErrSecureInput) || errors.Is(err, ErrPermissionDenied) || errors.Is(err, ErrNotEditable) {
		return err
	}
	var ax *axCallError
	if errors.As(err, &ax) && ax.code == axErrorCannotComplete {
		return &relayFocusUnavailable{pid: pid, cause: err}
	}
	return err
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
	return relayInvalidElement(readErr) && e.leafGone()
}

func (e *axRelayEditor) leafGone() bool {
	role, err := e.api.optionalAttribute(e.element, "AXRole")
	if role != 0 {
		e.api.cfRelease(role)
	}
	return relayInvalidElement(err)
}

// AXEditableAncestor explicitly identifies the editing surface. Ordinary
// containers, including the window itself, never establish continuity.
func (e *axRelayEditor) captureEditingRoot() error {
	root, err := directFinalEditableRootReference(e.api, e.element, e.pid, relayAXTimeout)
	if err != nil || root == 0 {
		return err
	}
	if err = e.api.secureState(root); err != nil {
		e.api.cfRelease(root)
		return err
	}
	text, err := editorRole(e.api, root)
	if err != nil || !text {
		e.api.cfRelease(root)
		return nil
	}
	e.editingRoot = root
	return nil
}

func (e *axRelayEditor) sameEditingRoot(other relayEditor) bool {
	next, ok := other.(*axRelayEditor)
	if !ok || !e.sameWindow(next) {
		return false
	}
	if e.editingRoot == 0 && next.editingRoot == 0 {
		return e.same(next)
	}
	return e.editingRoot != 0 && next.editingRoot != 0 && e.api.cfEqual(e.editingRoot, next.editingRoot) != 0
}

func (e *axRelayEditor) close() {
	if e.editingRoot != 0 {
		e.api.cfRelease(e.editingRoot)
		e.editingRoot = 0
	}
	if e.window != 0 {
		e.api.cfRelease(e.window)
	}
	e.markedTextField.close()
}

func (e *axRelayEditor) sameProcess(other relayEditor) bool {
	next, ok := other.(*axRelayEditor)
	return ok && e.pid > 0 && e.processStart != 0 && e.pid == next.pid && e.processStart == next.processStart
}

func (e *axRelayEditor) processID() int32 { return e.pid }

// Resolve optional AX notifications once for the relay worker. Failure
// leaves the ordinary observation loop and other delivery paths unaffected.
type relayObserverAPI struct {
	axObserverCreate      func(int32, uintptr, *uintptr) int32
	axObserverAdd         func(uintptr, uintptr, uintptr, uintptr) int32
	axObserverRemove      func(uintptr, uintptr, uintptr) int32
	axObserverGetSource   func(uintptr) uintptr
	cfRunLoopGetMain      func() uintptr
	cfRunLoopAddSource    func(uintptr, uintptr, uintptr)
	cfRunLoopRemoveSource func(uintptr, uintptr, uintptr)
	cfRunLoopWakeUp       func(uintptr)
	cfRunLoopCommonModes  uintptr
}

var loadRelayObserverAPI = sync.OnceValue(func() *relayObserverAPI {
	native, err := loadNativeAPI()
	if err != nil {
		return nil
	}
	api := &relayObserverAPI{}
	for _, binding := range []struct {
		library int
		dst     any
		symbol  string
	}{
		{1, &api.axObserverCreate, "AXObserverCreate"},
		{1, &api.axObserverAdd, "AXObserverAddNotification"},
		{1, &api.axObserverRemove, "AXObserverRemoveNotification"},
		{1, &api.axObserverGetSource, "AXObserverGetRunLoopSource"},
		{0, &api.cfRunLoopGetMain, "CFRunLoopGetMain"},
		{0, &api.cfRunLoopAddSource, "CFRunLoopAddSource"},
		{0, &api.cfRunLoopRemoveSource, "CFRunLoopRemoveSource"},
		{0, &api.cfRunLoopWakeUp, "CFRunLoopWakeUp"},
	} {
		address, err := purego.Dlsym(native.frameworks[binding.library], binding.symbol)
		if err != nil || address == 0 {
			return nil
		}
		purego.RegisterFunc(binding.dst, address)
	}
	modes, err := purego.Dlsym(native.frameworks[0], "kCFRunLoopCommonModes")
	if err != nil || modes == 0 {
		return nil
	}
	native.copyNativePointer(&api.cfRunLoopCommonModes, modes, unsafe.Sizeof(api.cfRunLoopCommonModes))
	return api
})

type relayObserverSignal struct {
	changed   chan struct{}
	destroyed atomic.Bool
}

var (
	relayObserverID atomic.Uint64
	relayObservers  sync.Map // registration generation -> *relayObserverSignal
	relayCallback   = sync.OnceValue(func() uintptr { return purego.NewCallback(signalRelayObserver) })
)

// refcon contains a unique registration generation and one destruction bit.
// No native handles, AX calls or user text cross into the worker here.
func signalRelayObserver(_, _, _, refcon uintptr) {
	if value, ok := relayObservers.Load(refcon >> 1); ok {
		signal := value.(*relayObserverSignal)
		if refcon&1 != 0 {
			signal.destroyed.Store(true)
		}
		select {
		case signal.changed <- struct{}{}:
		default:
		}
	}
}

func (e *axRelayEditor) watchDraftChanges() (<-chan struct{}, func()) {
	changed, _, stop := watchRelayNotifications(e.api, loadRelayObserverAPI(), e.pid, e.element)
	return changed, stop
}

func (a *axRelayPressAnchor) watchHistoryChanges() (<-chan struct{}, func() bool, func()) {
	return watchRelayNotifications(a.api, loadRelayObserverAPI(), a.native.processID, 0)
}

func watchRelayNotifications(native *nativeAPI, api *relayObserverAPI, pid int32, element uintptr) (<-chan struct{}, func() bool, func()) {
	if api == nil || pid <= 0 {
		return nil, nil, nil
	}
	loop, mode := api.cfRunLoopGetMain(), api.cfRunLoopCommonModes
	if loop == 0 || mode == 0 {
		return nil, nil, nil
	}
	var observer uintptr
	if api.axObserverCreate(pid, relayCallback(), &observer) != axErrorSuccess || observer == 0 {
		return nil, nil, nil
	}
	source := api.axObserverGetSource(observer)
	if source == 0 {
		native.cfRelease(observer)
		return nil, nil, nil
	}
	keys := []string{"AXValueChanged", "AXSelectedTextChanged"}
	application := element == 0
	if application {
		element = native.createApplication(pid)
		if element == 0 {
			native.cfRelease(observer)
			return nil, nil, nil
		}
		keys = append(keys, "AXFocusedUIElementChanged", "AXUIElementDestroyed")
	}
	id := uintptr(relayObserverID.Add(1))
	var notifications []uintptr
	for _, key := range keys {
		name, err := native.makeString(key)
		if err != nil {
			continue
		}
		refcon := id << 1
		if key == "AXUIElementDestroyed" {
			refcon |= 1
		}
		if api.axObserverAdd(observer, element, name, refcon) == axErrorSuccess {
			notifications = append(notifications, name)
		} else {
			native.cfRelease(name)
		}
	}
	release := sync.OnceFunc(func() {
		relayObservers.Delete(id)
		if len(notifications) > 0 {
			api.cfRunLoopRemoveSource(loop, source, mode)
		}
		for _, name := range notifications {
			api.axObserverRemove(observer, element, name)
			native.cfRelease(name)
		}
		if application {
			native.cfRelease(element)
		}
		native.cfRelease(observer)
	})
	if len(notifications) == 0 {
		release()
		return nil, nil, nil
	}
	signal := &relayObserverSignal{changed: make(chan struct{}, 1)}
	relayObservers.Store(id, signal)
	api.cfRunLoopAddSource(loop, source, mode)
	api.cfRunLoopWakeUp(loop)
	return signal.changed, func() bool { return signal.destroyed.Swap(false) }, release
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
	input := captureRelayInput(e.api)
	return input.keys, input.pointers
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
	if e.api.isProcessTrusted == nil || e.api.isProcessTrusted() == 0 {
		return ErrPermissionDenied
	}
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

func (e *axRelayEditor) enableHandoff() { e.handoff = true }

func (e *axRelayEditor) read() (relayDocument, error) {
	doc, err := e.readOnce()
	var ax *axCallError
	if e.handoff && (errors.Is(err, errRelayDocumentChanging) || (errors.As(err, &ax) && ax.code == axErrorCannotComplete)) {
		// During an IME commit, selection and marked range are published
		// independently. Retry once on the same retained element, with
		// the identity and security checks repeated by readOnce.
		return e.readOnce()
	}
	return doc, err
}

func (e *axRelayEditor) readOnce() (relayDocument, error) {
	if err := e.safe(); err != nil {
		return relayDocument{}, err
	}
	marked, err := e.relayMarkedRange()
	if err != nil {
		return relayDocument{}, err
	}
	if marked.length != 0 {
		text, textErr := e.readMarkedRangeText(marked)
		again, err := e.relayMarkedRange()
		if err != nil {
			return relayDocument{}, err
		}
		if err := e.safe(); err != nil {
			return relayDocument{}, err
		}
		if marked != again {
			return relayDocument{}, errRelayDocumentChanging
		}
		if textErr != nil && !errors.Is(textErr, errMarkedTextUnsupported) {
			return relayDocument{}, textErr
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
	if err != nil {
		return relayDocument{}, err
	}
	again, err := e.relayMarkedRange()
	if err != nil {
		return relayDocument{}, err
	}
	if err := e.safe(); err != nil {
		return relayDocument{}, err
	}
	if selected != pos || again.length != 0 {
		return relayDocument{}, errRelayDocumentChanging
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
	decoded := utf16.Decode(units)
	if !slices.Equal(units, utf16.Encode(decoded)) {
		return "", ErrUnsupportedTarget
	}
	return string(decoded), nil
}

func (e *axRelayEditor) remove(before, after relayDocument, text string, destination relayEditor, expected relayDocument, input relayInput) bool {
	dest, ok := destination.(*axRelayEditor)
	added := utf16.Encode([]rune(text))
	if !ok || !e.handoff || !e.sameProcess(dest) || e.safe() != nil || after.composing || before.unreadableValue || after.unreadableValue ||
		!relayReplacementValueMatches(before, after, added) || !e.standardTextSetter() {
		return false
	}
	span := nativeRange{location: int64(before.start), length: int64(len(added))}
	selection := nativeRange{location: int64(after.start), length: int64(after.length)}
	if !e.deleteSpan(span, selection, input, func(selected nativeRange) bool {
		guard := after
		guard.start, guard.length = int(selected.location), int(selected.length)
		return e.matches(guard)
	}, func() bool { return dest.matchesFocused(expected) }) {
		return false
	}
	remaining, err := e.read()
	return err == nil && !remaining.composing && remaining.value == before.value
}

func (e *axRelayEditor) clearTrackedMark(before, marked relayDocument, destination relayEditor, expected relayDocument, input relayInput) bool {
	dest, ok := destination.(*axRelayEditor)
	if !ok || !e.handoff || !e.sameProcess(dest) || e.safe() != nil || !e.standardTextSetter() || e.userKeyHeld() {
		return false
	}
	selection, err := e.selection()
	if err != nil || selection.length != 0 {
		return false
	}
	span := nativeRange{location: int64(marked.start), length: int64(marked.length)}
	markedUnits := utf16.Encode([]rune(marked.marked))
	if !e.deleteSpan(span, selection, input, func(selected nativeRange) bool {
		currentSelection, selErr := e.selection()
		value, valErr := e.value()
		return selErr == nil && valErr == nil && currentSelection == selected &&
			e.matches(marked) &&
			relayReplacementValueMatches(before, relayDocument{value: value}, markedUnits)
	}, func() bool { return dest.matchesFocused(expected) && !e.userKeyHeld() }) {
		return false
	}
	remaining, err := e.read()
	return err == nil && !remaining.composing && remaining.value == before.value
}

func (e *axRelayEditor) standardTextSetter() bool {
	if validateEditableElement(e.api, e.element) != nil {
		return false
	}
	// Keep this to the same native selected-text transport used for standard
	// fields. Marker ranges and event-based transports cannot delete off focus.
	marker, unicodeText, err := textCapability(e.api, e.element)
	if marker != 0 {
		e.api.cfRelease(marker)
	}
	return err == nil && marker == 0 && !unicodeText
}

func (e *axRelayEditor) cleanupValid(input relayInput) bool {
	if !input.known || e.safe() != nil || e.window == 0 || e.userKeyHeld() {
		return false
	}
	window, err := e.api.requiredAttribute(e.element, "AXWindow")
	if err != nil {
		return false
	}
	defer e.api.cfRelease(window)
	return e.api.cfEqual(window, e.window) != 0 && readRelayInput(e) == input
}

func (e *axRelayEditor) deleteSpan(span, selection nativeRange, input relayInput, matches func(nativeRange) bool, destinationValid func() bool) bool {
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
	// AXSelectedText needs an empty value to delete the verified span. The
	// attribute-name constructor rejects empty strings.
	var terminator byte
	empty := e.api.cfStringCreateCString(0, &terminator, cfStringEncodingUTF8)
	if empty == 0 {
		return false
	}
	defer e.api.cfRelease(empty)
	var writable uint8
	if e.api.isAttributeSettable(e.element, rangeAttr, &writable) != axErrorSuccess || writable == 0 {
		return false
	}
	selected := e.api.axValueCreate(axValueCFRange, unsafe.Pointer(&span))
	if selected == 0 {
		return false
	}
	defer e.api.cfRelease(selected)
	restore := e.api.axValueCreate(axValueCFRange, unsafe.Pointer(&selection))
	if restore == 0 {
		return false
	}
	defer e.api.cfRelease(restore)
	if !destinationValid() || !matches(selection) || !e.cleanupValid(input) ||
		e.api.setAttributeValue(e.element, rangeAttr, selected) != axErrorSuccess {
		return false
	}
	// Recheck the entire document and exact selection after selecting the
	// span. A rejected or ambiguous deletion never triggers a second write.
	if destinationValid() && matches(span) && e.cleanupValid(input) &&
		e.api.setAttributeValue(e.element, textAttr, empty) == axErrorSuccess {
		return true
	}
	if matches(span) && e.cleanupValid(input) {
		e.api.setAttributeValue(e.element, rangeAttr, restore)
	}
	return false
}

func (e *axRelayEditor) matches(expected relayDocument) bool {
	current, err := e.read()
	return err == nil && current == expected
}

func (e *axRelayEditor) matchesFocused(expected relayDocument) bool {
	return e.stillFocused() && e.matches(expected)
}

func (e *axRelayEditor) stillFocused() bool {
	return e.checkFocus() == nil
}

func (e *axRelayEditor) revalidateCaptureFocus(pinned bool) error {
	err := e.checkFocus()
	if pinned && errors.Is(err, ErrTargetChanged) {
		// App activation can precede the final AX window and field binding.
		// The relay can observe this PID again before settling the result.
		if front, frontErr := e.frontmostPID(); frontErr == nil && front == e.pid {
			return &relayFocusUnavailable{pid: e.pid, cause: err}
		}
	}
	return relayFocusReadError(e.pid, err)
}

func (e *axRelayEditor) checkFocus() error {
	if _, _, err := e.inspectFocusedElement(false); err != nil {
		return err
	}
	window, err := pasteFocusedWindow(e.api, e.pid, e.element, relayAXTimeout)
	if err != nil {
		return err
	}
	defer e.api.cfRelease(window)
	if e.api.cfEqual(window, e.window) == 0 {
		return ErrTargetChanged
	}
	return nil
}

func (e *axRelayEditor) insert(expected relayDocument, text string, keep bool, pasteAllowed func() bool) (bool, bool) {
	status, clipboard, _ := e.deliver(expected, text, keep, pasteAllowed, false, nil)
	return status == DeliveryConfirmedInserted, clipboard
}

func (e *axRelayEditor) deliver(expected relayDocument, text string, keep bool, guard func() bool, owned bool, recovery *ClipboardGuard) (DeliveryStatus, bool, error) {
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
	clipboard, err := target.target.insertFinalWithClipboardGuard(text, keep, guard, recovery)
	return DictationDeliveryStatus(err), clipboard, err
}
