//go:build darwin

package keyboard

import (
	"errors"
	"testing"
)

func TestKeyboardAncestorAssociatesOnlyThroughParentChainAndReleasesParents(t *testing.T) {
	parents := map[uint32]uint32{10: 11, 11: 12}
	releases := make(map[uint32]int)
	a := &registryAPI{
		parent: func(entry uint32, plane string, result *uint32) int32 {
			if plane != "IOService" {
				t.Fatalf("parent plane = %q", plane)
			}
			*result = parents[entry]
			return 0
		},
		conforms: func(entry uint32, class string) bool {
			// This node is an IOHIDUserDevice subclass. The inventory must not
			// reject it merely because of its registry class name.
			return entry == 12 && class == "IOHIDDevice"
		},
		entryID:       func(entry uint32, result *uint64) int32 { *result = 42; return 0 },
		releaseObject: func(entry uint32) int32 { releases[entry]++; return 0 },
	}
	id, ok := a.keyboardAncestor(10, map[uint64]struct{}{42: {}})
	if !ok || id != 42 {
		t.Fatalf("association = %d, %v; want keyboard 42", id, ok)
	}
	if releases[10] != 0 || releases[11] != 1 || releases[12] != 1 {
		t.Fatalf("released entries = %#v", releases)
	}
	if !usableKeyboard(deviceRecord{PrimaryPage: 1, PrimaryUsage: 6}) {
		t.Fatal("unmarked IOHIDUserDevice keyboard was excluded")
	}
	if usableKeyboard(deviceRecord{PrimaryPage: 1, PrimaryUsage: 6, Virtual: true}) {
		t.Fatal("HIDVirtualDevice=true was not excluded")
	}
}

func TestKeyboardAncestorStopsAtTransportBoundary(t *testing.T) {
	releases := make(map[uint32]int)
	a := &registryAPI{
		parent: func(entry uint32, _ string, result *uint32) int32 {
			if entry == 20 {
				*result = 21 // IOUSBHub
			} else {
				*result = 22 // A keyboard above the hub must not be claimed.
			}
			return 0
		},
		conforms: func(entry uint32, class string) bool {
			return entry == 21 && class == "IOUSBHub" || entry == 22 && class == "IOHIDDevice"
		},
		releaseObject: func(entry uint32) int32 { releases[entry]++; return 0 },
	}
	if _, ok := a.keyboardAncestor(20, map[uint64]struct{}{77: {}}); ok {
		t.Fatal("association crossed a transport boundary")
	}
	if releases[21] != 1 || releases[20] != 0 {
		t.Fatalf("released entries = %#v", releases)
	}
}

func TestKeyboardAncestorRejectsMultipleKeyboardAncestors(t *testing.T) {
	parents := map[uint32]uint32{40: 41, 41: 42, 42: 0}
	releases := make(map[uint32]int)
	a := &registryAPI{
		parent: func(entry uint32, _ string, result *uint32) int32 { *result = parents[entry]; return 0 },
		conforms: func(entry uint32, class string) bool {
			return (entry == 41 || entry == 42) && class == "IOHIDDevice"
		},
		entryID:       func(entry uint32, result *uint64) int32 { *result = uint64(entry); return 0 },
		releaseObject: func(entry uint32) int32 { releases[entry]++; return 0 },
	}
	if _, ok := a.keyboardAncestor(40, map[uint64]struct{}{41: {}, 42: {}}); ok {
		t.Fatal("ambiguous keyboard parent chain was accepted")
	}
	if releases[41] != 1 || releases[42] != 1 {
		t.Fatalf("released entries = %#v", releases)
	}
}

func TestNumberValueRejectsFloatCFNumber(t *testing.T) {
	converted := false
	a := &registryAPI{
		typeID:        func(uintptr) uint64 { return 7 },
		numberType:    func() uint64 { return 7 },
		numberIsFloat: func(uintptr) bool { return true },
		number:        func(uintptr, int64, *int64) bool { converted = true; return true },
	}
	if value, ok := a.numberValue(1); ok || value != 0 || converted {
		t.Fatalf("float number was accepted: value=%d ok=%v converted=%v", value, ok, converted)
	}
}

func TestRegistryEnumerationReleasesObjectsOnVisitorFailure(t *testing.T) {
	releases := make(map[uint32]int)
	sequence := []uint32{31, 0}
	a := &registryAPI{
		matching: func(string) uintptr { return 1 },
		services: func(_ uint32, matching uintptr, iterator *uint32) int32 {
			if matching != 1 {
				t.Fatal("matching dictionary was not passed")
			}
			*iterator = 30
			return 0
		},
		next:          func(uint32) uint32 { result := sequence[0]; sequence = sequence[1:]; return result },
		iteratorValid: func(uint32) uint8 { return 1 },
		releaseObject: func(entry uint32) int32 { releases[entry]++; return 0 },
	}
	wantErr := errors.New("synthetic visitor failure")
	if err := a.enumerate("SyntheticRegistryClass", func(uint32) error { return wantErr }); !errors.Is(err, wantErr) {
		t.Fatalf("enumerate error = %v, want %v", err, wantErr)
	}
	if releases[31] != 1 || releases[30] != 1 {
		t.Fatalf("released entries = %#v", releases)
	}
}

func TestRegistryEnumerationTreatsEmptyIteratorAsEmptySuccess(t *testing.T) {
	called := false
	a := &registryAPI{
		matching: func(string) uintptr { return 1 },
		services: func(uint32, uintptr, *uint32) int32 { return 0 },
	}
	if err := a.enumerate("SyntheticRegistryClass", func(uint32) error { called = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("visitor ran for empty iterator")
	}
}
