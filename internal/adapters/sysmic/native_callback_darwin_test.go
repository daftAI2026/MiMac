//go:build darwin

// [INPUT] Synthetic HAL inventory and PCM callbacks.
// [OUTPUT] Native descriptor alignment and callback lifetime checks.
// [POS] No device access.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package sysmic

import (
	"context"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

func TestNativeCallbackSyntheticPCMRetirementAndFailure(t *testing.T) {
	address := purego.NewCallback(nativeMicCallback)
	var invoke func(uintptr, int32, *int16, uint32, int64, int32) int32
	purego.RegisterFunc(&invoke, address)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	capture := newCapture(&Fence{})
	source, err := capture.Claim()
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Start(ctx); err != nil {
		t.Fatal(err)
	}
	token := registerCapture(capture)
	t.Cleanup(func() { removeCapture(token) })
	pcm := []int16{11, -22, 33, -44}
	if keep := invoke(token, nativeCallbackSamples, &pcm[0], uint32(len(pcm)*2), -1, 0); keep != 1 {
		t.Fatalf("native callback returned %d while capture was open", keep)
	}
	var got [4]int16
	if n, err := source.Read(ctx, got[:]); err != nil || n != len(pcm) || !reflect.DeepEqual(got[:], pcm) {
		t.Fatalf("synthetic PCM read returned %d, %v, %v", n, err, got)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	removeCapture(token)
	if keep := invoke(token, nativeCallbackSamples, &pcm[0], uint32(len(pcm)*2), -1, 0); keep != 0 {
		t.Fatalf("retired token returned %d", keep)
	}

	failed := newCapture(&Fence{})
	failureToken := registerCapture(failed)
	t.Cleanup(func() { removeCapture(failureToken) })
	if keep := invoke(failureToken, nativeCallbackFault, nil, 0, -1, -77); keep != 0 {
		t.Fatalf("fault callback returned %d", keep)
	}
	if failed.Err() == nil {
		t.Fatal("fault callback did not fail the capture")
	}
	select {
	case <-failed.Faults():
	default:
		t.Fatal("fault callback did not wake the session")
	}
	if err := failed.Discard(); err != nil {
		t.Fatal(err)
	}
	removeCapture(failureToken)
}

func TestSysMicInventoryKeepsNativeIndexes(t *testing.T) {
	api := &nativeAPI{devices: func(dst *nativeDevice, n uint32, count *uint32) int32 {
		*count = 3
		if dst != nil {
			items := unsafe.Slice(dst, n)
			for i, uid := range []string{"bt1", "dev.mimac.audio.compat.v1", "bt2"} {
				items[i] = nativeDevice{id: uint32(i + 1), transport: 4, channels: 1}
				copy(items[i].uid[:], uid)
			}
			items[2].defaultInput = 1
		}
		return 0
	}}
	devices, raw, err := nativeInventory(api)
	if err != nil || len(devices) != 2 || len(raw) != 2 || raw[1].id != 3 || !devices[1].Default {
		t.Fatal(devices, err)
	}
	if d, err := Select(devices, ""); err != nil || d.UID != "bt2" {
		t.Fatal(d, err)
	}
}
