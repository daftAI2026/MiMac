//go:build darwin

package sysmic

import (
	"context"
	"reflect"
	"testing"
	"time"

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
