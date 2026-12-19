package bridge

import (
	"reflect"
	"testing"
)

func TestDevicesKeepIndependentConnectionsAndPressWatermarks(t *testing.T) {
	core, a := setupCore(t, mustBinding(t, PolicyAudio))
	b := mustDevice(t, "remote-b", 7)
	mustStep(t, core, DeviceConnected(b))

	aPress := mustPress(t, a, "voice", 7)
	bPress := mustPress(t, b, "voice", 7)
	mustStep(t, core, ObservedBegan(aPress))
	mustStep(t, core, ObservedBegan(bPress))
	if got := mustStep(t, core, ObservedBegan(mustPress(t, a, "late", 6))); len(got) != 0 {
		t.Fatalf("device A replay below its watermark was accepted: %#v", got)
	}
	bNext := mustPress(t, b, "next", 8)
	mustStep(t, core, ObservedBegan(bNext))
	mustStep(t, core, OrdinaryEnded(bNext))

	if got, want := core.ConnectedDevices(), []Device{a, b}; !reflect.DeepEqual(got, want) {
		t.Fatalf("connected devices = %v, want stable order %v", got, want)
	}
	if got := core.Snapshot().PressedButtons; !reflect.DeepEqual(got, []PressToken{aPress, bPress}) {
		t.Fatalf("global snapshot omitted a device's active press: %v", got)
	}
	aSnapshot := core.SnapshotForDevice(a.ID())
	bSnapshot := core.SnapshotForDevice(b.ID())
	if aSnapshot.Generation != 1 || aSnapshot.LastPressID != 7 || !reflect.DeepEqual(aSnapshot.PressedButtons, []PressToken{aPress}) {
		t.Fatalf("device A snapshot = %+v", aSnapshot)
	}
	if bSnapshot.Generation != 7 || bSnapshot.LastPressID != 8 || !reflect.DeepEqual(bSnapshot.PressedButtons, []PressToken{bPress}) {
		t.Fatalf("device B snapshot = %+v", bSnapshot)
	}
}

func TestReconnectAndLateDisconnectOnlyRetireTheirDevice(t *testing.T) {
	a7 := mustDevice(t, "remote-a", 7)
	core, err := NewCore(mustBinding(t, PolicyAfterDrain, "space"))
	if err != nil {
		t.Fatal(err)
	}
	mustStep(t, core, DeviceConnected(a7))
	mustStep(t, core, RouteAvailable(true))
	mustStep(t, core, ScopeAvailable(true))
	aPress := mustPress(t, a7, "voice", 1)
	aToken := prepareToken(t, mustStep(t, core, VoiceBegan(aPress)))
	mustStep(t, core, SourcePrepared(aToken, "a-source"))

	b7 := mustDevice(t, "remote-b", 7)
	b8 := mustDevice(t, "remote-b", 8)
	mustStep(t, core, DeviceConnected(b7))
	mustStep(t, core, DeviceConnected(b8))
	bPress := mustPress(t, b8, "ordinary", 1)
	if got := keyTransitions(mustStep(t, core, OrdinaryBegan(bPress, "space"))); len(got) != 0 {
		t.Fatalf("shared key was pressed twice while A owned it: %v", got)
	}
	if got := keyTransitions(mustStep(t, core, DeviceDisconnected(a7))); len(got) != 0 {
		t.Fatalf("disconnecting A released B's shared key: %v", got)
	}
	if snapshot := core.SnapshotForDevice(b8.ID()); !snapshot.Connected || snapshot.Generation != b8.Generation() || !reflect.DeepEqual(snapshot.PressedButtons, []PressToken{bPress}) || snapshot.HasSession {
		t.Fatalf("A's delayed disconnect damaged B: %+v", snapshot)
	}
	if got := keyTransitions(mustStep(t, core, OrdinaryEnded(bPress))); !reflect.DeepEqual(got, []string{"up:space"}) {
		t.Fatalf("B did not release the final shared key owner: %v", got)
	}

	bVoice := mustPress(t, b8, "voice", 2)
	bToken := prepareToken(t, mustStep(t, core, VoiceBeganWithBinding(bVoice, mustBinding(t, PolicyAudio))))
	if bToken.ID() != aToken.ID()+1 {
		t.Fatalf("session IDs are not global and monotonic: A=%d B=%d", aToken.ID(), bToken.ID())
	}
	mustStep(t, core, SourcePrepared(bToken, "b-source"))
	a8 := mustDevice(t, a7.ID(), 8)
	mustStep(t, core, DeviceConnected(a8))
	if got := mustStep(t, core, DeviceDisconnected(a7)); len(got) != 0 {
		t.Fatalf("late disconnect from A generation 7 had effects: %#v", got)
	}
	if snapshot := core.Snapshot(); !snapshot.HasSession || snapshot.Session.Token != bToken || snapshot.Session.Press != bVoice {
		t.Fatalf("A reconnect or stale disconnect cancelled B's session: %+v", snapshot)
	}
	if got := mustStep(t, core, DeviceDisconnected(a8)); len(got) != 0 || !core.Snapshot().HasSession {
		t.Fatalf("disconnecting idle A affected B: effects=%#v snapshot=%+v", got, core.Snapshot())
	}
}

func TestSharedLeasesSurviveOneDevicesGenerationReplacement(t *testing.T) {
	core, a1 := setupCore(t, mustBinding(t, PolicyAudio))
	b := mustDevice(t, "remote-b", 1)
	mustStep(t, core, DeviceConnected(b))
	pressA := mustPress(t, a1, "ordinary", 1)
	pressB := mustPress(t, b, "ordinary", 1)
	if got := keyTransitions(mustStep(t, core, OrdinaryBegan(pressA, "space"))); !reflect.DeepEqual(got, []string{"down:space"}) {
		t.Fatalf("A key down = %v", got)
	}
	if got := keyTransitions(mustStep(t, core, OrdinaryBegan(pressB, "space"))); len(got) != 0 {
		t.Fatalf("B duplicated the shared key down: %v", got)
	}

	a2 := mustDevice(t, a1.ID(), 2)
	if got := keyTransitions(mustStep(t, core, DeviceConnected(a2))); len(got) != 0 {
		t.Fatalf("A reconnect released B's lease: %v", got)
	}
	newPress := mustPress(t, a2, "ordinary", 1)
	if got := keyTransitions(mustStep(t, core, OrdinaryBegan(newPress, "space"))); len(got) != 0 {
		t.Fatalf("new A generation duplicated B's shared key down: %v", got)
	}
	if got := keyTransitions(mustStep(t, core, OrdinaryEnded(pressB))); len(got) != 0 {
		t.Fatalf("B release ended while new A still owned the key: %v", got)
	}
	if got := keyTransitions(mustStep(t, core, OrdinaryEnded(newPress))); !reflect.DeepEqual(got, []string{"up:space"}) {
		t.Fatalf("final cross-generation owner did not release: %v", got)
	}
	if got := mustStep(t, core, OrdinaryEnded(pressA)); len(got) != 0 {
		t.Fatalf("old generation release replayed after replacement: %#v", got)
	}
}

func TestFrozenVoiceBindingAdmitsWithoutConfigure(t *testing.T) {
	core := NewUnconfiguredCore()
	device := mustDevice(t, "keyboard", 1)
	mustStep(t, core, DeviceConnected(device))
	mustStep(t, core, RouteAvailable(true))
	mustStep(t, core, ScopeAvailable(true))
	binding := mustBinding(t, PolicyAfterDrain, "ctrl", "space")
	press := mustPress(t, device, "voice", 1)
	if !core.CanBeginVoiceWithBinding(press, binding) {
		t.Fatal("frozen binding was not admitted on an otherwise ready unconfigured Core")
	}
	effects := mustStep(t, core, VoiceBeganWithBinding(press, binding))
	if !hasEffect[PrepareSourceEffect](effects) || !reflect.DeepEqual(keyTransitions(effects), []string{"down:ctrl", "down:space"}) {
		t.Fatalf("frozen binding effects = %#v", effects)
	}
	snapshot := core.Snapshot()
	if snapshot.Configured || !snapshot.HasSession || snapshot.Session.Press != press || !reflect.DeepEqual(snapshot.Session.Binding.Keys(), binding.Keys()) {
		t.Fatalf("frozen binding was not retained without Configure: %+v", snapshot)
	}
}

func TestDeferredVoiceUsesFrozenBindingWithoutConfigure(t *testing.T) {
	core := NewUnconfiguredCore()
	device := mustDevice(t, "keyboard", 1)
	mustStep(t, core, DeviceConnected(device))
	mustStep(t, core, RouteAvailable(false))
	mustStep(t, core, ScopeAvailable(true))
	binding := mustBinding(t, PolicyAudio)
	press := mustPress(t, device, "voice", 1)
	mustStep(t, core, DeferredVoiceBegan(press, binding))
	mustStep(t, core, VoiceRouteReady(press))
	if core.CanPromoteDeferredVoice(press) {
		t.Fatal("deferred voice promoted while the route was unavailable")
	}
	mustStep(t, core, RouteAvailable(true))
	if !core.CanPromoteDeferredVoice(press) {
		t.Fatalf("frozen deferred binding was not admissible without Configure: %+v", core.Snapshot())
	}
	effects := mustStep(t, core, PromoteDeferredVoice(press))
	if !hasEffect[PrepareSourceEffect](effects) || core.Snapshot().Configured || !core.Snapshot().HasSession {
		t.Fatalf("deferred frozen binding was not promoted: effects=%#v snapshot=%+v", effects, core.Snapshot())
	}
}

func TestCrossDevicePressCannotReplaceOrPreemptDeferredVoice(t *testing.T) {
	core, a := setupCore(t, mustBinding(t, PolicyAfterDrain, "space"))
	b := mustDevice(t, "remote-b", 1)
	mustStep(t, core, DeviceConnected(b))
	first := mustPress(t, a, "voice", 1)
	firstToken := prepareToken(t, mustStep(t, core, VoiceBegan(first)))
	mustStep(t, core, SourcePrepared(firstToken, "first-source"))
	mustStep(t, core, VoiceEnded(first))

	aPending := mustPress(t, a, "voice", 2)
	chosenBinding := mustBinding(t, PolicyAudio)
	mustStep(t, core, DeferredVoiceBegan(aPending, chosenBinding))
	mustStep(t, core, VoiceRouteReady(aPending))
	bPending := mustPress(t, b, "voice", 1)
	mustStep(t, core, DeferredVoiceBegan(bPending, mustBinding(t, PolicyAfterDrain, "option")))
	if snapshot := core.Snapshot(); !snapshot.HasDeferredVoice || snapshot.DeferredVoice != aPending {
		t.Fatalf("device B replaced device A's deferred press: %+v", snapshot)
	}
	mustStep(t, core, OrdinaryEnded(bPending))
	mustStep(t, core, SourceDrained(firstToken))

	bVoice := mustPress(t, b, "voice", 2)
	if core.CanBeginVoiceWithBinding(bVoice, mustBinding(t, PolicyAudio)) {
		t.Fatal("device B was admitted ahead of device A's deferred press")
	}
	if got := mustStep(t, core, VoiceBeganWithBinding(bVoice, mustBinding(t, PolicyAudio))); hasEffect[PrepareSourceEffect](got) {
		t.Fatalf("device B preempted the deferred press: %#v", got)
	}
	if snapshot := core.Snapshot(); !snapshot.HasDeferredVoice || snapshot.DeferredVoice != aPending || snapshot.HasSession {
		t.Fatalf("device B changed deferred state after the drain: %+v", snapshot)
	}
	if !core.CanPromoteDeferredVoice(aPending) {
		t.Fatalf("device A's original deferred press was no longer admissible: %+v", core.Snapshot())
	}
	started := mustStep(t, core, PromoteDeferredVoice(aPending))
	if !hasEffect[PrepareSourceEffect](started) || core.Snapshot().Session.Press != aPending {
		t.Fatalf("device A's frozen deferred press did not start: effects=%#v snapshot=%+v", started, core.Snapshot())
	}
}

func TestLockedSessionStopsByTokenOnceAndLatePressEventsDoNothing(t *testing.T) {
	core, deviceA := setupCore(t, mustBinding(t, PolicyAfterDrain, "space"))
	deviceB := mustDevice(t, "remote-b", 1)
	mustStep(t, core, DeviceConnected(deviceB))
	pressA := mustPress(t, deviceA, "voice", 1)
	token := prepareToken(t, mustStep(t, core, VoiceBegan(pressA)))
	mustStep(t, core, SourcePrepared(token, "a-source"))
	core.state.session.stopOnRelease = false
	if got := mustStep(t, core, VoiceEnded(pressA)); hasEffect[StopSourceEffect](got) || !core.Snapshot().HasSession || len(core.Snapshot().PressedButtons) != 0 {
		t.Fatalf("locked release stopped the session or retained its physical slot: effects=%#v snapshot=%+v", got, core.Snapshot())
	}
	pressB := mustPress(t, deviceB, "voice", 1)
	if got := mustStep(t, core, VoiceEnded(pressB)); hasEffect[StopSourceEffect](got) || !core.Snapshot().HasSession {
		t.Fatalf("another device's Up stopped the locked session: effects=%#v snapshot=%+v", got, core.Snapshot())
	}
	if snapshot := core.SnapshotForDevice(deviceB.ID()); !snapshot.HasSession || snapshot.Session.Token != token {
		t.Fatalf("per-device snapshot hid the shared locked session: %+v", snapshot)
	}
	wrongToken := SessionToken{device: deviceB, id: token.ID()}
	wrongStop := make([]Effect, 0, 2)
	core.requestVoiceStop(wrongToken, &wrongStop)
	if len(wrongStop) != 0 || !core.Snapshot().HasSession {
		t.Fatalf("wrong device token stopped the locked session: effects=%#v snapshot=%+v", wrongStop, core.Snapshot())
	}
	if got := mustStep(t, core, DeviceDisconnected(deviceB)); len(got) != 0 || !core.Snapshot().HasSession {
		t.Fatalf("disconnecting device B cancelled device A's locked session: effects=%#v snapshot=%+v", got, core.Snapshot())
	}

	stop := make([]Effect, 0, 2)
	core.requestVoiceStop(token, &stop)
	if !hasEffect[StopSourceEffect](stop) || core.Snapshot().Session.Phase != PhaseDraining {
		t.Fatalf("token stop did not end the locked session: effects=%#v snapshot=%+v", stop, core.Snapshot())
	}
	duplicate := make([]Effect, 0, 2)
	core.requestVoiceStop(token, &duplicate)
	if len(duplicate) != 0 {
		t.Fatalf("duplicate token stop was not idempotent: %#v", duplicate)
	}
	if got := mustStep(t, core, SourceDrained(token)); !hasEffect[CloseGateEffect](got) || core.Snapshot().HasSession {
		t.Fatalf("locked session did not drain once: effects=%#v snapshot=%+v", got, core.Snapshot())
	}
	late := make([]Effect, 0, 2)
	core.requestVoiceStop(token, &late)
	if len(late) != 0 {
		t.Fatalf("late token stop affected a retired session: %#v", late)
	}
}

func TestDisconnectCancelsLockedSessionByOriginDeviceAndPreservesPeerPress(t *testing.T) {
	core, deviceA := setupCore(t, mustBinding(t, PolicyAfterDrain, "space"))
	deviceB := mustDevice(t, "remote-b", 1)
	mustStep(t, core, DeviceConnected(deviceB))
	pressA := mustPress(t, deviceA, "voice", 1)
	token := prepareToken(t, mustStep(t, core, VoiceBegan(pressA)))
	mustStep(t, core, SourcePrepared(token, "a-source"))
	core.state.session.stopOnRelease = false
	mustStep(t, core, VoiceEnded(pressA))
	pressB := mustPress(t, deviceB, "other", 1)
	mustStep(t, core, ObservedBegan(pressB))

	effects := mustStep(t, core, DeviceDisconnected(deviceA))
	if !hasEffect[CloseGateEffect](effects) || !hasEffect[StopSourceEffect](effects) {
		t.Fatalf("disconnect did not cancel locked session by origin device: %#v", effects)
	}
	if snapshot := core.SnapshotForDevice(deviceB.ID()); !snapshot.Connected || snapshot.HasSession || !reflect.DeepEqual(snapshot.PressedButtons, []PressToken{pressB}) {
		t.Fatalf("disconnecting A damaged B's physical press: %+v", snapshot)
	}
}

func TestPressCancelledCancelsOnlyItsOriginSession(t *testing.T) {
	core, deviceA := setupCore(t, mustBinding(t, PolicyAfterDrain, "space"))
	deviceB := mustDevice(t, "remote-b", 1)
	mustStep(t, core, DeviceConnected(deviceB))
	pressA := mustPress(t, deviceA, "voice", 1)
	tokenA := prepareToken(t, mustStep(t, core, VoiceBegan(pressA)))
	mustStep(t, core, SourcePrepared(tokenA, "a-source"))
	pressB := mustPress(t, deviceB, "voice", 1)
	mustStep(t, core, ObservedBegan(pressB))
	if got := mustStep(t, core, PressCancelled(pressA)); !hasEffect[CloseGateEffect](got) || !hasEffect[StopSourceEffect](got) {
		t.Fatalf("origin cancellation did not cancel the active session: %#v", got)
	}
	if got := mustStep(t, core, VoiceEnded(pressB)); len(got) != 0 || core.Snapshot().HasSession {
		t.Fatalf("device B release affected cancelled device A session: effects=%#v snapshot=%+v", got, core.Snapshot())
	}
}

func TestReceiverStoppedOnlyReleasesShortcutLease(t *testing.T) {
	core, device := setupCore(t, mustBinding(t, PolicyAfterDrain, "space"))
	press := mustPress(t, device, "voice", 1)
	token := prepareToken(t, mustStep(t, core, VoiceBegan(press)))
	mustStep(t, core, SourcePrepared(token, "source"))
	effects := mustStep(t, core, ReceiverStopped(token))
	if !reflect.DeepEqual(keyTransitions(effects), []string{"up:space"}) || hasEffect[StopSourceEffect](effects) || hasEffect[CloseGateEffect](effects) || !core.Snapshot().HasSession {
		t.Fatalf("receiver-stopped semantics changed: effects=%#v snapshot=%+v", effects, core.Snapshot())
	}
}

func TestLockedStopBeforePreparedKeepsDrainUntilTail(t *testing.T) {
	core, device := setupCore(t, mustBinding(t, PolicyAudio))
	press := mustPress(t, device, "voice", 1)
	token := prepareToken(t, mustStep(t, core, VoiceBegan(press)))
	core.state.session.stopOnRelease = false
	if got := mustStep(t, core, VoiceEnded(press)); len(got) != 0 || len(core.Snapshot().PressedButtons) != 0 {
		t.Fatalf("release before receiver acknowledgement: %v", got)
	}
	var effects []Effect
	core.requestVoiceStop(token, &effects)
	core.requestVoiceStop(token, &effects)
	if !reflect.DeepEqual(effects, []Effect{StopSourceEffect{Token: token}}) {
		t.Fatalf("expected one stop during preparation, got %v", effects)
	}
	if got := mustStep(t, core, SourcePrepared(token, "late-ack")); !reflect.DeepEqual(got, []Effect{OpenGateEffect{Token: token}}) || core.Snapshot().Session.Phase != PhaseDraining {
		t.Fatalf("late acknowledgement restarted or closed the stream: %v", got)
	}
	if got := mustStep(t, core, SourceDrained(token)); !hasEffect[CloseGateEffect](got) || core.Snapshot().HasSession {
		t.Fatalf("tail did not settle the original session: %v", got)
	}
}
