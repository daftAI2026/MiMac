// [INPUT] Explicit microphone UID and release fence.
// [OUTPUT] Prepared queue and callback lifetime through synchronous disposal.
// [POS] CoreAudio bridge. No permission request or implicit Start.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package sysmic

/*
#cgo LDFLAGS: -framework Foundation -framework AVFoundation -framework CoreAudio -framework CoreFoundation -framework AudioToolbox
#include "queue.h"
*/
import "C"
import (
	"context"
	"fmt"
	"runtime/cgo"
	"time"
	"unsafe"
)

func status(code C.OSStatus) error {
	if code == 0 {
		return nil
	}
	return fmt.Errorf("%w (OSStatus %d)", errDevice, code)
}

func inventory() ([]Device, []C.MicDevice, error) {
	var list *C.MicDevice
	var count C.UInt32
	if err := status(C.micDevices(&list, &count)); err != nil {
		return nil, nil, err
	}
	defer C.free(unsafe.Pointer(list))
	raw := append([]C.MicDevice(nil), unsafe.Slice(list, int(count))...)
	devices := make([]Device, 0, len(raw))
	for _, d := range raw {
		devices = append(devices, Device{UID: C.GoString(&d.uid[0]), Name: C.GoString(&d.name[0]), Transport: C.GoString(d.transport), Channels: int(d.channels)})
	}
	return devices, raw, nil
}

func Devices() ([]Device, error) { d, _, err := inventory(); return d, err }

// Prepare returns partial ownership on a queue setup failure. The caller
// must Discard or transfer it for cleanup even when err is non-nil.
func Prepare(ctx context.Context, uid string, f *Fence) (*Capture, error) {
	if ctx.Err() != nil || !f.released().IsZero() {
		return nil, context.Canceled
	}
	devices, raw, err := inventory()
	if err != nil {
		return nil, err
	}
	selected, err := Select(devices, uid)
	if err != nil {
		return nil, err
	}
	for i, d := range devices {
		if d != selected {
			continue
		}
		device := raw[i]
		c := newCapture(f)
		h := cgo.NewHandle(c)
		var q C.AudioQueueRef
		err = status(C.micPrepare(&q, C.uintptr_t(h), &device))
		if err != nil {
			c.fail(err)
		}
		c.dispose = func() error {
			if q != nil {
				if err := status(C.AudioQueueDispose(q, 1)); err != nil {
					return err
				}
			}
			h.Delete()
			return nil
		}
		c.start = func() error { return status(C.AudioQueueStart(q, nil)) }
		c.stop = func() error { return status(C.AudioQueueStop(q, 1)) }
		c.check = func() error { return status(C.micCheck(q, &device)) }
		return c, err
	}
	return nil, errDevice
}

//export micReceive
func micReceive(h C.uintptr_t, data unsafe.Pointer, size C.UInt32, age C.int64_t) C.int {
	c := cgo.Handle(h).Value().(*Capture)
	if size%2 != 0 || size > 640 {
		c.fail(errDevice)
		return 0
	}
	var first time.Time
	if age >= 0 {
		first = time.Now().Add(-time.Duration(age))
	}
	if c.receive(unsafe.Slice((*int16)(data), int(size)/2), first) {
		return 1
	}
	return 0
}

//export micFault
func micFault(h C.uintptr_t, code C.OSStatus) {
	c := cgo.Handle(h).Value().(*Capture)
	if c.fence.released().IsZero() {
		c.fail(status(code))
	}
}
