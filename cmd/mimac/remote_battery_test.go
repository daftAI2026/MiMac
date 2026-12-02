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
	if !battery.available || battery.percent != 0 || invalidations != 1 {
		t.Fatal("failed refresh discarded the connection’s successful 0% reading")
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

func TestBatteryWindowCloseCancelsOnlyPendingRead(t *testing.T) {
	battery := remoteBatteryState{generation: 7, percent: 91, available: true}
	post := make(chan func(), 1)
	battery.read(func(context.Context) (int, bool) { return 50, true }, func(f func()) { post <- f }, func() {
		t.Error("closed window received a stale reading")
	})
	complete := <-post
	battery.cancelRead()
	complete()
	if battery.generation != 7 || !battery.available || battery.percent != 91 || battery.cancel != nil {
		t.Fatalf("window close changed cached reading: %+v", battery)
	}
	battery.clear()
	if battery.available || battery.generation != 0 {
		t.Fatalf("disconnect retained a stale reading: %+v", battery)
	}
}

func TestBatteryDiscoveryKeepsOnlyTheSameConnectedInterface(t *testing.T) {
	battery := remoteBatteryState{interfaceID: 42, percent: 91, available: true}
	same := deviceDiscovery{Count: 1, Supported: true, InterfaceID: 42}
	battery.observeDiscovery(same)
	if !battery.available || battery.percent != 91 {
		t.Fatal("rediscovering the connected interface discarded the reading")
	}
	battery.observeDiscovery(deviceDiscovery{Count: 1, Supported: true, InterfaceID: 43})
	if battery.available || battery.interfaceID != 43 {
		t.Fatal("a different interface inherited the old reading")
	}
}
