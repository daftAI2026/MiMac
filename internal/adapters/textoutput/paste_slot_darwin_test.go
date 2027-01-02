//go:build darwin

// [INPUT] Local CF arrays standing in for the two focused leaf batches.
// [OUTPUT] A matching ID alone cannot transfer paste authority.
// [POS] Web editor replacement tests.
package textoutput

import (
	"math"
	"testing"
	"unsafe"
)

func TestWebPasteSlot(t *testing.T) {
	native, err := loadNativeAPI()
	if err != nil {
		t.Fatal(err)
	}
	api := *native
	api.axElementGetTypeID = api.cfStringGetTypeID
	api.eventCounter = func(int32, uint32) uint32 { return 0 }
	// Keep these synthetic batches independent of live applications.
	api.copyMultiple = nil
	api.copyAttributeValue = nil
	str := func(s string) uintptr {
		v, err := api.makeString(s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { api.cfRelease(v) })
		return v
	}
	array := func(values ...uintptr) uintptr {
		a := api.cfArrayCreateMutable(0, int64(len(values)), api.arrayCallbacks)
		for _, v := range values {
			api.cfArrayAppendValue(a, v)
		}
		t.Cleanup(func() { api.cfRelease(a) })
		return a
	}
	pair := func(k uint32, v [2]float64) uintptr {
		a := api.axValueCreate(k, unsafe.Pointer(&v))
		if a == 0 {
			t.Fatal("missing point/size")
		}
		t.Cleanup(func() { api.cfRelease(a) })
		return a
	}
	selection := func(location, length int64) uintptr {
		v := nativeRange{location: location, length: length}
		value := api.axValueCreate(axValueCFRange, unsafe.Pointer(&v))
		if value == 0 {
			t.Fatal("missing range")
		}
		t.Cleanup(func() { api.cfRelease(value) })
		return value
	}
	caret, highlight := selection(5, 0), selection(5, 2)
	const name = "editor"
	parent, old, leaf := str("group"), str("old"), str("new")
	initial := webPasteSlot{id: name, role: "AXTextField", position: [2]float64{-320, 17}, size: [2]float64{220, 40}}
	observe := func(element, group uintptr, role string, slot webPasteSlot, selected uintptr) {
		empty := str("unused")
		attrs := array(empty, str(slot.role), empty, group, empty, empty, empty, empty, empty, empty, selected, str(slot.id), pair(1, slot.position), pair(2, slot.size))
		api.metadata = &directMetadata{leaf: element, leafValues: attrs, leafCount: api.cfArrayGetCount(attrs), nodes: map[uintptr]uintptr{group: array(empty, str(role))}}
	}
	observe(old, parent, "AXGroup", initial, caret)
	first := snapshot{element: old, selection: caret, directFinal: true, directFinalRole: "editor", directFinalRoute: "pid_paste", directFinalStep: "capture_check"}
	bindWebPasteSlot(&api, &first)
	if first.directParentHint == 0 || first.directWebSlot == nil || *first.directWebSlot != initial {
		t.Fatal("missing original observation")
	}
	defer api.cfRelease(first.directParentHint)
	for _, mode := range []string{"before_borrow", "before_post", "gap_highlight", "gap_at_borrow", "missing_id", "other_id", "sibling", "role", "web_area", "moved", "resized", "empty_frame", "nan", "no_batch", "changed_input", "marker", "strict", "borrowed_root", "second_root", "empty_required", "sent", "deadline_step"} {
		t.Run(mode, func(t *testing.T) {
			prior := first
			prior.directFinalStep = "before_borrow"
			next := prior
			next.element = leaf
			candidate := initial
			group := parent
			role := "AXGroup"
			switch mode {
			case "before_post":
				prior.directFinalStep = mode
			case "gap_highlight":
				prior.directFinalStep, prior.directSelectionGap, prior.selection = "before_post", true, highlight
			case "gap_at_borrow":
				prior.directSelectionGap = true
			case "missing_id":
				candidate.id = " "
			case "other_id":
				candidate.id = "other"
			case "sibling":
				group = str("second group")
			case "role":
				candidate.role = "AXTextArea"
			case "web_area":
				role = "AXWebArea"
			case "moved":
				candidate.position[1]++
			case "resized":
				candidate.size[0]++
			case "empty_frame":
				candidate.size[1] = 0
			case "nan":
				candidate.position[0] = math.NaN()
			case "changed_input":
				prior.directInputRecheck = true
			case "marker":
				prior.marker = prior.selection
			case "strict":
				prior.directGuard = &ClipboardGuard{strict: true}
			case "borrowed_root":
				next.editableRoot = parent
			case "second_root":
				next.directFinalRoot = parent
			case "empty_required":
				prior.requireEmptyField = true
			case "sent":
				prior.directFinalSent = true
			case "deadline_step":
				prior.directFinalStep = "capture_check"
			}
			observe(leaf, group, role, candidate, caret)
			if mode == "no_batch" {
				api.metadata = nil
			}
			want := mode == "before_borrow" || mode == "before_post"
			if got := matchesWebPasteSlot(&api, &prior, &next); got != want {
				t.Fatalf("%s got %t want %t", mode, got, want)
			}
		})
	}

	// The browser can expose the new native leaf only after the clipboard
	// has been borrowed. A fresh range must still agree with the old caret.
	for _, tc := range []struct {
		name     string
		selected uintptr
		allow    bool
	}{
		{"restored", caret, true}, {"moved", selection(6, 0), false}, {"expanded", highlight, false},
	} {
		t.Run("late_"+tc.name, func(t *testing.T) {
			oldState := first
			oldState.directFinalStep = "before_post"
			oldState.directSelectionGap = true
			oldState.directSelectionRetryUsed = true
			current := oldState
			current.element, current.selection = leaf, 0
			observe(leaf, parent, "AXGroup", initial, tc.selected)
			current.directSlotRebuilt = matchesWebPasteSlot(&api, &oldState, &current)
			if !current.directSlotRebuilt {
				t.Fatal("missing replacement observation")
			}
			err := pasteSelection(&api, oldState, &current, leaf)
			releaseCFReferences(&api, current.selection)
			if (err == nil) != tc.allow {
				t.Fatalf("allowed=%t error=%v", tc.allow, err)
			}
		})
	}
}
