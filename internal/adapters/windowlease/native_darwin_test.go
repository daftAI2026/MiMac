//go:build darwin

package windowlease

import (
	"slices"
	"testing"
	"unsafe"
)

func TestWeTypeExactWindowLookupUsesSingleIDDescription(t *testing.T) {
	const id = uint32(42)
	var described bool
	probe := darwinPresentationProbe{api: &presentationNativeAPI{
		windowList: func(uint32, uint32) uintptr {
			t.Error("optionIncludingWindow can omit an ordered-out window")
			return 0
		},
		cfArrayCreate: func(_ uintptr, ids *uintptr, count int64, callbacks uintptr) uintptr {
			if *ids != uintptr(id) || count != 1 || callbacks != 0 {
				t.Fatalf("expected one raw CGWindowID, got %d with count %d and callbacks %d", *ids, count, callbacks)
			}
			return 1
		},
		windowDescriptions: func(list uintptr) uintptr {
			described = list == 1
			return 2
		},
		cfArrayCount: func(uintptr) int64 { return 0 },
		cfRelease:    func(uintptr) {},
	}}
	if _, found, err := probe.WindowByID(17, id); found || err != nil || !described {
		t.Fatalf("exact lookup: found=%t err=%v described=%t", found, err, described)
	}
}

func TestAXWindowsCannotCompleteLeavesCandidateUnclassified(t *testing.T) {
	code := presentationAXCannotComplete
	api := &presentationNativeAPI{
		axCreateApplication: func(int32) uintptr { return 1 },
		axSetTimeout:        func(uintptr, float32) {},
		axCopyAttribute:     func(uintptr, uintptr, *uintptr) int32 { return code },
		cfRelease:           func(uintptr) {},
		attributes:          map[string]uintptr{"AXWindows": 2},
	}
	matched, err := api.matchAXWindow(17, Rect{})
	if err != nil || matched.Count != 0 || matched.Element != 0 {
		t.Fatalf("busy AXWindows returned count=%d element=%d err=%v", matched.Count, matched.Element, err)
	}
	code = -25205 // kAXErrorAttributeUnsupported
	if _, err := api.matchAXWindow(17, Rect{}); err == nil {
		t.Fatal("unsupported window inspection should remain an error")
	}
}

func TestPromptWindowDescriptionIncludesExistingOwnerForGeometryJoin(t *testing.T) {
	got := mergeWindowIDs([]uintptr{40, 41}, []uintptr{39, 41, 42}, []uintptr{32, 39})
	if want := []uintptr{40, 41, 39, 42, 32}; !slices.Equal(got, want) {
		t.Fatalf("description IDs = %v, want %v", got, want)
	}
}

func TestWindowAXCallbackAcceptsOnlyTheRetainedElement(t *testing.T) {
	const observer uintptr = 73
	const element uintptr = 91
	events := make(chan WindowEvent, 2)
	api := &presentationNativeAPI{cfEqual: func(a, b uintptr) uint8 {
		if a == b {
			return 1
		}
		return 0
	}}
	windowAXObservers.Store(observer, windowAXEventTarget{api: api, element: element, events: events})
	t.Cleanup(func() { windowAXObservers.Delete(observer) })

	dispatchWindowAXNotification(observer, element+1, 0, windowAXMovedRefcon)
	select {
	case event := <-events:
		t.Fatalf("unbound AX element produced event %d", event)
	default:
	}
	dispatchWindowAXNotification(observer, element, 0, windowAXMovedRefcon)
	select {
	case event := <-events:
		if event != WindowEventMoved {
			t.Fatalf("bound AX event = %d, want move", event)
		}
	default:
		t.Fatal("bound AX element event was not forwarded")
	}
}

func TestAXGeometryRejectsNonAXValuesBeforeReadingThem(t *testing.T) {
	api := &presentationNativeAPI{
		cfGetTypeID:      func(uintptr) uintptr { return 1 },
		axValueGetTypeID: func() uintptr { return 2 },
		axValueGetType:   func(uintptr) uint32 { panic("AXValueGetType received a non-AXValue CF object") },
		axValueGetValue:  func(uintptr, uint32, unsafe.Pointer) uint8 { panic("AXValueGetValue received a non-AXValue CF object") },
	}
	if _, ok := api.pointValue(17); ok {
		t.Fatal("non-AXValue position was accepted")
	}
	if _, ok := api.sizeValue(17); ok {
		t.Fatal("non-AXValue size was accepted")
	}
}

func TestBatchOptionalStringsDistinguishAbsentFromUnreadable(t *testing.T) {
	var code int32
	api := &presentationNativeAPI{
		cfGetTypeID:      func(v uintptr) uintptr { return v },
		cfStringTypeID:   func() uintptr { return 1 },
		cfStringLength:   func(uintptr) int64 { return 0 },
		axValueGetTypeID: func() uintptr { return 2 },
		axValueGetType:   func(uintptr) uint32 { return 5 },
		axValueGetValue: func(_ uintptr, _ uint32, out unsafe.Pointer) uint8 {
			*(*int32)(out) = code
			return 1
		},
	}
	for _, sample := range []struct {
		value      uintptr
		errorCode  int32
		knownEmpty bool
	}{
		{1, 0, true}, {2, -25205, true}, {2, -25212, true},
		{2, -25204, false}, {3, 0, false}, {0, 0, false},
	} {
		code = sample.errorCode
		empty, known := api.optionalStringEmpty(sample.value)
		if empty != sample.knownEmpty || known != sample.knownEmpty {
			t.Fatalf("value %d, AX error %d: empty=%t known=%t", sample.value, code, empty, known)
		}
	}
}
