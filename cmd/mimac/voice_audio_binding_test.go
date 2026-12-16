package main

import (
	"errors"
	"reflect"
	"testing"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
)

func TestVoiceAudioBindingMapsVerifiedActionContracts(t *testing.T) {
	tests := []struct {
		name    string
		trigger bridge.ActionTrigger
		request bridge.TargetRequest
		release bridge.TargetRequest
		policy  bridge.EndPolicy
	}{
		{name: "hold start finish", trigger: bridge.ActionHold, request: bridge.RequestStart, release: bridge.RequestFinish, policy: bridge.PolicyAfterDrain},
		{name: "tap toggle", trigger: bridge.ActionTap, request: bridge.RequestToggle, release: bridge.RequestNone, policy: bridge.PolicyToggle},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := voiceAudioTestPlan(t, test.trigger, test.request, test.release, "RightCommand")
			binding, err := voiceAudioBindingForAction(plan)
			if err != nil || binding.Policy() != test.policy || !reflect.DeepEqual(binding.Keys(), []bridge.Key{"RightCommand"}) {
				t.Fatalf("binding=%+v err=%v", binding, err)
			}
		})
	}
	unsupported := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestNone, "F5")
	if _, err := voiceAudioBindingForAction(unsupported); err == nil {
		t.Fatal("unsupported control contract was mapped to an audio binding")
	}
}

func TestVoiceAudioHoldRunsThroughCoreDrainBeforeTargetKeyUp(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, order := newVoiceAudioTestCoordinator(t, plan)
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)

	session := d.core.Snapshot().Session
	if !d.core.Snapshot().HasSession || session.Binding.Policy() != bridge.PolicyAfterDrain || !reflect.DeepEqual(session.Binding.Keys(), []bridge.Key{"RightCommand"}) {
		t.Fatalf("session did not freeze hold binding: %+v", d.core.Snapshot())
	}
	if err := d.step(bridge.SourcePrepared(session.Token, "fake-source")); err != nil {
		t.Fatal(err)
	}
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
	if !d.core.Snapshot().HasSession || d.core.Snapshot().Session.Phase != bridge.PhaseDraining {
		t.Fatalf("physical release did not wait for source drain: %+v", d.core.Snapshot())
	}
	if err := d.step(bridge.SourceDrained(session.Token)); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"keys:[KeyDownEffect]",
		"audio:PrepareSourceEffect",
		"audio:OpenGateEffect",
		"audio:StopSourceEffect",
		"keys:[KeyUpEffect]",
		"audio:CloseGateEffect",
		"audio:DisposeResourceEffect",
	}
	if !reflect.DeepEqual(*order, want) {
		t.Fatalf("full voice hold effect order = %v, want %v", *order, want)
	}
	snapshot := d.core.Snapshot()
	if snapshot.HasSession || len(snapshot.HeldKeys) != 0 || len(snapshot.PressedButtons) != 0 {
		t.Fatalf("drained hold left core resources: %+v", snapshot)
	}
}

func TestVoiceAudioToggleStartsAndFinishesOnlyAtCoreBoundaries(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "RightOption")
	d, device, order := newVoiceAudioTestCoordinator(t, plan)
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
	session := d.core.Snapshot().Session
	if !d.core.Snapshot().HasSession || session.Binding.Policy() != bridge.PolicyToggle {
		t.Fatalf("toggle session not configured: %+v", d.core.Snapshot())
	}
	if err := d.step(bridge.SourcePrepared(session.Token, "fake-source")); err != nil {
		t.Fatal(err)
	}
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
	if err := d.step(bridge.SourceDrained(session.Token)); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"keys:[TargetTapEffect]",
		"audio:PrepareSourceEffect",
		"audio:OpenGateEffect",
		"audio:StopSourceEffect",
		"keys:[TargetTapEffect]",
		"audio:CloseGateEffect",
		"audio:DisposeResourceEffect",
	}
	if !reflect.DeepEqual(*order, want) {
		t.Fatalf("full voice toggle effect order = %v, want %v", *order, want)
	}
	taps := voiceAudioTargetTaps(d.sink.(*routedEffectsKeySink))
	if len(taps) != 2 || !reflect.DeepEqual(taps[0], []bridge.Key{"RightOption"}) || !reflect.DeepEqual(taps[1], []bridge.Key{"RightOption"}) {
		t.Fatalf("target toggle taps = %v", taps)
	}
}

func TestVoiceAudioToggleCancellationDoesNotSendASecondToggle(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "RightOption")
	d, device, _ := newVoiceAudioTestCoordinator(t, plan)
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
	session := d.core.Snapshot().Session
	if err := d.step(bridge.SourcePrepared(session.Token, "fake-source")); err != nil {
		t.Fatal(err)
	}
	if err := d.step(bridge.SourceFailed(session.Token)); err != nil {
		t.Fatal(err)
	}
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
	taps := voiceAudioTargetTaps(d.sink.(*routedEffectsKeySink))
	if len(taps) != 1 || !reflect.DeepEqual(taps[0], []bridge.Key{"RightOption"}) {
		t.Fatalf("cancellation blindly toggled target again: %v", taps)
	}
	if d.core.Snapshot().HasSession || !reflect.DeepEqual(d.core.Snapshot().RecoveryKeys, []bridge.Key{"RightOption"}) {
		t.Fatalf("toggle cancellation did not retire into recovery: %+v", d.core.Snapshot())
	}
}

func TestVoiceAudioUnavailableOrRejectedStaysObserved(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	for _, test := range []struct {
		name        string
		audioAbsent bool
		reject      bool
	}{
		{name: "audio sink absent", audioAbsent: true},
		{name: "binding rejected", reject: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			d, device, _ := newVoiceAudioTestCoordinator(t, plan)
			if test.audioAbsent {
				d.audio = nil
			}
			bindingCalls := 0
			d.voiceAudioBinding = func(got bridge.ActionPlan) (bridge.Binding, error) {
				bindingCalls++
				if test.reject {
					return bridge.Binding{}, errors.New("audio binding unavailable")
				}
				return voiceAudioBindingForAction(got)
			}
			press := voiceAudioTestPress(t, device, 1)
			acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
			snapshot := d.core.Snapshot()
			if snapshot.Configured || snapshot.HasSession || len(snapshot.PressedButtons) != 1 || len(d.sink.(*routedEffectsKeySink).batches) != 0 {
				t.Fatalf("unavailable audio unexpectedly started target action: snapshot=%+v keys=%#v", snapshot, d.sink.(*routedEffectsKeySink).batches)
			}
			if d.audio != nil && len(d.audio.(*routedEffectsAudioSink).effects) != 0 {
				t.Fatalf("unavailable audio submitted effects: %#v", d.audio.(*routedEffectsAudioSink).effects)
			}
			if test.audioAbsent && bindingCalls != 0 || test.reject && bindingCalls != 1 {
				t.Fatalf("binding hook calls=%d", bindingCalls)
			}
			acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
			if d.report().Pressed != 0 || d.core.Snapshot().HasSession {
				t.Fatalf("observed unavailable press did not release: %+v", d.core.Snapshot())
			}
		})
	}
}

func TestVoiceAudioPreflightDenialHasNoTargetOrAudioEffects(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, _ := newVoiceAudioTestCoordinator(t, plan)
	preflightCalls, bindingCalls := 0, 0
	d.preflightAction = func(bridge.ActionPlan) error {
		preflightCalls++
		return errors.New("input source mismatch")
	}
	d.voiceAudioBinding = func(bridge.ActionPlan) (bridge.Binding, error) {
		bindingCalls++
		return voiceAudioBindingForAction(plan)
	}
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
	snapshot := d.core.Snapshot()
	if preflightCalls != 1 || bindingCalls != 1 || !snapshot.Configured || snapshot.HasSession || len(snapshot.PressedButtons) != 1 {
		t.Fatalf("preflight denial did not remain observed: calls=%d/%d snapshot=%+v", preflightCalls, bindingCalls, snapshot)
	}
	if len(d.sink.(*routedEffectsKeySink).batches) != 0 || len(d.audio.(*routedEffectsAudioSink).effects) != 0 {
		t.Fatalf("preflight denial emitted target/audio effects: key=%#v audio=%#v", d.sink.(*routedEffectsKeySink).batches, d.audio.(*routedEffectsAudioSink).effects)
	}
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
	if d.report().Pressed != 0 {
		t.Fatalf("denied physical press was not released: %+v", d.report())
	}
}

func TestVoiceAudioRecordingDoesNotResolveOrStartAction(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, _ := newVoiceAudioTestCoordinator(t, plan)
	resolveCalls, preflightCalls, bindingCalls := 0, 0, 0
	d.resolveVoiceAction = func() (bridge.ActionPlan, error) { resolveCalls++; return plan, nil }
	d.preflightAction = func(bridge.ActionPlan) error { preflightCalls++; return nil }
	d.voiceAudioBinding = func(bridge.ActionPlan) (bridge.Binding, error) {
		bindingCalls++
		return voiceAudioBindingForAction(plan)
	}
	press := voiceAudioTestPress(t, device, 1)
	for _, kind := range []devices.EdgeKind{devices.EdgeDown, devices.EdgeUp} {
		accepted, err := d.acceptWhileShortcutRecording(devices.InputEvent{
			State: devices.InputStateConnected, Device: device,
			Edges: []devices.Edge{{Kind: kind, Press: press}},
		})
		if err != nil || !accepted {
			t.Fatalf("recorded edge %d: accepted=%v err=%v", kind, accepted, err)
		}
	}
	if resolveCalls != 0 || preflightCalls != 0 || bindingCalls != 0 || d.report().Pressed != 0 || d.core.Snapshot().HasSession || d.core.Snapshot().Configured {
		t.Fatalf("recording leaked into audio action: resolve=%d preflight=%d binding=%d core=%+v", resolveCalls, preflightCalls, bindingCalls, d.core.Snapshot())
	}
	if len(d.sink.(*routedEffectsKeySink).batches) != 0 || len(d.audio.(*routedEffectsAudioSink).effects) != 0 {
		t.Fatalf("recording sent target/audio effects: keys=%#v audio=%#v", d.sink.(*routedEffectsKeySink).batches, d.audio.(*routedEffectsAudioSink).effects)
	}
}

func TestVoiceAudioConfigureIsPendingUntilFrozenSessionDrains(t *testing.T) {
	first := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	second := voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "RightOption")
	d, device, _ := newVoiceAudioTestCoordinator(t, first)
	current := first
	d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return current, nil }
	firstPress := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, firstPress, devices.EdgeDown)
	firstSession := d.core.Snapshot().Session
	if err := d.step(bridge.SourcePrepared(firstSession.Token, "first-source")); err != nil {
		t.Fatal(err)
	}
	acceptVoiceAudioEdge(t, d, device, firstPress, devices.EdgeUp)

	current = second
	secondPress := voiceAudioTestPress(t, device, 2)
	acceptVoiceAudioEdge(t, d, device, secondPress, devices.EdgeDown)
	snapshot := d.core.Snapshot()
	if !snapshot.HasSession || !snapshot.HasPending || snapshot.Session.Token != firstSession.Token ||
		snapshot.Session.Binding.Policy() != bridge.PolicyAfterDrain || !reflect.DeepEqual(snapshot.Session.Binding.Keys(), []bridge.Key{"RightCommand"}) ||
		snapshot.Pending.Policy() != bridge.PolicyToggle || !reflect.DeepEqual(snapshot.Pending.Keys(), []bridge.Key{"RightOption"}) {
		t.Fatalf("new target contract overwrote active frozen session: %+v", snapshot)
	}
	acceptVoiceAudioEdge(t, d, device, secondPress, devices.EdgeUp)
	if got := countEffectName(d.audio.(*routedEffectsAudioSink).effects, "PrepareSourceEffect"); got != 1 {
		t.Fatalf("second press started another source: PrepareSource count=%d", got)
	}
	if err := d.step(bridge.SourceDrained(firstSession.Token)); err != nil {
		t.Fatal(err)
	}
	snapshot = d.core.Snapshot()
	if snapshot.HasSession || snapshot.HasPending || snapshot.Adopted.Policy() != bridge.PolicyToggle || !reflect.DeepEqual(snapshot.Adopted.Keys(), []bridge.Key{"RightOption"}) {
		t.Fatalf("pending binding was not adopted after drain: %+v", snapshot)
	}
	keys := d.sink.(*routedEffectsKeySink)
	if len(keys.batches) != 2 {
		t.Fatalf("only first frozen hold should write start and finish, got %#v", keys.batches)
	}
	if down, ok := keys.batches[0][0].(bridge.KeyDownEffect); !ok || down.Key != "RightCommand" {
		t.Fatalf("first session key-down changed: %#v", keys.batches[0])
	}
	if up, ok := keys.batches[1][0].(bridge.KeyUpEffect); !ok || up.Key != "RightCommand" {
		t.Fatalf("first session key-up changed: %#v", keys.batches[1])
	}
}

func TestVoiceAudioFreshPressDuringDrainPromotesAfterOldDrainOnce(t *testing.T) {
	first := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	second := voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "RightOption")
	d, device, _ := newVoiceAudioTestCoordinator(t, first)
	current := first
	d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return current, nil }
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
		return deferredAudioRouteIdentity{generation: device.Generation(), toolID: "tool", appPath: "/Applications/tool.app"}, true
	}
	preflightCalls := 0
	d.beforeAudioStart = func() error { preflightCalls++; return nil }

	// Physical up for the old sentence is delivered before the next physical
	// down, but its local receiver drain has not completed yet.
	firstPress := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, firstPress, devices.EdgeDown)
	firstSession := d.core.Snapshot().Session
	if err := d.step(bridge.SourcePrepared(firstSession.Token, "first-source")); err != nil {
		t.Fatal(err)
	}
	acceptVoiceAudioEdge(t, d, device, firstPress, devices.EdgeUp)
	if snapshot := d.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseDraining || len(snapshot.PressedButtons) != 0 {
		t.Fatalf("first up was not retired before the next down: %+v", snapshot)
	}

	current = second
	secondPress := voiceAudioTestPress(t, device, 2)
	acceptVoiceAudioEdge(t, d, device, secondPress, devices.EdgeDown)
	snapshot := d.core.Snapshot()
	if !snapshot.HasSession || snapshot.Session.Token != firstSession.Token || !snapshot.HasDeferredVoice ||
		snapshot.DeferredVoice != secondPress || !snapshot.DeferredVoiceReady {
		t.Fatalf("rapid fresh press was not held behind the old drain: %+v", snapshot)
	}
	if got := countEffectName(d.audio.(*routedEffectsAudioSink).effects, "PrepareSourceEffect"); got != 1 {
		t.Fatalf("rapid press prepared before old SourceDrained: PrepareSource=%d", got)
	}

	if err := d.step(bridge.SourceDrained(firstSession.Token)); err != nil {
		t.Fatal(err)
	}
	preflightCalls = 0
	if !d.resumeDeferredVoice() {
		t.Fatalf("held next press did not promote after old drain: %+v", d.core.Snapshot())
	}
	secondSession := d.core.Snapshot().Session
	if secondSession.Press != secondPress || secondSession.Binding.Policy() != bridge.PolicyToggle || preflightCalls != 1 {
		t.Fatalf("promoted gesture identity/binding/preflight = %+v calls=%d", secondSession, preflightCalls)
	}
	if got := len(voiceAudioTargetTaps(d.sink.(*routedEffectsKeySink))); got != 1 {
		t.Fatalf("toggle start taps after promotion = %d, want exactly one", got)
	}

	if err := d.step(bridge.SourcePrepared(secondSession.Token, "second-source")); err != nil {
		t.Fatal(err)
	}
	acceptVoiceAudioEdge(t, d, device, secondPress, devices.EdgeUp)
	if err := d.step(bridge.SourceDrained(secondSession.Token)); err != nil {
		t.Fatal(err)
	}
	if got := len(voiceAudioTargetTaps(d.sink.(*routedEffectsKeySink))); got != 2 {
		t.Fatalf("toggle start/finish taps = %d, want one pair", got)
	}
	if snapshot := d.core.Snapshot(); snapshot.HasSession || snapshot.HasDeferredVoice || len(snapshot.PressedButtons) != 0 || len(snapshot.HeldKeys) != 0 {
		t.Fatalf("rapid drain sequence left held state: %+v", snapshot)
	}
}

func TestVoiceAudioDeferredPressReleaseBeforeRouteReadyCannotPromote(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, _ := newVoiceAudioTestCoordinator(t, plan)
	ready := false
	d.voiceAudioBinding = func(plan bridge.ActionPlan) (bridge.Binding, error) {
		if !ready {
			return bridge.Binding{}, errAudioSessionResourcesNotReady
		}
		return voiceAudioBindingForAction(plan)
	}
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
		return deferredAudioRouteIdentity{generation: device.Generation(), toolID: "tool", appPath: "/Applications/tool.app"}, true
	}
	if err := d.step(bridge.RouteAvailable(false)); err != nil {
		t.Fatal(err)
	}

	firstPress := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, firstPress, devices.EdgeDown)
	if snapshot := d.core.Snapshot(); !snapshot.HasDeferredVoice || snapshot.DeferredVoice != firstPress || snapshot.DeferredVoiceReady || len(snapshot.PressedButtons) != 1 {
		t.Fatalf("route-unready press was not retained as one held gesture: %+v", snapshot)
	}
	if got := countEffectName(d.audio.(*routedEffectsAudioSink).effects, "PrepareSourceEffect"); got != 0 {
		t.Fatalf("route-unready press prepared audio before readiness: %d", got)
	}

	// The physical up wins the race with both the readiness callback and
	// SourceDrained. It cancels Core ownership and asks the route to discard its
	// unclaimed prepared stream through the existing host callback.
	discardCalls := 0
	d.discardDeferredVoice = func(deferredAudioRouteIdentity) { discardCalls++ }
	acceptVoiceAudioEdge(t, d, device, firstPress, devices.EdgeUp)
	if snapshot := d.core.Snapshot(); snapshot.HasDeferredVoice || len(snapshot.PressedButtons) != 0 || d.deferredVoice != nil || discardCalls != 1 {
		t.Fatalf("release did not retire pending gesture/source: snapshot=%+v metadata=%+v discards=%d", snapshot, d.deferredVoice, discardCalls)
	}

	ready = true
	if err := d.step(bridge.RouteAvailable(true)); err != nil {
		t.Fatal(err)
	}
	if d.resumeDeferredVoice() || d.core.Snapshot().HasSession {
		t.Fatalf("ready callback replayed the released press: %+v", d.core.Snapshot())
	}
	if got := countEffectName(d.audio.(*routedEffectsAudioSink).effects, "PrepareSourceEffect"); got != 0 {
		t.Fatalf("released press created a late source: %d", got)
	}

	secondPress := voiceAudioTestPress(t, device, 2)
	acceptVoiceAudioEdge(t, d, device, secondPress, devices.EdgeDown)
	if snapshot := d.core.Snapshot(); !snapshot.HasSession || snapshot.Session.Press != secondPress || snapshot.Session.Token.ID() != 1 {
		t.Fatalf("new fresh press did not start independently after cancellation: %+v", snapshot)
	}
}

func TestVoiceAudioDeferredPressIsCancelledWhenTargetIdentityChanges(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, _ := newVoiceAudioTestCoordinator(t, plan)
	ready := false
	d.voiceAudioBinding = func(plan bridge.ActionPlan) (bridge.Binding, error) {
		if !ready {
			return bridge.Binding{}, errAudioSessionResourcesNotReady
		}
		return voiceAudioBindingForAction(plan)
	}
	identity := deferredAudioRouteIdentity{generation: device.Generation(), toolID: "target-a", appPath: "/Applications/target-a.app"}
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) { return identity, true }
	discardCalls := 0
	d.discardDeferredVoice = func(deferredAudioRouteIdentity) { discardCalls++ }
	if err := d.step(bridge.RouteAvailable(false)); err != nil {
		t.Fatal(err)
	}
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)

	identity = deferredAudioRouteIdentity{generation: device.Generation(), toolID: "target-b", appPath: "/Applications/target-b.app"}
	d.validateDeferredVoice()
	if snapshot := d.core.Snapshot(); snapshot.HasDeferredVoice || len(snapshot.PressedButtons) != 1 || discardCalls != 1 {
		t.Fatalf("target change did not cancel only the pending start: snapshot=%+v discard=%d", snapshot, discardCalls)
	}
	ready = true
	if err := d.step(bridge.RouteAvailable(true)); err != nil {
		t.Fatal(err)
	}
	if d.resumeDeferredVoice() || d.core.Snapshot().HasSession {
		t.Fatalf("changed target received the old held press: %+v", d.core.Snapshot())
	}
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
}

func TestVoiceAudioNilHookKeepsControlOnlyBehavior(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, _ := newVoiceAudioTestCoordinator(t, plan)
	d.voiceAudioBinding = nil
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
	keys := d.sink.(*routedEffectsKeySink)
	if len(keys.batches) != 1 || len(keys.batches[0]) != 1 {
		t.Fatalf("control-only target action did not run: %#v", keys.batches)
	}
	if _, ok := keys.batches[0][0].(bridge.KeyDownEffect); !ok || len(d.audio.(*routedEffectsAudioSink).effects) != 0 {
		t.Fatalf("control-only path unexpectedly changed: keys=%#v audio=%#v", keys.batches, d.audio.(*routedEffectsAudioSink).effects)
	}
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
	if len(keys.batches) != 2 {
		t.Fatalf("control-only hold release was lost: %#v", keys.batches)
	}
}

func newVoiceAudioTestCoordinator(t *testing.T, plan bridge.ActionPlan) (*deviceCoordinator, bridge.Device, *[]string) {
	t.Helper()
	d := newDeviceCoordinator()
	order := []string{}
	d.sink = &routedEffectsKeySink{order: &order}
	d.audio = &routedEffectsAudioSink{order: &order}
	d.voiceButton = "voice"
	d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return plan, nil }
	d.preflightAction = func(bridge.ActionPlan) error { return nil }
	d.voiceAudioBinding = voiceAudioBindingForAction
	device, err := bridge.NewDevice("voice-audio-test", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []bridge.Event{
		bridge.DeviceConnected(device),
		bridge.ScopeAvailable(true),
		bridge.RouteAvailable(true),
	} {
		if err := d.step(event); err != nil {
			t.Fatal(err)
		}
	}
	return d, device, &order
}

func voiceAudioTestPlan(t *testing.T, trigger bridge.ActionTrigger, request, release bridge.TargetRequest, keys ...bridge.Key) bridge.ActionPlan {
	t.Helper()
	plan, err := bridge.NewActionPlan(bridge.ActionSpec{
		ToolID: "voice-doubao", ActionID: "asrShortcut", CandidateRaw: "verified", Revision: 1,
		Scope: bridge.ActionGlobal, Trigger: trigger, Request: request, ReleaseRequest: release,
	}, keys...)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func voiceAudioTestPress(t *testing.T, device bridge.Device, id uint64) bridge.PressToken {
	t.Helper()
	press, err := bridge.NewPressToken(device, "voice", id)
	if err != nil {
		t.Fatal(err)
	}
	return press
}

func acceptVoiceAudioEdge(t *testing.T, d *deviceCoordinator, device bridge.Device, press bridge.PressToken, kind devices.EdgeKind) {
	t.Helper()
	accepted, err := d.accept(devices.InputEvent{
		State: devices.InputStateConnected, Device: device,
		Edges: []devices.Edge{{Kind: kind, Press: press}},
	})
	if err != nil || !accepted {
		t.Fatalf("voice edge %d: accepted=%v err=%v", kind, accepted, err)
	}
}

func voiceAudioTargetTaps(sink *routedEffectsKeySink) [][]bridge.Key {
	var taps [][]bridge.Key
	for _, batch := range sink.batches {
		for _, effect := range batch {
			if tap, ok := effect.(bridge.TargetTapEffect); ok {
				taps = append(taps, tap.Keys())
			}
		}
	}
	return taps
}

func countEffectName(effects []bridge.Effect, name string) int {
	count := 0
	for _, effect := range effects {
		if effectName(effect) == name {
			count++
		}
	}
	return count
}

func TestVoiceAudioBeforeStartRunsOnceBeforeTargetKey(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	d, device, order := newVoiceAudioTestCoordinator(t, plan)
	calls := 0
	d.beforeAudioStart = func() error { calls++; *order = append(*order, "before-start"); return nil }
	press := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeDown)
	acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
	acceptVoiceAudioEdge(t, d, device, voiceAudioTestPress(t, device, 2), devices.EdgeDown)
	if calls != 1 || len(*order) < 3 || (*order)[0] != "before-start" || (*order)[1] != "keys:[KeyDownEffect]" {
		t.Fatalf("preflight order=%v calls=%d", *order, calls)
	}
}

func TestVoiceAudioBeforeStartFailureHasNoTargetEffectsAndCanRetry(t *testing.T) {
	for _, toggle := range []bool{false, true} {
		t.Run(map[bool]string{false: "hold", true: "toggle"}[toggle], func(t *testing.T) {
			plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
			if toggle {
				plan = voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "RightOption")
			}
			d, device, order := newVoiceAudioTestCoordinator(t, plan)
			marker := errors.New("wrong target identity")
			d.beforeAudioStart = func() error { return marker }
			press := voiceAudioTestPress(t, device, 1)
			_, err := d.accept(devices.InputEvent{State: devices.InputStateConnected, Device: device, Edges: []devices.Edge{{Kind: devices.EdgeDown, Press: press}}})
			if !errors.Is(err, marker) {
				t.Fatalf("start error=%v", err)
			}
			s := d.core.Snapshot()
			if s.HasSession || len(s.RecoveryKeys) != 0 || s.OutputFailureID != 0 || len(*order) != 0 {
				t.Fatalf("failed preflight leaked effects: %+v order=%v", s, *order)
			}
			acceptVoiceAudioEdge(t, d, device, press, devices.EdgeUp)
			d.beforeAudioStart = func() error { return nil }
			acceptVoiceAudioEdge(t, d, device, voiceAudioTestPress(t, device, 2), devices.EdgeDown)
			if !d.core.Snapshot().HasSession {
				t.Fatal("new press did not retry")
			}
		})
	}
}
