package bridge

import (
	"reflect"
	"testing"
)

// This finite admission model covers every route/scope readiness combination
// for each policy. PolicyAudio has no target key chord, so target scope is not
// an admission dependency; all other policies require both inputs.
// The matrix protects the shared rule added for 829affe and extracted in
// 8ffbf28: preflight and VoiceBegan must agree without preflight mutating Core.
func TestVoiceAdmissionReadinessModel(t *testing.T) {
	for _, policy := range []EndPolicy{PolicyExactEdge, PolicyAfterDrain, PolicyToggle, PolicyAudio} {
		for _, routeAvailable := range []bool{false, true} {
			for _, scopeAvailable := range []bool{false, true} {
				var binding Binding
				if policy == PolicyAudio {
					binding = NewAudioBinding()
				} else {
					binding = mustBinding(t, policy, "space")
				}
				core, err := NewCore(binding)
				if err != nil {
					t.Fatal(err)
				}
				device := mustDevice(t, "model-device", 1)
				mustStep(t, core, DeviceConnected(device))
				mustStep(t, core, RouteAvailable(routeAvailable))
				mustStep(t, core, ScopeAvailable(scopeAvailable))
				press := mustPress(t, device, "voice", 1)

				want := routeAvailable && (scopeAvailable || policy == PolicyAudio)
				before := core.Snapshot()
				got := core.CanBeginVoice(press)
				if got != want {
					t.Fatalf("policy=%v route=%t scope=%t: admission=%t, want %t", policy, routeAvailable, scopeAvailable, got, want)
				}
				if after := core.Snapshot(); !reflect.DeepEqual(before, after) {
					t.Fatalf("policy=%v route=%t scope=%t: admission mutated Core", policy, routeAvailable, scopeAvailable)
				}

				effects := mustStep(t, core, VoiceBegan(press))
				if hasEffect[PrepareSourceEffect](effects) != want {
					t.Fatalf("policy=%v route=%t scope=%t: VoiceBegan effects=%#v", policy, routeAvailable, scopeAvailable, effects)
				}
				if !want && len(effects) != 0 {
					t.Fatalf("policy=%v route=%t scope=%t: rejected press had side effects %#v", policy, routeAvailable, scopeAvailable, effects)
				}
			}
		}
	}
}

func TestAudioCompletionIdentityCarriesItsOriginalSession(t *testing.T) {
	device := mustDevice(t, "model-device", 7)
	token := SessionToken{device: device, id: 41}
	for _, test := range []struct {
		name  string
		event Event
		kind  string
	}{
		{"prepared", SourcePrepared(token, "source"), "prepared"},
		{"receiver stopped", ReceiverStopped(token), "receiver_stopped"},
		{"failed", SourceFailed(token), "failed"},
		{"drained", SourceDrained(token), "drained"},
		{"not a completion", VoiceEnded(mustPress(t, device, "voice", 9)), ""},
	} {
		kind, gotToken := AudioEventIdentity(test.event)
		if kind != test.kind {
			t.Errorf("%s identity kind=%q, want %q", test.name, kind, test.kind)
		}
		if test.kind == "" {
			if gotToken != (SessionToken{}) {
				t.Errorf("%s unexpectedly returned a token: %+v", test.name, gotToken)
			}
		} else if gotToken != token {
			t.Errorf("%s identity token=%+v, want %+v", test.name, gotToken, token)
		}
	}
}

// Historical route-drain fixes compose across two sessions: an early receiver
// stop relinquishes only the first session's lease; a held second press freezes
// its own binding and promotes only after the first source drains. Once promoted,
// every permutation of old-session completions must leave the new draining
// session byte-for-byte unchanged. The late prepared resource is the sole
// expected stale effect: dispose it under the old token.
//
// This covers the Core contracts introduced by ae477a4, 71369ee, c5aa022, and
// the stale-event identity carried by 6603576.
func TestPromotedSessionIsInvariantUnderEveryOldCompletionOrder(t *testing.T) {
	staleOrders := []int{0, 1, 2, 3, 4, 5}
	permutations := 0
	for _, releaseBeforePrepared := range []bool{false, true} {
		staleKinds := append([]int(nil), staleOrders...)
		for {
			core, device := setupCore(t, mustBinding(t, PolicyAfterDrain, "space"))
			firstPress := mustPress(t, device, "voice", 1)
			firstToken := prepareToken(t, mustStep(t, core, VoiceBegan(firstPress)))
			if releaseBeforePrepared {
				mustStep(t, core, VoiceEnded(firstPress))
				if got := mustStep(t, core, SourcePrepared(firstToken, "first-resource")); !hasEffect[OpenGateEffect](got) {
					t.Fatalf("late preparation did not open gate for draining session: %#v", got)
				}
			} else {
				mustStep(t, core, SourcePrepared(firstToken, "first-resource"))
			}
			if got := keyTransitions(mustStep(t, core, ReceiverStopped(firstToken))); !reflect.DeepEqual(got, []string{"up:space"}) {
				t.Fatalf("old receiver stop did not release only its shortcut: %v", got)
			}
			if !releaseBeforePrepared {
				mustStep(t, core, VoiceEnded(firstPress))
			}
			if snapshot := core.Snapshot(); !snapshot.HasSession || snapshot.Session.Phase != PhaseDraining || len(snapshot.HeldKeys) != 0 {
				t.Fatalf("first session did not retain source after receiver stop: %+v", snapshot)
			}

			secondBinding := mustBinding(t, PolicyAfterDrain, "option")
			thirdBinding := mustBinding(t, PolicyToggle, "enter")
			secondPress := mustPress(t, device, "voice", 2)
			mustStep(t, core, Configure(secondBinding))
			mustStep(t, core, DeferredVoiceBegan(secondPress, secondBinding))
			mustStep(t, core, Configure(thirdBinding))
			mustStep(t, core, VoiceRouteReady(secondPress))
			if core.CanPromoteDeferredVoice(secondPress) {
				t.Fatal("second session promoted before the first source drained")
			}
			mustStep(t, core, SourceDrained(firstToken))
			if !core.CanPromoteDeferredVoice(secondPress) {
				t.Fatalf("held deferred press was not promotable after drain: %+v", core.Snapshot())
			}
			secondToken := prepareToken(t, mustStep(t, core, PromoteDeferredVoice(secondPress)))
			mustStep(t, core, SourcePrepared(secondToken, "second-resource"))
			if got := keyTransitions(mustStep(t, core, VoiceEnded(secondPress))); len(got) != 0 {
				t.Fatalf("second after-drain lease ended before its own drain: %v", got)
			}
			before := core.Snapshot()
			if !before.HasSession || before.Session.Token != secondToken || before.Session.Binding.Policy() != PolicyAfterDrain ||
				!reflect.DeepEqual(before.Session.Binding.Keys(), []Key{"option"}) || before.Session.Phase != PhaseDraining ||
				!reflect.DeepEqual(before.HeldKeys, []Key{"option"}) || before.HasDeferredVoice {
				t.Fatalf("promotion did not preserve the press-time binding/lease: %+v", before)
			}

			staleEvents := []Event{
				SourcePrepared(firstToken, "late-first-resource"),
				SourceFailed(firstToken),
				SourceDrained(firstToken),
				SessionTimeout(firstToken),
				ReceiverStopped(firstToken),
				VoiceEnded(firstPress),
			}
			for _, kind := range staleKinds {
				got := mustStep(t, core, staleEvents[kind])
				if kind == 0 {
					want := []Effect{DisposeResourceEffect{Token: firstToken, ResourceID: "late-first-resource"}}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("releaseBeforePrepared=%t order=%v stale prepared effects=%#v, want %#v", releaseBeforePrepared, staleKinds, got, want)
					}
				} else if len(got) != 0 {
					t.Fatalf("releaseBeforePrepared=%t order=%v stale callback kind %d touched promoted session: %#v", releaseBeforePrepared, staleKinds, kind, got)
				}
				if after := core.Snapshot(); !reflect.DeepEqual(before, after) {
					t.Fatalf("releaseBeforePrepared=%t order=%v old callback kind %d mutated promoted session: before=%+v after=%+v", releaseBeforePrepared, staleKinds, kind, before, after)
				}
			}
			if got := keyTransitions(mustStep(t, core, SourceDrained(secondToken))); !reflect.DeepEqual(got, []string{"up:option"}) {
				t.Fatalf("releaseBeforePrepared=%t order=%v: own drain did not release the promoted session once: %v", releaseBeforePrepared, staleKinds, got)
			}
			if got := mustStep(t, core, SourceDrained(secondToken)); len(got) != 0 || core.Snapshot().HasSession {
				t.Fatalf("releaseBeforePrepared=%t order=%v: duplicate current drain was not idempotent: effects=%#v state=%+v", releaseBeforePrepared, staleKinds, got, core.Snapshot())
			}
			permutations++
			if !nextBridgeModelPermutation(staleKinds) {
				break
			}
		}
	}
	if permutations != 1440 {
		t.Fatalf("enumerated %d stale callback orders, want 1440", permutations)
	}
}

func nextBridgeModelPermutation(values []int) bool {
	i := len(values) - 2
	for i >= 0 && values[i] >= values[i+1] {
		i--
	}
	if i < 0 {
		return false
	}
	j := len(values) - 1
	for values[j] <= values[i] {
		j--
	}
	values[i], values[j] = values[j], values[i]
	for left, right := i+1, len(values)-1; left < right; left, right = left+1, right-1 {
		values[left], values[right] = values[right], values[left]
	}
	return true
}

// Cancellation retires ownership before any asynchronous completion can be
// trusted. Explore every order of old callbacks after cancellation/re-entry
// across the Core's end policies, cancellation edges, device generations, and
// preparing/capturing/draining phases. The only allowed stale effect is to
// dispose a resource whose preparation arrived after its session was retired.
func TestRetiredSessionCallbacksCannotTouchReenteredSessionModel(t *testing.T) {
	type cancelCase struct {
		name string
		kind string
	}
	cases := []cancelCase{
		{name: "source failure", kind: "failed"},
		{name: "timeout", kind: "timeout"},
		{name: "route loss", kind: "route"},
		{name: "scope loss", kind: "scope"},
		{name: "disconnect and reconnect", kind: "reconnect"},
		{name: "output failure", kind: "output"},
	}
	policies := []EndPolicy{PolicyExactEdge, PolicyAfterDrain, PolicyToggle, PolicyAudio}
	permutations := 0
	for _, policy := range policies {
		for _, cancel := range cases {
			if cancel.kind == "scope" && policy == PolicyAudio {
				// Scope loss is intentionally unrelated to an audio-only route.
				continue
			}
			for _, resourceReady := range []bool{false, true} {
				for _, draining := range []bool{false, true} {
					order := []int{0, 1, 2, 3, 4, 5}
					for {
						core, device := setupCore(t, func() Binding {
							if policy == PolicyAudio {
								return NewAudioBinding()
							}
							return mustBinding(t, policy, "ctrl", "space")
						}())
						oldPress := mustPress(t, device, "voice", 1)
						oldToken := prepareToken(t, mustStep(t, core, VoiceBegan(oldPress)))
						if resourceReady {
							if got := mustStep(t, core, SourcePrepared(oldToken, "old-resource")); !hasEffect[OpenGateEffect](got) {
								t.Fatalf("%s/%v: source did not become ready: %#v", cancel.name, policy, got)
							}
						}

						deviceNow := device
						mustCancelSessionModel(t, core, cancel.kind, oldToken, oldPress)
						if cancel.kind == "reconnect" {
							deviceNow = mustDevice(t, device.ID(), device.Generation()+1)
							mustStep(t, core, DeviceConnected(deviceNow))
						} else {
							mustStep(t, core, VoiceEnded(oldPress))
						}
						if cancel.kind == "route" {
							mustStep(t, core, RouteAvailable(true))
						}
						if cancel.kind == "scope" {
							mustStep(t, core, ScopeAvailable(true))
						}
						if policy == PolicyToggle {
							mustStep(t, core, ConfirmToggleIdle("ctrl", "space"))
						}
						if snap := core.Snapshot(); snap.HasSession || len(snap.HeldKeys) != 0 || snap.OutputFailureID != 0 {
							t.Fatalf("%s/%v: old ownership survived cancellation: %+v", cancel.name, policy, snap)
						}

						newPressID := uint64(2)
						if cancel.kind == "reconnect" {
							newPressID = 1 // Press IDs restart only inside the new generation.
						}
						newPress := mustPress(t, deviceNow, "voice", newPressID)
						newEffects := mustStep(t, core, VoiceBegan(newPress))
						if !hasEffect[PrepareSourceEffect](newEffects) {
							t.Fatalf("%s/%v: fresh press did not start: effects=%#v state=%+v", cancel.name, policy, newEffects, core.Snapshot())
						}
						newToken := prepareToken(t, newEffects)
						if newToken == oldToken {
							t.Fatalf("%s/%v: re-entry reused retired token %+v", cancel.name, policy, newToken)
						}
						mustStep(t, core, SourcePrepared(newToken, "new-resource"))
						if draining {
							mustStep(t, core, VoiceEnded(newPress))
						}
						before := core.Snapshot()
						staleEvents := []Event{
							SourcePrepared(oldToken, "late-resource"),
							SourceFailed(oldToken),
							SourceDrained(oldToken),
							SessionTimeout(oldToken),
							ReceiverStopped(oldToken),
							VoiceEnded(oldPress),
						}
						for _, callback := range order {
							got := mustStep(t, core, staleEvents[callback])
							if callback == 0 {
								want := []Effect{DisposeResourceEffect{Token: oldToken, ResourceID: "late-resource"}}
								if !reflect.DeepEqual(got, want) {
									t.Fatalf("%s/%v ready=%t draining=%t order=%v: late prepare effects=%#v, want %#v", cancel.name, policy, resourceReady, draining, order, got, want)
								}
							} else if len(got) != 0 {
								t.Fatalf("%s/%v ready=%t draining=%t order=%v callback=%d touched current state: %#v", cancel.name, policy, resourceReady, draining, order, callback, got)
							}
							if after := core.Snapshot(); !reflect.DeepEqual(before, after) {
								t.Fatalf("%s/%v ready=%t draining=%t order=%v callback=%d mutated reentered session: before=%+v after=%+v", cancel.name, policy, resourceReady, draining, order, callback, before, after)
							}
						}
						if !draining {
							mustStep(t, core, VoiceEnded(newPress))
						}
						mustStep(t, core, SourceDrained(newToken))
						if after := core.Snapshot(); after.HasSession || len(after.HeldKeys) != 0 || len(after.PressedButtons) != 0 {
							t.Fatalf("%s/%v ready=%t draining=%t: own completion did not release current ownership: %+v", cancel.name, policy, resourceReady, draining, after)
						}
						permutations++
						if !nextBridgeModelPermutation(order) {
							break
						}
					}
				}
			}
		}
	}
	if permutations != 66240 {
		t.Fatalf("enumerated %d stale callback orders, want 66240", permutations)
	}
}

func mustCancelSessionModel(t *testing.T, core *Core, kind string, token SessionToken, press PressToken) {
	t.Helper()
	switch kind {
	case "failed":
		mustStep(t, core, SourceFailed(token))
	case "timeout":
		mustStep(t, core, SessionTimeout(token))
	case "route":
		mustStep(t, core, RouteAvailable(false))
	case "scope":
		mustStep(t, core, ScopeAvailable(false))
	case "reconnect":
		mustStep(t, core, DeviceDisconnected(press.Device()))
	case "output":
		mustStep(t, core, OutputFailed(1))
		mustStep(t, core, OutputRecovered(1))
	default:
		t.Fatalf("unknown cancellation model edge %q", kind)
	}
}
