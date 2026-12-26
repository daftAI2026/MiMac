//go:build darwin

// [INPUT] Pasteboard Manager item formats and flavor flags.
// [OUTPUT] Lossless snapshots and ownership-checked restoration.
// [POS] Raw pasteboard formats that AppKit cannot represent as UTIs.
// [PROTOCOL]: Change only with a unique-pasteboard round-trip test.
package textoutput

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	pasteboardFlavorSenderOnly       uint32 = 1 << 0
	pasteboardFlavorSenderTranslated uint32 = 1 << 1
	pasteboardFlavorNotSaved         uint32 = 1 << 2
	pasteboardFlavorRequestOnly      uint32 = 1 << 3
	pasteboardFlavorSystemTranslated uint32 = 1 << 8
	pasteboardFlavorPromised         uint32 = 1 << 9
	pasteboardWritableFlavorFlags           = pasteboardFlavorSenderOnly | pasteboardFlavorSenderTranslated | pasteboardFlavorNotSaved | pasteboardFlavorRequestOnly
	pasteboardFileURLPromise                = "com.apple.pasteboard.promised-file-url"
	pasteboardFilePromiseContent            = "com.apple.pasteboard.promised-file-content-type"
)

// legacyPasteboardSnapshot keeps the original bytes and only the flags that
// PasteboardPutItemFlavor accepts. Synthetic translated formats never enter it.
type legacyPasteboardSnapshot []pasteboardItem

func legacySnapshotFromItems(items []pasteboardItem) *legacyPasteboardSnapshot {
	snapshot := legacyPasteboardSnapshot(items)
	return &snapshot
}

type legacyPasteboardAPI struct {
	create             func(uintptr, *uintptr) int32
	synchronize        func(uintptr) uint32
	getItemCount       func(uintptr, *uint64) int32
	getItemIdentifier  func(uintptr, int64, *uintptr) int32
	copyItemFlavors    func(uintptr, uintptr, *uintptr) int32
	getItemFlavorFlags func(uintptr, uintptr, uintptr, *uint32) int32
	copyItemFlavorData func(uintptr, uintptr, uintptr, *uintptr) int32
	clear              func(uintptr) int32
	putItemFlavor      func(uintptr, uintptr, uintptr, uintptr, uint32) int32

	cfRelease          func(uintptr)
	cfArrayGetCount    func(uintptr) int64
	cfArrayGetValue    func(uintptr, int64) uintptr
	cfStringCreate     func(uintptr, *byte, uint32) uintptr
	cfStringGetLength  func(uintptr) int64
	cfStringMaxUTF8    func(int64, uint32) int64
	cfStringGetCString func(uintptr, *byte, int64, uint32) uint8
	cfDataCreate       func(uintptr, *byte, int64) uintptr
	cfDataGetLength    func(uintptr) int64
	cfDataGetBytePtr   func(uintptr) unsafe.Pointer

	frameworks []uintptr
}

var legacyPasteboardRuntime struct {
	once sync.Once
	api  *legacyPasteboardAPI
	err  error
}

func loadLegacyPasteboardAPI() (*legacyPasteboardAPI, error) {
	legacyPasteboardRuntime.once.Do(func() {
		appServices, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			legacyPasteboardRuntime.err = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			_ = purego.Dlclose(appServices)
			legacyPasteboardRuntime.err = err
			return
		}
		api := &legacyPasteboardAPI{frameworks: []uintptr{appServices, cf}}
		bindings := []struct {
			lib  uintptr
			name string
			dst  any
		}{
			{appServices, "PasteboardCreate", &api.create},
			{appServices, "PasteboardSynchronize", &api.synchronize},
			{appServices, "PasteboardGetItemCount", &api.getItemCount},
			{appServices, "PasteboardGetItemIdentifier", &api.getItemIdentifier},
			{appServices, "PasteboardCopyItemFlavors", &api.copyItemFlavors},
			{appServices, "PasteboardGetItemFlavorFlags", &api.getItemFlavorFlags},
			{appServices, "PasteboardCopyItemFlavorData", &api.copyItemFlavorData},
			{appServices, "PasteboardClear", &api.clear},
			{appServices, "PasteboardPutItemFlavor", &api.putItemFlavor},
			{cf, "CFRelease", &api.cfRelease},
			{cf, "CFArrayGetCount", &api.cfArrayGetCount},
			{cf, "CFArrayGetValueAtIndex", &api.cfArrayGetValue},
			{cf, "CFStringCreateWithCString", &api.cfStringCreate},
			{cf, "CFStringGetLength", &api.cfStringGetLength},
			{cf, "CFStringGetMaximumSizeForEncoding", &api.cfStringMaxUTF8},
			{cf, "CFStringGetCString", &api.cfStringGetCString},
			{cf, "CFDataCreate", &api.cfDataCreate},
			{cf, "CFDataGetLength", &api.cfDataGetLength},
			{cf, "CFDataGetBytePtr", &api.cfDataGetBytePtr},
		}
		for _, binding := range bindings {
			address, err := purego.Dlsym(binding.lib, binding.name)
			if err != nil || address == 0 {
				_ = purego.Dlclose(cf)
				_ = purego.Dlclose(appServices)
				if err == nil {
					err = errors.New("null symbol address")
				}
				legacyPasteboardRuntime.err = fmt.Errorf("bind %s: %w", binding.name, err)
				return
			}
			purego.RegisterFunc(binding.dst, address)
		}
		legacyPasteboardRuntime.api = api
	})
	return legacyPasteboardRuntime.api, legacyPasteboardRuntime.err
}

func (a *legacyPasteboardAPI) createPasteboard(name uintptr) (uintptr, error) {
	var ref uintptr
	if status := a.create(name, &ref); status != 0 || ref == 0 {
		if ref != 0 {
			a.cfRelease(ref)
		}
		return 0, fmt.Errorf("PasteboardCreate: status %d", status)
	}
	return ref, nil
}

func (a *legacyPasteboardAPI) releasePasteboard(ref uintptr) {
	if ref != 0 {
		a.cfRelease(ref)
	}
}

func (a *legacyPasteboardAPI) clearPasteboard(ref uintptr) error {
	if status := a.clear(ref); status != 0 {
		return fmt.Errorf("PasteboardClear: status %d", status)
	}
	return nil
}

func (a *legacyPasteboardAPI) createString(value string) (uintptr, error) {
	if strings.IndexByte(value, 0) >= 0 {
		return 0, ErrClipboardUnavailable
	}
	cString := append([]byte(value), 0)
	ref := a.cfStringCreate(0, &cString[0], cfStringEncodingUTF8)
	runtime.KeepAlive(cString)
	if ref == 0 {
		return 0, ErrClipboardUnavailable
	}
	return ref, nil
}

func (a *legacyPasteboardAPI) stringValue(ref uintptr) (string, error) {
	length := a.cfStringGetLength(ref)
	if length < 0 {
		return "", ErrClipboardUnavailable
	}
	capacity := a.cfStringMaxUTF8(length, cfStringEncodingUTF8)
	if capacity < 0 || capacity > 16<<20 {
		return "", ErrClipboardUnavailable
	}
	buffer := make([]byte, int(capacity)+1)
	if a.cfStringGetCString(ref, &buffer[0], int64(len(buffer)), cfStringEncodingUTF8) == 0 {
		return "", ErrClipboardUnavailable
	}
	end := bytes.IndexByte(buffer, 0)
	if end < 0 {
		return "", ErrClipboardUnavailable
	}
	for _, trailing := range buffer[end+1:] {
		if trailing != 0 {
			return "", ErrClipboardUnavailable
		}
	}
	return string(buffer[:end]), nil
}

func (a *legacyPasteboardAPI) createData(data []byte) (uintptr, error) {
	var ptr *byte
	if len(data) != 0 {
		ptr = unsafe.SliceData(data)
	}
	ref := a.cfDataCreate(0, ptr, int64(len(data)))
	runtime.KeepAlive(data)
	if ref == 0 {
		return 0, ErrClipboardUnavailable
	}
	return ref, nil
}

func needsLegacyPasteboard(typeName string) bool {
	if typeName == "" {
		return true
	}
	for _, r := range typeName {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-') {
			return true
		}
	}
	return strings.HasPrefix(typeName, ".") || strings.HasSuffix(typeName, ".") || strings.Contains(typeName, "..")
}

func isLegacyFilePromise(typeName string) bool {
	return typeName == pasteboardFileURLPromise || typeName == pasteboardFilePromiseContent
}

func nativePasteboardRef(api *legacyPasteboardAPI, board nativePasteboard) (uintptr, error) {
	if board == 0 {
		return 0, ErrClipboardUnavailable
	}
	name := objc.Send[uintptr](objc.ID(board), objc.RegisterName("name"))
	if name == 0 {
		return 0, ErrClipboardUnavailable
	}
	return api.createPasteboard(name)
}

type legacyFlavorMeta struct {
	kind  string
	flags uint32
}

// readLegacyPasteboard asks for every flavor's flags before it requests any
// flavor data. This keeps synthetic translations from displacing raw formats.
func readLegacyPasteboard(board nativePasteboard) (*legacyPasteboardSnapshot, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return nil, ErrClipboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	api, err := loadLegacyPasteboardAPI()
	if err != nil {
		return nil, err
	}
	ref, err := nativePasteboardRef(api, board)
	if err != nil {
		return nil, err
	}
	defer api.releasePasteboard(ref)
	api.synchronize(ref)
	startCount := board.changeCount()
	var itemCount uint64
	if status := api.getItemCount(ref, &itemCount); status != 0 || itemCount == 0 || itemCount > 4096 {
		return nil, fmt.Errorf("PasteboardGetItemCount: status %d count %d", status, itemCount)
	}

	itemIDs := make([]uintptr, int(itemCount))
	metadata := make([][]legacyFlavorMeta, int(itemCount))
	for i := range itemIDs {
		if status := api.getItemIdentifier(ref, int64(i+1), &itemIDs[i]); status != 0 || itemIDs[i] == 0 {
			return nil, fmt.Errorf("PasteboardGetItemIdentifier(%d): status %d", i+1, status)
		}
		var flavorArray uintptr
		if status := api.copyItemFlavors(ref, itemIDs[i], &flavorArray); status != 0 || flavorArray == 0 {
			if flavorArray != 0 {
				api.cfRelease(flavorArray)
			}
			return nil, fmt.Errorf("PasteboardCopyItemFlavors(%d): status %d", i+1, status)
		}
		count := api.cfArrayGetCount(flavorArray)
		if count <= 0 || count > 16384 {
			api.cfRelease(flavorArray)
			return nil, fmt.Errorf("pasteboard flavor count %d: %w", count, ErrClipboardUnavailable)
		}
		metadata[i] = make([]legacyFlavorMeta, int(count))
		for j := int64(0); j < count; j++ {
			typeRef := api.cfArrayGetValue(flavorArray, j)
			if typeRef == 0 {
				api.cfRelease(flavorArray)
				return nil, ErrClipboardUnavailable
			}
			kind, nameErr := api.stringValue(typeRef)
			if nameErr != nil || kind == "" {
				api.cfRelease(flavorArray)
				return nil, errors.Join(ErrClipboardUnavailable, nameErr)
			}
			var flags uint32
			if status := api.getItemFlavorFlags(ref, itemIDs[i], typeRef, &flags); status != 0 {
				api.cfRelease(flavorArray)
				return nil, fmt.Errorf("PasteboardGetItemFlavorFlags: status %d", status)
			}
			metadata[i][j] = legacyFlavorMeta{kind: kind, flags: flags}
		}
		api.cfRelease(flavorArray)
	}

	for _, item := range metadata {
		for _, flavor := range item {
			if flavor.flags&pasteboardFlavorSystemTranslated != 0 {
				continue
			}
			if flavor.flags&pasteboardFlavorPromised != 0 || isLegacyFilePromise(flavor.kind) {
				return nil, fmt.Errorf("pasteboard promise is not restorable: %w", ErrClipboardUnavailable)
			}
			if flavor.flags&^pasteboardWritableFlavorFlags != 0 {
				return nil, fmt.Errorf("pasteboard flags %#x are not restorable: %w", flavor.flags, ErrClipboardUnavailable)
			}
		}
	}

	snapshot := make(legacyPasteboardSnapshot, int(itemCount))
	for i, item := range metadata {
		for _, flavor := range item {
			if flavor.flags&pasteboardFlavorSystemTranslated != 0 {
				continue
			}
			typeRef, err := api.createString(flavor.kind)
			if err != nil {
				return nil, err
			}
			var dataRef uintptr
			status := api.copyItemFlavorData(ref, itemIDs[i], typeRef, &dataRef)
			api.cfRelease(typeRef)
			if status != 0 || dataRef == 0 {
				if dataRef != 0 {
					api.cfRelease(dataRef)
				}
				return nil, fmt.Errorf("PasteboardCopyItemFlavorData: status %d", status)
			}
			data, dataErr := legacyPasteboardBytesWithAPI(api, dataRef)
			api.cfRelease(dataRef)
			if dataErr != nil {
				return nil, dataErr
			}
			snapshot[i] = append(snapshot[i], pasteboardFlavor{kind: flavor.kind, data: data, nativeFlags: flavor.flags & pasteboardWritableFlavorFlags})
		}
		if len(snapshot[i]) == 0 {
			return nil, fmt.Errorf("pasteboard item %d has no raw flavors: %w", i, ErrClipboardUnavailable)
		}
	}
	if api.synchronize(ref)&1 != 0 || board.changeCount() != startCount {
		return nil, ErrClipboardChanged
	}
	return &snapshot, nil
}

func legacyPasteboardBytesWithAPI(api *legacyPasteboardAPI, dataRef uintptr) ([]byte, error) {
	length := api.cfDataGetLength(dataRef)
	if length < 0 || length > 1<<31 {
		return nil, ErrClipboardUnavailable
	}
	if length == 0 {
		return []byte{}, nil
	}
	ptr := api.cfDataGetBytePtr(dataRef)
	if ptr == nil {
		return nil, ErrClipboardUnavailable
	}
	return bytes.Clone(unsafe.Slice((*byte)(ptr), int(length))), nil
}

type preparedLegacyFlavor struct {
	kind, data uintptr
	flags      uint32
}

func prepareLegacyPasteboardSnapshot(api *legacyPasteboardAPI, snapshot *legacyPasteboardSnapshot) ([][]preparedLegacyFlavor, func(), error) {
	if snapshot == nil {
		return nil, func() {}, ErrClipboardUnavailable
	}
	prepared := make([][]preparedLegacyFlavor, len(*snapshot))
	var refs []uintptr
	cleanup := func() {
		for _, ref := range refs {
			api.cfRelease(ref)
		}
	}
	for i, item := range *snapshot {
		if len(item) == 0 {
			cleanup()
			return nil, func() {}, ErrClipboardUnavailable
		}
		prepared[i] = make([]preparedLegacyFlavor, len(item))
		for j, flavor := range item {
			if flavor.kind == "" || flavor.nativeFlags&^pasteboardWritableFlavorFlags != 0 || isLegacyFilePromise(flavor.kind) {
				cleanup()
				return nil, func() {}, ErrClipboardUnavailable
			}
			kindRef, err := api.createString(flavor.kind)
			if err != nil {
				cleanup()
				return nil, func() {}, err
			}
			dataRef, err := api.createData(flavor.data)
			if err != nil {
				api.cfRelease(kindRef)
				cleanup()
				return nil, func() {}, err
			}
			refs = append(refs, kindRef, dataRef)
			prepared[i][j] = preparedLegacyFlavor{kind: kindRef, data: dataRef, flags: flavor.nativeFlags}
		}
	}
	return prepared, cleanup, nil
}

func checkLegacyPasteboardOwner(api *legacyPasteboardAPI, ref uintptr, board nativePasteboard, expected int) (int, error) {
	flags := api.synchronize(ref)
	count := board.changeCount()
	if flags&(1<<1) == 0 || count < expected || count > expected+1 {
		return count, ErrClipboardChanged
	}
	return count, nil
}

// restoreLegacyPasteboard restores a snapshot without asking AppKit to parse
// the source's type strings. Every CF object is prepared before the board clears.
func restoreLegacyPasteboard(board nativePasteboard, expected int, snapshot *legacyPasteboardSnapshot) (int, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return expected, ErrClipboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	api, err := loadLegacyPasteboardAPI()
	if err != nil {
		return expected, err
	}
	prepared, cleanup, err := prepareLegacyPasteboardSnapshot(api, snapshot)
	if err != nil {
		return expected, err
	}
	defer cleanup()
	ref, err := nativePasteboardRef(api, board)
	if err != nil {
		return expected, err
	}
	defer api.releasePasteboard(ref)
	api.synchronize(ref)
	if board.changeCount() != expected {
		return expected, ErrClipboardChanged
	}
	if err := api.clearPasteboard(ref); err != nil {
		return expected, err
	}
	owned, err := checkLegacyPasteboardOwner(api, ref, board, expected)
	if err != nil {
		return owned, err
	}
	for i, item := range prepared {
		itemID := uintptr(i + 1)
		for _, flavor := range item {
			current, err := checkLegacyPasteboardOwner(api, ref, board, owned)
			if err != nil {
				return current, err
			}
			owned = current
			if status := api.putItemFlavor(ref, itemID, flavor.kind, flavor.data, flavor.flags); status != 0 {
				return owned, fmt.Errorf("PasteboardPutItemFlavor: status %d", status)
			}
			current, err = checkLegacyPasteboardOwner(api, ref, board, owned)
			if err != nil {
				return current, err
			}
			owned = current
		}
	}
	current, err := checkLegacyPasteboardOwner(api, ref, board, owned)
	if err != nil {
		return current, err
	}
	return current, nil
}

// validateLegacyPasteboardSnapshot proves the exact names, bytes and writable
// flags can round-trip on a separate uniquely named board before touching the
// user's clipboard.
func validateLegacyPasteboardSnapshot(snapshot *legacyPasteboardSnapshot) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	if pool == 0 {
		return ErrClipboardUnavailable
	}
	defer pool.Send(objc.RegisterName("drain"))
	raw := objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("pasteboardWithUniqueName"))
	if raw == 0 {
		return ErrClipboardUnavailable
	}
	defer raw.Send(objc.RegisterName("releaseGlobally"))
	board := nativePasteboard(raw)
	count, err := restoreLegacyPasteboard(board, board.changeCount(), snapshot)
	if err != nil {
		return err
	}
	actual, err := readLegacyPasteboard(board)
	if err != nil {
		return err
	}
	if !samePasteboardItems([]pasteboardItem(*snapshot), []pasteboardItem(*actual)) {
		return fmt.Errorf("legacy pasteboard round-trip mismatch at generation %d", count)
	}
	return nil
}
