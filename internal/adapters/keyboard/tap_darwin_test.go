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
