//go:build darwin

package atvv

import (
	"testing"
	"unsafe"
)

func TestNativeBatteryReadsOnlyOneValidByteAndCompletesOnce(t *testing.T) {
	for _, item := range []struct {
		kind, status, length int32
		value                byte
		want                 int
	}{
		{1, 0, 1, 0, 0}, {1, 0, 1, 92, 92}, {1, 0, 1, 100, 100}, {1, 0, 1, 101, -1},
		{1, 0, 2, 92, -1}, {1, -1, 1, 92, -1}, {2, 0, 1, 92, -1}, {1, 0, 0, 0, -1},
	} {
		id := batteryRequestID.Add(1)
		ch := make(chan int, 1)
		batteryRequests.Store(id, ch)
		nativeBatteryLevel(id, item.kind, item.status, unsafe.Pointer(&item.value), item.length)
		if got := <-ch; got != item.want {
			t.Fatalf("receipt %+v delivered %d", item, got)
		}
		nativeBatteryLevel(id, 1, 0, nil, 1)
		select {
		case <-ch:
			t.Fatal("duplicate terminal receipt")
		default:
		}
	}
}
