//go:build darwin

package textoutput

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

const pasteReadWindow = 100 * time.Millisecond

var finalPasteTransaction = pasteTransaction{wait: func() { time.Sleep(pasteReadWindow) }}

func (systemNative) paste(state snapshot, text string, keep bool, pasteAllowed func() bool) error {
	api, err := loadNativeAPI()
	if err != nil {
		return err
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

	source := api.eventSourceCreate(-1) // Private state independent of held keys.
	if source == 0 {
		return errors.New("textoutput: create paste event source failed")
	}
	defer api.cfRelease(source)
	var events [2]uintptr
	for i := range events {
		events[i] = api.eventCreate(source, 0x09, i == 0) // kVK_ANSI_V
		if events[i] == 0 {
			return errors.New("textoutput: create paste event failed")
		}
		defer api.cfRelease(events[i])
		api.eventSetFlags(events[i], 1<<20) // kCGEventFlagMaskCommand
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return errPasteboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	board := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	if board == 0 {
		return errPasteboardUnavailable
	}
	return finalPasteTransaction.run(board, text, keep, check, func() error {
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
		api.eventPostToPID(state.processID, events[0])
		api.eventPostToPID(state.processID, events[1])
		return nil
	})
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
		return nil, errPasteboardUnavailable
	}
	objects := objc.ID(b).Send(objc.RegisterName("pasteboardItems"))
	if objects == 0 {
		return nil, errPasteboardUnavailable
	}
	count := objc.Send[int](objects, objc.RegisterName("count"))
	items := make([]pasteboardItem, 0, count)
	for i := 0; i < count; i++ {
		object := objects.Send(objc.RegisterName("objectAtIndex:"), i)
		types := object.Send(objc.RegisterName("types"))
		typeCount := objc.Send[int](types, objc.RegisterName("count"))
		if typeCount == 0 {
			return nil, errPasteboardUnavailable
		}
		item := make(pasteboardItem, 0, typeCount)
		for j := 0; j < typeCount; j++ {
			kind := types.Send(objc.RegisterName("objectAtIndex:"), j)
			name := cstrings.NSStringToString(kind)
			data := object.Send(objc.RegisterName("dataForType:"), kind)
			if name == "" || data == 0 {
				return nil, errPasteboardUnavailable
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
		return expected, errPasteboardUnavailable
	}
	for _, item := range items {
		object := objc.ID(objc.GetClass("NSPasteboardItem")).Send(objc.RegisterName("new"))
		if object == 0 {
			return expected, errPasteboardUnavailable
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
		return expected, errPasteboardChanged
	}
	count := objc.Send[int](objc.ID(b), objc.RegisterName("clearContents"))
	if count != expected+1 || b.changeCount() != count {
		return expected, errPasteboardChanged
	}
	if len(items) == 0 {
		return count, nil
	}
	if !objc.Send[bool](objc.ID(b), objc.RegisterName("writeObjects:"), objects) {
		return count, errPasteboardUnavailable
	}
	return b.changeCount(), nil
}

func fillPasteboardItem(object objc.ID, item pasteboardItem) error {
	dataClass := objc.ID(objc.GetClass("NSData"))
	for _, flavor := range item {
		kind := pasteboardType(flavor.kind)
		data := dataClass.Send(objc.RegisterName("dataWithBytes:length:"), unsafe.SliceData(flavor.data), len(flavor.data))
		runtime.KeepAlive(flavor.data)
		if kind == 0 || data == 0 || !objc.Send[bool](object, objc.RegisterName("setData:forType:"), data, kind) {
			return errPasteboardUnavailable
		}
	}
	return nil
}

func validatePasteElement(api *nativeAPI, element uintptr) error {
	if err := api.secureState(element); err != nil {
		return err
	}
	role, err := api.requiredAttribute(element, "AXRole")
	if err != nil {
		return err
	}
	defer api.cfRelease(role)
	if api.cfGetTypeID(role) != api.cfStringGetTypeID() {
		return ErrNotEditable
	}
	textRole := api.stringEquals(role, "AXTextField") || api.stringEquals(role, "AXTextArea")
	switch {
	case textRole:
	case api.stringEquals(role, "AXWebArea"), api.stringEquals(role, "AXGroup"),
		api.stringEquals(role, "AXScrollArea"), api.stringEquals(role, "AXUnknown"):
	default:
		return ErrNotEditable
	}
	editable, err := api.editableAttribute(element)
	if err != nil {
		return err
	}
	if !textRole && !editable {
		return ErrNotEditable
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
		return ErrNotEditable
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
	var owner int32
	if api.getPID(window, &owner) != axErrorSuccess || owner != pid {
		api.cfRelease(window)
		return 0, ErrTargetChanged
	}
	reported, err := api.optionalAttribute(element, "AXWindow")
	if reported != 0 {
		defer api.cfRelease(reported)
		if api.cfEqual(reported, window) == 0 {
			err = ErrTargetChanged
		}
	}
	if err != nil {
		api.cfRelease(window)
		return 0, err
	}
	return window, nil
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
	class := objc.ID(objc.GetClass("NSRunningApplication"))
	app := class.Send(objc.RegisterName("runningApplicationWithProcessIdentifier:"), pid)
	if app == 0 || objc.Send[int](app, objc.RegisterName("activationPolicy")) != regularApplicationPolicy {
		return false
	}
	bundleID := cstrings.NSStringToString(app.Send(objc.RegisterName("bundleIdentifier")))
	return bundleID != "" && bundleID != "com.apple.finder" &&
		bundleID != "dev.mimac.app" && !strings.HasPrefix(bundleID, "dev.mimac.app.")
}

func (api *nativeAPI) stringEquals(value uintptr, name string) bool {
	str, err := api.makeString(name)
	if err != nil {
		return false
	}
	defer api.cfRelease(str)
	return api.cfEqual(value, str) != 0
}
