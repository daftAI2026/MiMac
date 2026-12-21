// [INPUT] Synthetic tap callbacks and native symbol resolution.
// [OUTPUT] Trigger ownership, bypass and recovery checks.
// [POS] No event tap installation or permission prompts.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package keyboard

import (
	"testing"
	"time"
)

func TestTapResetAndRearmWithoutHardware(t *testing.T) {
	secure := false
	var enabled []bool
	api := &listenerAPI{isSecureInput: func() bool { return secure }, tapEnable: func(_ uintptr, on bool) { enabled = append(enabled, on) }, eventInteger: func(_ uintptr, id uint32) int64 {
		if id == eventSourceUserData {
			return eventMarker
		}
		return 0
	}}
	plan, _ := nativeTrigger("right_alt")
	dispatcher := &eventDispatcher{wake: make(chan struct{}, 1)}
	d := &darwinListener{api: api, dispatcher: dispatcher, state: newListenerState(plan, dispatcher), tap: 7}
	if d.nativeCallback(cgEventKeyDown, 1) != 1 || len(dispatcher.queue) != 0 {
		t.Fatal("tagged event entered gesture")
	}
	d.state.process(nativeObservation{kind: cgEventFlagsChanged, code: 61, flags: deviceRightOption | flagOption, at: time.Now()})
	d.nativeCallback(cgEventTapDisabledTimeout, 0)
	if len(dispatcher.queue) != 1 || dispatcher.queue[0].Kind != Reset || len(enabled) != 1 || !enabled[0] {
		t.Fatal("timeout did not reset and rearm")
	}
	secure = true
	d.checkSecureInput()
	if enabled[len(enabled)-1] || dispatcher.queue[0].Kind != Reset {
		t.Fatal("secure input not suspended")
	}
	secure = false
	d.checkSecureInput()
	if !enabled[len(enabled)-1] {
		t.Fatal("secure input did not rearm")
	}
}

// Resolve the ABI without calling permission, listener or input APIs.
func TestListenerSymbols(t *testing.T) {
	api, err := loadListenerAPI()
	if err != nil {
		t.Fatal(err)
	}
	if api.callback == 0 || api.defaultMode == 0 || api.isSecureInput == nil {
		t.Fatal("incomplete tap ABI")
	}
}

func TestKeyboardTapSuppression(t *testing.T) {
	for _, tc := range []struct {
		key   string
		code  uint16
		flags uint64
	}{
		{"right_alt", 61, flagOption | deviceRightOption},
		{"right_meta", 54, flagCommand | deviceRightCommand},
		{"fn", 63, flagFn},
		{"left_alt+space", 49, flagOption | deviceLeftOption},
		{"meta+a", 0, flagCommand | deviceLeftCommand},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var obs nativeObservation
			var secure, tagged bool
			var enabled []bool
			api := &listenerAPI{
				isSecureInput: func() bool { return secure },
				tapEnable:     func(_ uintptr, on bool) { enabled = append(enabled, on) },
				eventInteger: func(_ uintptr, id uint32) int64 {
					switch id {
					case eventSourceUserData:
						if tagged {
							return eventMarker
						}
					case keyboardEventKeycode:
						return int64(obs.code)
					case keyboardEventRepeat:
						if obs.repeat {
							return 1
						}
					}
					return 0
				},
				eventFlags: func(uintptr) uint64 { return obs.flags },
				timestamp:  func(uintptr) uint64 { return 0 }, uptime: func(int32) uint64 { return 0 },
			}
			plan, ok := nativeTrigger(tc.key)
			if !ok {
				t.Fatal(tc.key)
			}
			q := &eventDispatcher{wake: make(chan struct{}, 1)}
			d := &darwinListener{api: api, dispatcher: q, state: newListenerState(plan, q), tap: 7}
			check := func(kind uint32, code uint16, flags uint64, repeat, swallow bool) {
				t.Helper()
				obs = nativeObservation{kind: kind, code: code, flags: flags, repeat: repeat}
				want := uintptr(123)
				if swallow {
					want = 0
				}
				if got := d.nativeCallback(kind, 123); got != want {
					t.Errorf("event %+v got %d want %d", obs, got, want)
				}
			}
			mod := func(code uint16, flags uint64, swallow bool) {
				t.Helper()
				check(cgEventFlagsChanged, code, flags, false, swallow)
			}
			if len(plan.members) == 1 {
				mod(tc.code, tc.flags, true)
				d.listener.SetPaused(true)
				mod(tc.code, 0, true)
				mod(tc.code, tc.flags, false)
				mod(tc.code, 0, false)
				d.listener.SetPaused(false)
				tagged = true
				mod(tc.code, tc.flags, false)
				tagged = false
				secure = true
				mod(tc.code, tc.flags, false)
				secure = false
				d.checkSecureInput()
				assertKinds(t, q.queue, Reset)
				mod(58, flagOption|deviceLeftOption, false)
				mod(58, 0, false)
				mod(55, flagCommand|deviceLeftCommand, false)
				mod(55, 0, false)
				check(cgEventKeyDown, 8, 0, false, false)
				check(cgEventKeyUp, 8, 0, false, false)
				mod(tc.code, tc.flags|flagShift, false)
				mod(tc.code, 0, false)
				if tc.code != 63 {
					mod(tc.code, tc.flags|flagFn, false)
					mod(tc.code, flagFn, false)
				}
				q.queue = nil
				mod(tc.code, tc.flags, true)
				mod(tc.code, 0, true)
			} else {
				m := plan.members[0][0]
				if tc.code == 0 {
					m = 55
				}
				check(cgEventKeyDown, tc.code, 0, false, false)
				mod(m, tc.flags, false)
				check(cgEventKeyDown, tc.code, tc.flags, true, false)
				check(cgEventKeyUp, tc.code, tc.flags, false, false)
				mod(m, 0, false)
				q.queue = nil
				mod(m, tc.flags, false)
				check(cgEventKeyDown, tc.code, tc.flags, false, true)
				mod(m, 0, false)
				check(cgEventKeyDown, tc.code, 0, true, true)
				check(cgEventKeyUp, tc.code, 0, false, true)
				check(cgEventKeyUp, tc.code, 0, false, false)
			}
			assertKinds(t, q.queue, Down, Up)
			for _, kind := range []uint32{cgEventTapDisabledTimeout, cgEventTapDisabledUser} {
				enabled = nil
				d.nativeCallback(kind, 0)
				if len(enabled) != 1 || !enabled[0] {
					t.Fatal("tap stayed disabled")
				}
				assertKinds(t, q.queue, Reset)
			}
		})
	}
}

func TestKeyboardActiveTapCreationFailure(t *testing.T) {
	// Reject creation before any run loop or native permission access.
	created := false
	api := &listenerAPI{tapCreate: func(location, position int32, options uint32, mask uint64, callback, _ uintptr) uintptr {
		created = true
		keys := uint64(1<<cgEventFlagsChanged | 1<<cgEventKeyDown | 1<<cgEventKeyUp)
		if location != cgEventTapSession || position != 0 || options != 0 || mask&keys != keys || callback != 42 {
			t.Fatalf("tap location=%d position=%d options=%d mask=%x callback=%d", location, position, options, mask, callback)
		}
		return 0
	}, callback: 42}
	d := &darwinListener{api: api, done: make(chan struct{})}
	ready := make(chan error, 1)
	d.runTap(ready)
	if !created || <-ready == nil {
		t.Fatal("tap creation failure was not propagated")
	}
	select {
	case <-d.done:
	default:
		t.Fatal("failed tap still running")
	}
}

func TestKeyboardSavedOverlap(t *testing.T) {
	if !NamedOverlap("right_alt", "Option") || NamedOverlap("right_alt", "unknown") || Overlaps("right_alt", nil, flagOption) {
		t.Fatal("missing or ambiguous shortcut")
	}
	for _, tc := range []struct {
		key   string
		code  uint16
		flags uint64
		want  bool
	}{
		{"right_alt", 61, 0, true}, {"left_alt", 61, 0, false}, {"alt", 61, 0, true},
		{"right_alt+space", 61, 0, true}, {"right_alt", 49, flagOption | deviceRightOption, true},
		{"right_alt", 49, flagOption | deviceLeftOption, false}, {"shift+meta+c", 8, flagCommand | flagShift, true},
		{"meta+c", 8, flagShift | flagCommand, false}, {"meta+c", 8, flagCommand | 4096, false}, {"fn", 63, 0, true},
	} {
		if ok := Overlaps(tc.key, []uint16{tc.code}, tc.flags); ok != tc.want {
			t.Errorf("%+v", tc)
		}
	}
}
