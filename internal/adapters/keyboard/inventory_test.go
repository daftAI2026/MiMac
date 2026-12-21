package keyboard

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyboardUsageAcceptsPrimaryOrPairedUsage(t *testing.T) {
	if !isKeyboardUsage(1, 6, nil) {
		t.Fatal("primary keyboard usage was rejected")
	}
	if !isKeyboardUsage(1, 0, []usagePair{{Page: 1, Usage: 2}, {Page: 1, Usage: 6}}) {
		t.Fatal("keyboard usage pair was rejected")
	}
	if isKeyboardUsage(1, 0, []usagePair{{Page: 1, Usage: 2}, {Page: 12, Usage: 6}}) {
		t.Fatal("unpaired page and usage values were combined")
	}
}

func TestInventoryFiltersVirtualAndKnownProfileAndKeepsOnlyTrustworthyBattery(t *testing.T) {
	zero, hundred, outOfRange, conflicting := 0, 100, 101, 40
	records := []deviceRecord{
		{Device: Device{RegistryID: 3, Product: "Keyboard C", VendorID: 9, ProductID: 3}, PrimaryPage: 1, PrimaryUsage: 6, OwnBatteryValue: &zero},
		{Device: Device{RegistryID: 2, Product: "Keyboard B", VendorID: 9, ProductID: 2}, PrimaryPage: 1, PrimaryUsage: 6, OwnBatteryValue: &hundred},
		{Device: Device{RegistryID: 1, Product: "Keyboard A", VendorID: 9, ProductID: 1}, PrimaryPage: 1, PrimaryUsage: 6, OwnBatteryValue: &outOfRange},
		{Device: Device{RegistryID: 4, Product: "Conflict", VendorID: 9, ProductID: 4}, PrimaryPage: 1, PrimaryUsage: 6, OwnBatteryValue: &conflicting},
		{Device: Device{RegistryID: 5, Product: "Virtual", VendorID: 9, ProductID: 5}, PrimaryPage: 1, PrimaryUsage: 6, Virtual: true},
		{Device: Device{RegistryID: 6, Product: "Known other profile", VendorID: 0x2717, ProductID: 0x32b8}, PrimaryPage: 1, PrimaryUsage: 6},
		{Device: Device{RegistryID: 7, Product: "Not keyboard", VendorID: 9, ProductID: 7}, PrimaryPage: 1, PrimaryUsage: 2},
	}
	inventory := makeInventory(records, map[uint64][]int{4: {41}}, time.Unix(1, 0))
	if len(inventory.Devices) != 4 {
		t.Fatalf("device count = %d, want 4", len(inventory.Devices))
	}
	for i, id := range []uint64{1, 2, 3, 4} {
		if inventory.Devices[i].RegistryID != id {
			t.Fatalf("device[%d] id = %d, want %d", i, inventory.Devices[i].RegistryID, id)
		}
	}
	if inventory.Devices[0].BatteryPercent != nil {
		t.Fatal("out of range battery value was accepted")
	}
	if got := *inventory.Devices[1].BatteryPercent; got != 100 {
		t.Fatalf("100 percent reading = %d", got)
	}
	if got := *inventory.Devices[2].BatteryPercent; got != 0 {
		t.Fatalf("0 percent reading = %d", got)
	}
	if inventory.Devices[3].BatteryPercent != nil {
		t.Fatal("conflicting battery values were accepted")
	}
}

func TestInventoryReaderCoalescesOnlyInFlightRead(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	reader := newInventoryReader(func(context.Context) (Inventory, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return Inventory{ReadAt: time.Unix(7, 0)}, nil
	})

	first := make(chan error, 1)
	go func() { _, err := reader.Snapshot(context.Background()); first <- err }()
	<-started
	second := make(chan error, 1)
	go func() { _, err := reader.Snapshot(context.Background()); second <- err }()
	deadline := time.Now().Add(time.Second)
	for {
		reader.mu.Lock()
		joined := reader.flight != nil && reader.flight.waiters == 1
		reader.mu.Unlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second caller did not join the in-flight snapshot")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("coalesced reads = %d, want 1", calls.Load())
	}
	// A completed snapshot is not cached for later requests.
	reader.read = func(context.Context) (Inventory, error) { calls.Add(1); return Inventory{}, nil }
	if _, err := reader.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("reads after completion = %d, want 2", calls.Load())
	}
}

func TestBatteryPercentRange(t *testing.T) {
	for _, value := range []int64{0, 1, 99, 100} {
		got, ok := validBatteryPercent(value)
		if !ok || got == nil || int64(*got) != value {
			t.Errorf("validBatteryPercent(%d) = %v, %v", value, got, ok)
		}
	}
	for _, value := range []int64{-1, 101} {
		if got, ok := validBatteryPercent(value); ok || got != nil {
			t.Errorf("validBatteryPercent(%d) = %v, %v; want missing", value, got, ok)
		}
	}
}
