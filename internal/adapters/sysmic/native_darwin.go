//go:build darwin

// [INPUT] HAL inventory with default input and Go capture token.
// [OUTPUT] purego control calls and PCM callbacks for the native queue.
// [POS] macOS bridge; callback tokens remain live through synchronous disposal.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package sysmic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const nativeLibraryName = "libMiMacSysMic.dylib"

const (
	nativeCallbackSamples int32 = iota
	nativeCallbackFault
)

type nativeDevice struct {
	id           uint32
	channels     uint32
	uid          [1024]byte
	name         [1024]byte
	transport    int32
	defaultInput int32
	rate         float64
}

type nativeAPI struct {
	library  uintptr // Kept loaded for process lifetime because the callback is registered there.
	devices  func(*nativeDevice, uint32, *uint32) int32
	create   func(*nativeDevice, uintptr, uintptr, *int32) uintptr
	start    func(uintptr) int32
	stop     func(uintptr) int32
	check    func(uintptr, *nativeDevice) int32
	close    func(uintptr) int32
	callback uintptr
}

var (
	nativeOnce sync.Once
	native     *nativeAPI
	nativeErr  error

	nextCaptureToken atomic.Uint64
	captureCallbacks = struct {
		sync.RWMutex
		items map[uintptr]*Capture
	}{items: make(map[uintptr]*Capture)}
)

func loadNativeAPI() (*nativeAPI, error) {
	nativeOnce.Do(func() {
		libraryPath, err := findNativeLibrary()
		if err != nil {
			nativeErr = err
			return
		}
		library, err := purego.Dlopen(libraryPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			nativeErr = fmt.Errorf("system microphone: load native bridge: %w", err)
			return
		}
		api := &nativeAPI{library: library}
		for _, binding := range []struct {
			name string
			dst  any
		}{
			{"MiMacSysMicDevices", &api.devices},
			{"MiMacSysMicCreate", &api.create},
			{"MiMacSysMicStart", &api.start},
			{"MiMacSysMicStop", &api.stop},
			{"MiMacSysMicCheck", &api.check},
			{"MiMacSysMicClose", &api.close},
		} {
			address, lookupErr := purego.Dlsym(library, binding.name)
			if lookupErr != nil {
				_ = purego.Dlclose(library)
				nativeErr = fmt.Errorf("system microphone: resolve %s: %w", binding.name, lookupErr)
				return
			}
			purego.RegisterFunc(binding.dst, address)
		}
		defer func() {
			if recovered := recover(); recovered != nil {
				_ = purego.Dlclose(library)
				nativeErr = fmt.Errorf("system microphone: register callback: %v", recovered)
			}
		}()
		api.callback = purego.NewCallback(nativeMicCallback)
		if api.callback == 0 {
			_ = purego.Dlclose(library)
			nativeErr = errors.New("system microphone: callback registration returned null")
			return
		}
		native = api
	})
	if nativeErr != nil {
		return nil, nativeErr
	}
	if native == nil {
		return nil, errors.New("system microphone: native bridge is unavailable")
	}
	return native, nil
}

func findNativeLibrary() (string, error) {
	var candidates []string
	if executable, err := os.Executable(); err == nil {
		executable = filepath.Clean(executable)
		macOSDirectory := filepath.Dir(executable)
		contentsDirectory := filepath.Dir(macOSDirectory)
		bundleDirectory := filepath.Dir(contentsDirectory)
		if filepath.Base(macOSDirectory) == "MacOS" && filepath.Base(contentsDirectory) == "Contents" &&
			strings.HasSuffix(filepath.Base(bundleDirectory), ".app") {
			candidate := filepath.Join(contentsDirectory, "Resources", nativeLibraryName)
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
				return candidate, nil
			}
			return "", fmt.Errorf("system microphone: %s is missing from the running app", nativeLibraryName)
		}
	}
	if _, sourceFile, _, ok := runtime.Caller(0); ok {
		root := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "../../../"))
		candidates = append(candidates, filepath.Join(root, "resources", "darwin-"+runtime.GOARCH, nativeLibraryName))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return filepath.Abs(candidate)
		}
	}
	return "", fmt.Errorf("system microphone: %s is missing; build native resources first", nativeLibraryName)
}

func nativeStatus(code int32) error {
	if code == 0 {
		return nil
	}
	return fmt.Errorf("%w (OSStatus %d)", errDevice, code)
}

func nativeString(value []byte) string {
	if end := strings.IndexByte(string(value), 0); end >= 0 {
		return string(value[:end])
	}
	return string(value)
}

func transportName(kind int32) string {
	switch kind {
	case 1:
		return "built-in"
	case 2:
		return "usb"
	case 3:
		return "wired"
	case 4:
		return "bluetooth"
	case 5:
		return "virtual"
	default:
		return "unknown"
	}
}

func nativeInventory(api *nativeAPI) ([]Device, []nativeDevice, error) {
	var count uint32
	if err := nativeStatus(api.devices(nil, 0, &count)); err != nil {
		return nil, nil, err
	}
	if count == 0 {
		return []Device{}, []nativeDevice{}, nil
	}
	raw := make([]nativeDevice, int(count))
	if err := nativeStatus(api.devices(&raw[0], count, &count)); err != nil {
		return nil, nil, err
	}
	raw = raw[:count] // Inputs may have disappeared between the two HAL reads.
	devices := make([]Device, 0, len(raw))
	for _, item := range raw {
		device := Device{
			UID: nativeString(item.uid[:]), Name: nativeString(item.name[:]),
			Transport: transportName(item.transport), Channels: int(item.channels), Default: item.defaultInput != 0,
		}
		if device.usable() {
			// Prepare pins the native descriptor at the same index as the menu item.
			raw[len(devices)] = item
			devices = append(devices, device)
		}
	}
	return devices, raw[:len(devices)], nil
}

func Devices() ([]Device, error) {
	api, err := loadNativeAPI()
	if err != nil {
		return nil, err
	}
	devices, _, err := nativeInventory(api)
	return devices, err
}

func registerCapture(capture *Capture) uintptr {
	token := uintptr(nextCaptureToken.Add(1))
	if token == 0 {
		token = uintptr(nextCaptureToken.Add(1))
	}
	captureCallbacks.Lock()
	captureCallbacks.items[token] = capture
	captureCallbacks.Unlock()
	return token
}

func removeCapture(token uintptr) {
	captureCallbacks.Lock()
	delete(captureCallbacks.items, token)
	captureCallbacks.Unlock()
}

func findCapture(token uintptr) *Capture {
	captureCallbacks.RLock()
	capture := captureCallbacks.items[token]
	captureCallbacks.RUnlock()
	return capture
}

func nativeMicCallback(token uintptr, kind int32, samples *int16, byteCount uint32,
	age int64, code int32) (keep int32) {
	capture := findCapture(token)
	if capture == nil {
		return 0
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			capture.fail(fmt.Errorf("system microphone: recovered native callback panic: %v", recovered))
			keep = 0
		}
	}()
	if kind == nativeCallbackFault {
		capture.fail(nativeStatus(code))
		return 0
	}
	if byteCount%2 != 0 || byteCount > 640 || byteCount > 0 && samples == nil {
		capture.fail(errDevice)
		return 0
	}
	var first time.Time
	if age >= 0 {
		first = time.Now().Add(-time.Duration(age))
	}
	if capture.receive(unsafe.Slice(samples, int(byteCount)/2), first) {
		return 1
	}
	return 0
}

// Prepare returns partial ownership on a queue setup failure. The caller
// must Discard or transfer it for cleanup even when err is non-nil.
func Prepare(ctx context.Context, uid string, fence *Fence) (*Capture, error) {
	if ctx.Err() != nil || !fence.released().IsZero() {
		return nil, context.Canceled
	}
	api, err := loadNativeAPI()
	if err != nil {
		return nil, err
	}
	return prepareNative(ctx, uid, fence, api)
}

func prepareNative(ctx context.Context, uid string, fence *Fence, api *nativeAPI) (*Capture, error) {
	devices, raw, err := nativeInventory(api)
	if err != nil {
		return nil, err
	}
	selected, err := Select(devices, uid)
	if err != nil {
		return nil, err
	}
	for i, device := range devices {
		if device != selected {
			continue
		}
		if ctx.Err() != nil || !fence.released().IsZero() {
			return nil, context.Canceled
		}
		capture := newCapture(fence)
		capture.device = selected
		token := registerCapture(capture)
		var nativeErr int32
		handle := api.create(&raw[i], token, api.callback, &nativeErr)
		if handle != 0 {
			capture.dispose = func() error {
				if err := nativeStatus(api.close(handle)); err != nil {
					return err
				}
				removeCapture(token)
				return nil
			}
			capture.start = func() error { return nativeStatus(api.start(handle)) }
			capture.stop = func() error { return nativeStatus(api.stop(handle)) }
			capture.check = func() error { return nativeStatus(api.check(handle, &raw[i])) }
		} else {
			removeCapture(token)
		}
		if err := nativeStatus(nativeErr); err != nil {
			capture.fail(err)
			return capture, err
		}
		return capture, nil
	}
	return nil, errDevice
}
