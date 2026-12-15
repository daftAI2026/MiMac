//go:build darwin

package textoutput

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

// Leave time for WebKit and other hosts to consume the queued paste.
const pasteReadWindow = 250 * time.Millisecond

var finalPasteTransaction = pasteTransaction{wait: func() { time.Sleep(pasteReadWindow) }}

func (systemNative) paste(state snapshot, text string, _ bool, pasteAllowed func() bool) (bool, error) {
	api, err := loadNativeAPI()
	if err != nil {
		return true, err
	}
	check := func() error {
		if pasteAllowed != nil && !pasteAllowed() {
			return ErrTargetChanged
		}
		if err := confirmSnapshot(api, state); err != nil {
			return err
		}
		if !api.preflightPostEvent() {
			return ErrPostEventPermissionDenied
		}
		if secureEventInputEnabled(api) {
			return ErrSecureInput
		}
		return nil
	}

	if state.unicodeText {
		// Marker-only editors can consume a whole text event. Choose it
		// before borrowing the clipboard, which the renderer may read late.
		err := insertUnicodeText(api, state, text, check)
		if !errors.Is(err, ErrUnsupportedText) && !errors.Is(err, ErrEventPayload) {
			return false, err
		}
		// Both failures come from event preparation, before any key was sent.
	}

	source := api.eventSourceCreate(-1) // Private state independent of held keys.
	if source == 0 {
		return true, ErrEventCreation
	}
	defer api.cfRelease(source)
	var events [2]uintptr
	for i := range events {
		events[i] = api.eventCreate(source, 0x09, i == 0) // kVK_ANSI_V
		if events[i] == 0 {
			return true, ErrEventCreation
		}
		defer api.cfRelease(events[i])
		api.eventSetFlags(events[i], 1<<20) // kCGEventFlagMaskCommand
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return true, ErrClipboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	board := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	if board == 0 {
		return true, ErrClipboardUnavailable
	}
	var before relayDocument
	var haveBefore, sent bool
	err = finalPasteTransaction.run(board, text, false, check, func() error {
		// Readback is optional. Final preflight still checks identity, window,
		// protection and any available selection before the single key pair.
		before, haveBefore = pasteReadback(api, state)
		if err := check(); err != nil {
			return err
		}
		pid, err := frontmostProcessID()
		if err != nil {
			return err
		}
		if pid != state.processID {
			return ErrTargetChanged
		}
		if secureEventInputEnabled(api) {
			return ErrSecureInput
		}
		if !board.owns(finalPasteTransaction.pending.count, finalPasteTransaction.pending.lease) {
			return ErrClipboardChanged
		}
		sent = true
		api.eventPostToPID(state.processID, events[0])
		api.eventPostToPID(state.processID, events[1])
		return nil
	})
	if !sent {
		if state.ownedText && !state.unicodeText && errors.Is(err, ErrClipboardSnapshotUnavailable) {
			// The borrow stopped before replacing the clipboard. Only a field
			// with positive editor evidence can receive a direct text event.
			// The captured window, selection and delivery guard still apply.
			if validatePasteElement(api, state.element) != nil {
				return true, err
			}
			// The caller must skip copy-on-completion for this clipboard.
			return true, insertUnicodeText(api, state, text, check)
		}
		return true, err
	}
	if haveBefore {
		after, ok := pasteReadback(api, state)
		if ok && before.value != after.value && relayReplacementValueMatches(before, after, utf16.Encode([]rune(text))) {
			return true, err
		}
	}
	return true, errors.Join(ErrSentUnverified, ErrInsertionUnconfirmed, err)
}

func pasteReadback(api *nativeAPI, state snapshot) (relayDocument, bool) {
	element, err := focusedSnapshotElement(api, state, state.axTimeout)
	if err != nil {
		return relayDocument{}, false
	}
	defer api.cfRelease(element)
	window, err := pasteFocusedWindow(api, state.processID, element, state.axTimeout)
	if err != nil {
		return relayDocument{}, false
	}
	defer api.cfRelease(window)
	if api.cfEqual(window, state.window) == 0 || api.secureState(element) != nil {
		return relayDocument{}, false
	}
	editor := axRelayEditor{markedTextField: markedTextField{api: api, element: element, pid: state.processID}}
	first, err := editor.selection()
	if err != nil {
		return relayDocument{}, false
	}
	value, err := editor.value()
	if err != nil {
		return relayDocument{}, false
	}
	last, err := editor.selection()
	if err != nil || first != last {
		return relayDocument{}, false
	}
	return relayDocument{value: value, start: int(first.location), length: int(first.length)}, true
}

type nativePasteboard objc.ID

func (b nativePasteboard) changeCount() int {
	return objc.Send[int](objc.ID(b), objc.RegisterName("changeCount"))
}

func (b nativePasteboard) readItems() ([]pasteboardItem, error) {
	// Promise metadata alone cannot reproduce the source's ability to deliver
	// a file. Reject these types before asking any provider to materialize data.
	promiseTypes := objc.ID(objc.GetClass("NSFilePromiseReceiver")).Send(objc.RegisterName("readableDraggedTypes"))
	if promiseTypes != 0 && objc.ID(b).Send(objc.RegisterName("availableTypeFromArray:"), promiseTypes) != 0 {
		return nil, ErrClipboardUnavailable
	}
	objects := objc.ID(b).Send(objc.RegisterName("pasteboardItems"))
	if objects == 0 {
		return nil, ErrClipboardUnavailable
	}
	count := objc.Send[int](objects, objc.RegisterName("count"))
	items := make([]pasteboardItem, 0, count)
	for i := 0; i < count; i++ {
		object := objects.Send(objc.RegisterName("objectAtIndex:"), i)
		types := object.Send(objc.RegisterName("types"))
		typeCount := objc.Send[int](types, objc.RegisterName("count"))
		if typeCount == 0 {
			return nil, ErrClipboardUnavailable
		}
		item := make(pasteboardItem, 0, typeCount)
		for j := 0; j < typeCount; j++ {
			kind := types.Send(objc.RegisterName("objectAtIndex:"), j)
			name := cstrings.NSStringToString(kind)
			data := object.Send(objc.RegisterName("dataForType:"), kind)
			if name == "" || data == 0 {
				return nil, ErrClipboardUnavailable
			}
			item = append(item, pasteboardFlavor{kind: name, data: bytes.Clone(pasteboardData(data))})
		}
		items = append(items, item)
	}
	return items, nil
}

func pasteboardData(data objc.ID) []byte {
	length := objc.Send[int](data, objc.RegisterName("length"))
	ptr := objc.Send[*byte](data, objc.RegisterName("bytes"))
	return unsafe.Slice(ptr, length)
}

func (b nativePasteboard) owns(count int, lease string) bool {
	if b.changeCount() != count {
		return false
	}
	key := pasteboardType(pasteLeaseType)
	value := objc.ID(b).Send(objc.RegisterName("dataForType:"), key)
	return value != 0 && string(pasteboardData(value)) == lease && b.changeCount() == count
}

func pasteboardType(name string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), name)
}

func (b nativePasteboard) replace(expected int, items []pasteboardItem) (int, error) {
	// Construct every item before changing ownership, including during restore.
	objects := objc.ID(objc.GetClass("NSMutableArray")).Send(objc.RegisterName("arrayWithCapacity:"), len(items))
	if objects == 0 {
		return expected, ErrClipboardUnavailable
	}
	for _, item := range items {
		object := objc.ID(objc.GetClass("NSPasteboardItem")).Send(objc.RegisterName("new"))
		if object == 0 {
			return expected, ErrClipboardUnavailable
		}
		err := fillPasteboardItem(object, item)
		if err == nil {
			objects.Send(objc.RegisterName("addObject:"), object)
		}
		object.Send(objc.RegisterName("release"))
		if err != nil {
			return expected, err
		}
	}
	if b.changeCount() != expected {
		return expected, ErrClipboardChanged
	}
	count := objc.Send[int](objc.ID(b), objc.RegisterName("clearContents"))
	if count != expected+1 || b.changeCount() != count {
		return expected, ErrClipboardChanged
	}
	if len(items) == 0 {
		return count, nil
	}
	if !objc.Send[bool](objc.ID(b), objc.RegisterName("writeObjects:"), objects) {
		return count, ErrClipboardUnavailable
	}
	after := b.changeCount()
	if after != count && after != count+1 {
		return expected, ErrClipboardChanged
	}
	return after, nil
}

func fillPasteboardItem(object objc.ID, item pasteboardItem) error {
	dataClass := objc.ID(objc.GetClass("NSData"))
	for _, flavor := range item {
		kind := pasteboardType(flavor.kind)
		data := dataClass.Send(objc.RegisterName("dataWithBytes:length:"), unsafe.SliceData(flavor.data), len(flavor.data))
		runtime.KeepAlive(flavor.data)
		if kind == 0 || data == 0 || !objc.Send[bool](object, objc.RegisterName("setData:forType:"), data, kind) {
			return ErrClipboardUnavailable
		}
	}
	return nil
}

// validateDeliveryFocus applies the same policy when binding and when posting.
func validateDeliveryFocus(api *nativeAPI, element uintptr, state snapshot) error {
	if state.ownedText && (state.focusOnly || state.pasteText && state.marker == 0) {
		role, err := api.requiredAttribute(element, "AXRole")
		if err != nil {
			return err
		}
		defer api.cfRelease(role)
		if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
			return ErrNotEditable
		}
		switch {
		case api.stringEquals(role, "AXWindow"), api.stringEquals(role, "AXGroup"),
			api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXUnknown"):
			if err := api.secureState(element); err != nil {
				return err
			}
			if _, err := api.editableAttribute(element); err != nil {
				return err // An explicit AXIsEditable=false still vetoes paste.
			}
			enabled, known, err := api.boolAttribute(element, "AXEnabled")
			if err != nil {
				return err
			}
			if known && !enabled {
				return ErrNotEditable
			}
			return nil
		}
	}
	switch {
	case state.focusOnly:
		return validateIMECaptureElement(api, element)
	case state.pasteText && state.marker == 0:
		return validatePasteElement(api, element)
	default:
		return validateEditableElement(api, element)
	}
}

func validatePasteElement(api *nativeAPI, element uintptr) error {
	if err := api.secureState(element); err != nil {
		return err
	}
	textRole, err := editorRole(api, element)
	if err != nil {
		return err
	}
	editable, err := api.editableAttribute(element)
	if err != nil {
		return err
	}
	enabled, known, err := api.boolAttribute(element, "AXEnabled")
	if err != nil || (known && !enabled) {
		if err != nil {
			return err
		}
		return ErrNotEditable
	}
	focused, focusKnown, err := api.boolAttribute(element, "AXFocused")
	if err != nil || !focusKnown || !focused {
		if err != nil {
			return err
		}
		return ErrNotEditable
	}
	if !textRole {
		if !editable {
			return errContainerOnly
		}
		protected, known, err := api.boolAttribute(element, "AXContainsProtectedContent")
		if err != nil {
			return err
		}
		if !known || protected {
			return ErrSecureInput
		}
	}
	settable, _, err := api.attributeWritability(element, "AXSelectedText")
	if err != nil {
		return err
	}
	if settable {
		return ErrUnsupportedTarget
	}
	settable, _, err = api.attributeWritability(element, "AXValue")
	if err != nil {
		return err
	}
	if !settable && !editable {
		// Some hosts expose their focused editable root without AXIsEditable
		// or writable setters. A selectable/readable text role alone also
		// describes read-only content, so require the host's editable root.
		root, err := api.optionalAttribute(element, "AXEditableAncestor")
		if err != nil {
			return err
		}
		if root == 0 {
			return ErrNotEditable
		}
		defer api.cfRelease(root)
		if api.cfEqual(root, element) == 0 {
			return ErrNotEditable
		}
	}
	marker, _, err := textCapability(api, element)
	if marker != 0 {
		api.cfRelease(marker)
		return ErrUnsupportedTarget
	}
	return err
}

// Capture a window for the paste route as well as the focused element. An
// application root, Finder desktop, or background app cannot own this route.
func pasteFocusedWindow(api *nativeAPI, pid int32, element uintptr, timeout time.Duration) (uintptr, error) {
	if pid <= 0 || int32(os.Getpid()) == pid || !externalPasteApplication(pid) {
		return 0, ErrNotEditable
	}
	root := api.createApplication(pid)
	if root == 0 {
		return 0, ErrNoFrontmostApp
	}
	defer api.cfRelease(root)
	if err := setElementAXTimeout(api, root, timeout); err != nil {
		return 0, err
	}
	window, err := api.requiredAttribute(root, "AXFocusedWindow")
	if err != nil {
		return 0, err
	}
	for _, node := range []uintptr{root, window} {
		protected, err := api.nodeProtection(node)
		if err != nil || protected {
			api.cfRelease(window)
			if err != nil {
				return 0, err
			}
			return 0, ErrSecureInput
		}
	}
	if api.cfGetTypeID(window) != api.axElementGetTypeID() {
		api.cfRelease(window)
		return 0, ErrInvalidTarget
	}
	role, err := api.requiredAttribute(window, "AXRole")
	if err != nil {
		api.cfRelease(window)
		return 0, err
	}
	isWindow := api.cfGetTypeID(role) == api.cfStringGetTypeID() && api.stringEquals(role, "AXWindow")
	api.cfRelease(role)
	if !isWindow {
		api.cfRelease(window)
		return 0, ErrInvalidTarget
	}
	var owner int32
	if api.getPID(window, &owner) != axErrorSuccess || owner != pid {
		api.cfRelease(window)
		return 0, ErrTargetChanged
	}
	reported, err := api.optionalAttribute(element, "AXWindow")
	if reported != 0 {
		defer api.cfRelease(reported)
		if api.cfEqual(reported, window) == 0 {
			err = ErrFocusedWindowChanged
		}
	}
	if err == nil && reported == 0 && !hasWindowAncestor(api, element, window) {
		err = ErrFocusedWindowChanged
	}
	if err != nil {
		api.cfRelease(window)
		return 0, err
	}
	return window, nil
}

func hasWindowAncestor(api *nativeAPI, element, window uintptr) bool {
	current := element
	defer func() {
		if current != element {
			api.cfRelease(current)
		}
	}()
	for depth := 0; depth < 32; depth++ {
		if api.cfEqual(current, window) != 0 {
			return true
		}
		parent, err := api.optionalAttribute(current, "AXParent")
		if err != nil || parent == 0 {
			return false
		}
		if api.cfGetTypeID(parent) != api.axElementGetTypeID() || api.cfEqual(parent, element) != 0 {
			api.cfRelease(parent)
			return false
		}
		if current != element {
			api.cfRelease(current)
		}
		current = parent
	}
	return false
}

func externalPasteApplication(pid int32) bool {
	const regularApplicationPolicy = 0 // NSApplicationActivationPolicyRegular
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return false
	}
	defer pool.Send(objc.RegisterName("drain"))
	app := runningApplication(pid)
	if app == 0 || objc.Send[int](app, objc.RegisterName("activationPolicy")) != regularApplicationPolicy {
		return false
	}
	bundleID := cstrings.NSStringToString(app.Send(objc.RegisterName("bundleIdentifier")))
	bundleID = strings.ToLower(bundleID)
	switch bundleID {
	case "", "com.apple.finder", "com.apple.dock", "com.apple.loginwindow", "com.apple.spotlight",
		"com.apple.controlcenter", "com.apple.notificationcenterui", "com.apple.windowmanager", "dev.mimac.app":
		return false
	default:
		return !strings.HasPrefix(bundleID, "dev.mimac.app.")
	}
}

func (api *nativeAPI) stringEquals(value uintptr, name string) bool {
	str, err := api.makeString(name)
	if err != nil {
		return false
	}
	defer api.cfRelease(str)
	return api.cfEqual(value, str) != 0
}
