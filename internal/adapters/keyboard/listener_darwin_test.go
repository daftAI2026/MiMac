//go:build darwin

package keyboard

import (
	"os"
	"testing"
	"time"
)

func runSynthetic(t *testing.T, trigger string, observations ...nativeObservation) []Event {
	t.Helper()
	plan, ok := nativeTrigger(trigger)
	if !ok {
		t.Fatalf("nativeTrigger(%q) failed", trigger)
	}
	d := &eventDispatcher{wake: make(chan struct{}, 1)}
	state := newListenerState(plan, d)
	for _, observation := range observations {
		state.process(observation)
	}
	return d.queue
}

func event(at int64, kind uint32, code uint16, flags uint64) nativeObservation {
	return nativeObservation{kind: kind, code: code, flags: flags, at: time.Unix(0, at)}
}

func assertKinds(t *testing.T, got []Event, want ...Kind) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got kinds %v, want %v", eventKinds(got), want)
	}
	for i := range got {
		if got[i].Kind != want[i] {
			t.Errorf("event %d kind = %v, want %v", i, got[i].Kind, want[i])
		}
	}
}

func eventKinds(events []Event) []Kind {
	kinds := make([]Kind, len(events))
	for i := range events {
		kinds[i] = events[i].Kind
	}
	return kinds
}

func TestSyntheticRightAltRequiresRightSideMask(t *testing.T) {
	got := runSynthetic(t, "right_alt",
		event(1, cgEventFlagsChanged, 61, flagOption), // Aggregate Option without right-side identity.
		event(2, cgEventFlagsChanged, 61, flagOption|deviceRightOption),
		event(3, cgEventFlagsChanged, 61, 0),
	)
	assertKinds(t, got, Down, Up)
}

func TestSyntheticChordRequiresAllMembersAndNeutralRelease(t *testing.T) {
	got := runSynthetic(t, "left_alt+space",
		event(1, cgEventFlagsChanged, 58, flagOption|deviceLeftOption),
		event(2, cgEventKeyDown, 49, 0),
		event(3, cgEventFlagsChanged, 58, 0),
		event(4, cgEventKeyUp, 49, 0),
		event(5, cgEventFlagsChanged, 58, flagOption|deviceLeftOption),
		event(6, cgEventKeyDown, 49, 0),
	)
	assertKinds(t, got, Down, Up, Down)
}

func TestSyntheticFnPairAndFalseFnAreSafe(t *testing.T) {
	got := runSynthetic(t, "fn",
		event(1, cgEventFlagsChanged, 63, flagFn),
		event(2, cgEventKeyDown, 179, 0), // Paired legacy companion is a duplicate.
		event(3, cgEventFlagsChanged, 63, 0),
		event(4, cgEventKeyDown, 123, flagFn), // Navigation key flag alone is not Fn.
		event(5, cgEventKeyUp, 123, 0),
	)
	assertKinds(t, got, Down, Up, Other)
}

func TestSyntheticMixedInputRequiresAllKeysReleasedBeforeRearm(t *testing.T) {
	got := runSynthetic(t, "fn",
		event(1, cgEventFlagsChanged, 63, flagFn),
		event(2, cgEventKeyDown, 117, flagFn), // Fn + Forward Delete contaminates.
		event(3, cgEventFlagsChanged, 63, 0),
		event(4, cgEventKeyUp, 117, 0),
		event(5, cgEventFlagsChanged, 63, flagFn),
		event(6, cgEventFlagsChanged, 63, 0),
	)
	assertKinds(t, got, Down, Other, Down, Up)
}

func TestSyntheticOtherSideAndMouseDoNotLeaveListenerBlocked(t *testing.T) {
	got := runSynthetic(t, "right_alt",
		event(1, cgEventFlagsChanged, 58, flagOption|deviceLeftOption),
		event(2, cgEventFlagsChanged, 61, flagOption|deviceLeftOption|deviceRightOption),
		event(3, cgEventFlagsChanged, 58, flagOption|deviceRightOption),
		event(4, cgEventFlagsChanged, 61, 0),
		event(5, cgEventFlagsChanged, 61, flagOption|deviceRightOption),
		event(6, cgEventLeftMouseDown, 0, 0),
		event(7, cgEventFlagsChanged, 61, 0),
		nativeObservation{kind: cgEventLeftMouseUp, at: time.Unix(0, 8)},
		event(9, cgEventFlagsChanged, 61, flagOption|deviceRightOption),
	)
	assertKinds(t, got, Other, Down, Other, Down)
}

func TestSyntheticCapsLockIsPollutionAndNotTriggerable(t *testing.T) {
	if _, ok := nativeTrigger("caps_lock"); ok {
		t.Fatal("caps_lock cannot provide a balanced physical edge")
	}
	got := runSynthetic(t, "right_alt", event(1, cgEventFlagsChanged, 57, flagShift))
	assertKinds(t, got, Other)
}

func TestSyntheticFnCompanionAndFunctionRowCannotStart(t *testing.T) {
	got := runSynthetic(t, "fn", event(1, cgEventKeyDown, 179, flagFn), event(2, cgEventKeyUp, 179, 0), event(3, cgEventKeyDown, 122, flagFn), event(4, cgEventKeyUp, 122, 0))
	assertKinds(t, got, Other)
}
func TestSyntheticTypingAndEscapeNeverExposeKeyContent(t *testing.T) {
	got := runSynthetic(t, "right_meta", event(1, cgEventKeyDown, 0, 0), event(2, cgEventKeyUp, 0, 0), event(3, cgEventFlagsChanged, 54, flagCommand|deviceRightCommand), event(4, cgEventKeyDown, 53, 0))
	assertKinds(t, got, Typing, Down, Escape)
	g := Gesture{Mode: HoldOrTapLock}
	for _, e := range got {
		if decision := g.Step(e); decision != None {
			t.Fatal("typing bypassed cooldown")
		}
	}
}

func TestChordMainKeyAloneIsTyping(t *testing.T) {
	got := runSynthetic(t, "left_alt+space",
		event(1, cgEventKeyDown, 49, 0),
		event(2, cgEventFlagsChanged, 58, flagOption|deviceLeftOption),
		event(3, cgEventKeyUp, 49, 0),
		event(4, cgEventFlagsChanged, 58, 0),
		event(5, cgEventFlagsChanged, 58, flagOption|deviceLeftOption),
		event(6, cgEventKeyDown, 49, flagOption|deviceLeftOption),
		event(7, cgEventKeyUp, 49, flagOption|deviceLeftOption),
	)
	assertKinds(t, got, Typing, Down, Up)
	g := Gesture{Mode: HoldOrTapLock}
	for _, e := range got {
		if g.Step(e) != None {
			t.Fatal("ordinary space bypassed typing cooldown")
		}
	}
}

func TestKeyboardPressedMaskTracksOnlyTriggerMembers(t *testing.T) {
	plan, _ := nativeTrigger("left_alt+space")
	d := &eventDispatcher{wake: make(chan struct{}, 1)}
	state := newListenerState(plan, d)
	l := &Listener{snapshot: &d.snapshot}
	for i, step := range []struct {
		obs  nativeObservation
		want uint32
	}{
		{event(1, cgEventFlagsChanged, 58, flagOption|deviceLeftOption), 1},
		{event(2, cgEventKeyDown, 49, 0), 3},
		{event(3, cgEventFlagsChanged, 58, 0), 2},
		{event(4, cgEventKeyUp, 49, 0), 0},
		{event(5, cgEventKeyDown, 8, 0), 0},
		{event(6, cgEventFlagsChanged, 58, flagOption|deviceLeftOption), 1},
	} {
		state.process(step.obs)
		if got := l.PressedMask(); got != step.want {
			t.Fatalf("step %d mask %b want %b", i, got, step.want)
		}
	}
	state.reset()
	if l.PressedMask() != 0 {
		t.Fatal("stale after reset")
	}
	assertKinds(t, d.queue, Down, Up, Typing)
}

func TestKeyboardSyntheticMarkerOrOwnPIDPassThrough(t *testing.T) {
	for _, field := range []uint32{eventSourceUserData, 41} {
		d := darwinListener{api: &listenerAPI{eventInteger: func(_ uintptr, key uint32) int64 {
			if field != key {
				return 0
			}
			if key == 41 {
				return int64(os.Getpid())
			}
			return eventMarker
		}}}
		for _, kind := range []uint32{cgEventKeyDown, cgEventFlagsChanged, cgEventKeyUp} {
			if d.nativeCallback(kind, 123) != 123 {
				t.Fatal("recursive event", field, kind)
			}
		}
	}
}
