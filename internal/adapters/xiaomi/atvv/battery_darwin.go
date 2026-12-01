//go:build darwin

package atvv

import (
	"context"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
)

var batteryRequestID atomic.Uint64
var batteryRequests sync.Map // request ID -> buffered chan int; -1 denotes unavailable
var batteryCallback = sync.OnceValue(func() uintptr { return purego.NewCallback(nativeBatteryLevel) })

func nativeBatteryLevel(id uint64, kind int32, status int32, payload unsafe.Pointer, length int32) {
	waiter, ok := batteryRequests.LoadAndDelete(id)
	if !ok {
		return // Cancelled request or duplicate terminal receipt.
	}
	level := -1
	if kind == 1 && status == 0 && length == 1 && payload != nil {
		if value := int(*(*uint8)(payload)); value <= 100 {
			level = value
		}
	}
	waiter.(chan int) <- level
}

// ReadBatteryLevel reads once from the uniquely matched, connected remote.
// Context cancellation releases this client's request and its callback.
func ReadBatteryLevel(ctx context.Context, libraryPath string) (int, bool) {
	if ctx == nil || ctx.Err() != nil {
		return 0, false
	}
	api, err := loadDarwinTransportAPI(libraryPath)
	if err != nil || api.readBatteryFn == nil || api.cancelBatteryReadFn == nil {
		return 0, false
	}

	id := batteryRequestID.Add(1)
	if id == 0 {
		return 0, false
	}
	result := make(chan int, 1)
	if _, occupied := batteryRequests.LoadOrStore(id, result); occupied {
		return 0, false
	}
	defer batteryRequests.Delete(id)
	handle := api.readBatteryFn(id, batteryCallback())
	if handle == 0 {
		return 0, false
	}
	defer api.cancelBatteryReadFn(handle)
	select {
	case level := <-result:
		if level >= 0 && ctx.Err() == nil {
			return level, true
		}
	case <-ctx.Done():
	}
	return 0, false
}
