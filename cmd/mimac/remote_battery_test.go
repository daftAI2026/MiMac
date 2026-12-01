package main

import (
	"context"
	"testing"
	"time"
)

func TestRemoteBatteryIgnoresAnOldDevicesPendingResult(t *testing.T) {
	var battery remoteBatteryState
	posted := make(chan func(), 2)
	post := func(f func()) { posted <- f }
	invalidations := 0
	draw := func() { invalidations++ }
	oldContext := make(chan context.Context, 1)

	battery.read(func(ctx context.Context) (int, bool) {
		oldContext <- ctx
		return 92, true
	}, post, draw)
	ctx := <-oldContext
	oldCompletion := <-posted
	battery.read(func(context.Context) (int, bool) {
		t.Error("started a second read for the same device")
		return 0, false
	}, post, draw)

	battery.clear()
	if ctx.Err() == nil {
		t.Fatal("switching device did not cancel the existing read")
	}
	battery.read(func(context.Context) (int, bool) { return 0, true }, post, draw)
	(<-posted)()
	oldCompletion()
	if invalidations != 1 || !battery.available || battery.percent != 0 {
		t.Fatalf("new device reports 0%%, got %+v after %d invalidations", battery, invalidations)
	}

	battery.read(func(context.Context) (int, bool) { return 0, false }, post, draw)
	(<-posted)()
	if battery.available || invalidations != 2 {
		t.Fatal("unavailable device still shows a battery")
	}
}

func TestRemoteBatteryRequiresAValidReading(t *testing.T) {
	for _, level := range []int{-1, 0, 100, 101} {
		var battery remoteBatteryState
		posted := make(chan func(), 1)
		battery.read(func(context.Context) (int, bool) { return level, true }, func(f func()) { posted <- f }, func() {})
		select {
		case complete := <-posted:
			complete()
		case <-time.After(time.Second):
			t.Fatal("read did not complete")
		}
		if battery.available != (level >= 0 && level <= 100) {
			t.Fatalf("level %d has available=%t", level, battery.available)
		}
	}
}
