//go:build darwin && mimac_direct_matrix

package main

import (
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/ebitengine/purego"
	"mimac.local/mimac/internal/adapters/windowlease"
	"mimac.local/mimac/internal/platform/runningapp"
)

type matrixWheelPoint struct {
	x, y float64
}

type matrixWheelNativeAPI struct {
	coreGraphics   uintptr
	coreFoundation uintptr
	create         func(uintptr, uint32, uint32, int32, int32, int32) uintptr
	mouse          func(uintptr, uint32, matrixWheelPoint, uint32) uintptr
	warp           func(matrixWheelPoint) int32
	createCurrent  func(uintptr) uintptr
	location       func(uintptr) matrixWheelPoint
	setField       func(uintptr, uint32, int64)
	setPoint       func(uintptr, matrixWheelPoint)
	post           func(uint32, uintptr)
	postToPID      func(int32, uintptr)
	release        func(uintptr)
}

var matrixWheelNative = sync.OnceValues(loadMatrixWheelNativeAPI)

func loadMatrixWheelNativeAPI() (*matrixWheelNativeAPI, error) {
	const coreGraphics = "/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics"
	const coreFoundation = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	graphics, err := purego.Dlopen(coreGraphics, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("load CoreGraphics: %w", err)
	}
	foundation, err := purego.Dlopen(coreFoundation, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		_ = purego.Dlclose(graphics)
		return nil, fmt.Errorf("load CoreFoundation: %w", err)
	}
	api := &matrixWheelNativeAPI{coreGraphics: graphics, coreFoundation: foundation}
	for _, binding := range []struct {
		framework uintptr
		name      string
		dst       any
	}{
		{graphics, "CGEventCreateScrollWheelEvent2", &api.create},
		{graphics, "CGEventCreateMouseEvent", &api.mouse},
		{graphics, "CGWarpMouseCursorPosition", &api.warp},
		{graphics, "CGEventCreate", &api.createCurrent},
		{graphics, "CGEventGetLocation", &api.location},
		{graphics, "CGEventSetLocation", &api.setPoint},
		{graphics, "CGEventSetIntegerValueField", &api.setField},
		{graphics, "CGEventPost", &api.post},
		{graphics, "CGEventPostToPid", &api.postToPID},
		{foundation, "CFRelease", &api.release},
	} {
		address, err := purego.Dlsym(binding.framework, binding.name)
		if err != nil {
			_ = purego.Dlclose(foundation)
			_ = purego.Dlclose(graphics)
			return nil, fmt.Errorf("resolve %s: %w", binding.name, err)
		}
		purego.RegisterFunc(binding.dst, address)
	}
	return api, nil
}

// postMatrixScrollWheel sends one pixel-based CoreGraphics wheel event over
// the verified disposable fixture. The page's wheel and scroll receipts verify it
// reached the actual scroll container; this helper never changes DOM state.
func postMatrixScrollWheel(t *testing.T, pid int32, x, y float64, delta int32, overTarget func() bool) error {
	if pid <= 0 || math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) || delta == 0 {
		return fmt.Errorf("invalid wheel target pid=%d point=(%v,%v) delta=%d", pid, x, y, delta)
	}
	api, err := matrixWheelNative()
	if err != nil {
		return err
	}
	// CGEventCreateScrollWheelEvent2 is non-variadic; wheel1 is its first
	// named delta parameter, followed by the unused wheel2 and wheel3 slots.
	event := api.create(0, 0, 1, delta, 0, 0) // one wheel, kCGScrollEventUnitPixel
	if event == 0 {
		return fmt.Errorf("CoreGraphics did not create a scroll event")
	}
	defer api.release(event)
	api.setPoint(event, matrixWheelPoint{x: x, y: y})
	probe, err := windowlease.LoadDarwinProbe()
	if err != nil {
		return err
	}
	windows, err := probe.WindowNumbers(pid)
	if err != nil || len(windows) != 1 {
		return fmt.Errorf("fixture window ambiguous pid=%d count=%d point=(%v,%v) error=%v", pid, len(windows), x, y, err)
	}
	move := api.mouse(0, 5, matrixWheelPoint{x: x, y: y}, 0)
	if move == 0 {
		return fmt.Errorf("could not create pointer motion")
	}
	defer api.release(move)
	for window := range windows {
		api.setField(move, 91, int64(window))
		api.setField(move, 92, int64(window))
		// Set both CoreGraphics window-under-pointer fields for the verified fixture.
		api.setField(event, 91, int64(window))
		api.setField(event, 92, int64(window))
	}
	current := func() (matrixWheelPoint, error) {
		ev := api.createCurrent(0)
		if ev == 0 {
			return matrixWheelPoint{}, fmt.Errorf("cursor position unavailable")
		}
		defer api.release(ev)
		return api.location(ev), nil
	}
	prev, err := current()
	if err != nil {
		return err
	}
	to := matrixWheelPoint{x, y}
	if code := api.warp(to); code != 0 {
		return fmt.Errorf("wheel position: %d", code)
	}
	t.Cleanup(func() {
		if last, err := current(); err == nil && last == to {
			api.warp(prev)
		}
	})
	api.postToPID(pid, move)
	if !overTarget() {
		return fmt.Errorf("wheel pointer did not reach focused fixture")
	}
	if now, e := current(); e != nil || now != to {
		return fmt.Errorf("pointer moved, refusing wheel")
	}
	if front, err := runningapp.FrontmostPID(); err != nil || front != pid {
		return fmt.Errorf("fixture lost foreground before wheel")
	}
	// Wheel events need WindowServer routing. Only post while the unique
	// foreground fixture, pointer and live DOM all identify the target.
	api.post(0, event)
	return nil
}

// TestMatrixWheelNativeSymbols validates framework and symbol loading only.
// It never creates, posts, or otherwise sends a native event.
func TestMatrixWheelNativeSymbols(t *testing.T) {
	if _, err := matrixWheelNative(); err != nil {
		t.Fatal(err)
	}
	t.Log("CoreGraphics wheel symbols and CoreFoundation CFRelease resolved")
}
