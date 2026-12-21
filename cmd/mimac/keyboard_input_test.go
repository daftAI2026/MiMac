// [INPUT] Synthetic keyboard edges and an isolated host.
// [OUTPUT] Admission and cancellation at the device boundary.
// [POS] No native listener or microphone.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

func (f *micFixture) keyboardEdge(t *testing.T, kind keyboard.Kind, ms int) {
	t.Helper()
	testutil.NoError(t, f.handleKeyboard(keyboard.Event{Kind: kind, At: time.Unix(1, 0).Add(time.Duration(ms) * time.Millisecond)}))
}

func (f *micFixture) bindKeyboard(t *testing.T) {
	t.Helper()
	device, err := bridge.NewDevice(keyboard.ProfileID, 11)
	testutil.NoError(t, err)
	f.route.device = device
	f.press = voiceAudioTestPress(t, device, 1)
	f.keyboardInput = keyboardInput{device: device, uid: f.route.uid, gesture: keyboard.Gesture{Mode: keyboard.HoldOrTapLock}}
}

func TestKeyboardNoImplicitActivation(t *testing.T) {
	s := &shell{}
	testutil.NoError(t, s.setupPluginsWith(nil))
	defer s.plugins.Close()
	if s.keyboardSettings().Intent != inputIntentOff || s.keyboardSettings().KeycapStyle != "lowprofile" || s.keyboardSettings().Source != "auto" || s.plugins.Active(keyboard.ProfileID) {
		t.Fatal("unexpected keyboard defaults")
	}
	s.bindings = emptyInputBindings()
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.mappingLoadFailed = true
	if s.keyboardSettings().Intent != inputIntentOff {
		t.Fatal("untrusted activation")
	}
}

func TestKeyboardPermissionActionsAreExplicit(t *testing.T) {
	requests := 0
	for _, access := range []permissionGuideAccess{permissionGuideGranted, permissionGuideRestricted, permissionGuideDenied, permissionGuideNotDetermined} {
		runPermissionGuideGrant(permissionGuideMicrophone, access, func(permissionGuideID) { requests++ }, func() permissionGuideAccess { return access }, func(permissionGuideID) {})
	}
	if requests != 1 {
		t.Fatalf("unexpected microphone requests %d", requests)
	}
	if permissionGuideAllowsAppDrag(permissionGuideMicrophone) {
		t.Fatal("microphone authorization must use its explicit action, not application drag")
	}
}
func TestKeyboardBindingRoundTripAndBadFile(t *testing.T) {
	s := &shell{}
	s.inputBindingsPath = t.TempDir() + "/input-bindings.json"
	s.bindings = emptyInputBindings()
	k := s.keyboardSettings()
	k.KeycapStyle = "pbt"
	k.Source = "hardware UID"
	k.Trigger = "left_alt+space"
	k.Gesture = keyboard.DoubleTapLock
	k.Intent = inputIntentOn
	testutil.NoError(t, s.saveKeyboardSettings(k))
	v, err := readInputBindings(s.inputBindingsPath)
	testutil.NoError(t, err)
	s.bindings = v
	if got := s.keyboardSettings(); got != k {
		t.Fatalf("got %+v", got)
	}
	for _, change := range []func(*keyboardSettings){
		func(k *keyboardSettings) { k.Trigger = "61" },
		func(k *keyboardSettings) { k.Gesture = "press" },
		func(k *keyboardSettings) { k.KeycapStyle = "unknown" },
		func(k *keyboardSettings) { k.Source = " " },
	} {
		broken := k
		change(&broken)
		if err := s.saveKeyboardSettings(broken); err == nil {
			t.Fatal("accepted bad binding")
		}
	}
	v, err = readInputBindings(s.inputBindingsPath)
	testutil.NoError(t, err)
	if v.Revision != 1 || s.keyboardSettings() != k {
		t.Fatal("invalid edit corrupted settings")
	}
}

func TestKeyboardCandidateCannotDisplaceRemoteOrReuseItsBinding(t *testing.T) {
	s := &shell{}
	testutil.NoError(t, s.setupPluginsWith(nil))
	defer s.plugins.Close()
	d := s.coordinator
	order := []string{}
	d.audio = &routedEffectsAudioSink{order: &order}
	remote, err := bridge.NewDevice("remote", 1)
	testutil.NoError(t, err)
	kb, err := bridge.NewDevice(keyboard.ProfileID, 1)
	testutil.NoError(t, err)
	s.keyboardInput = keyboardInput{device: kb, uid: "pinned", gesture: keyboard.Gesture{Mode: keyboard.HoldOrTapLock}}
	for _, e := range []bridge.Event{bridge.DeviceConnected(remote), bridge.DeviceConnected(kb), bridge.RouteAvailable(true), bridge.VoiceBeganWithBinding(voiceAudioTestPress(t, remote, 1), bridge.NewAudioBinding())} {
		testutil.NoError(t, d.step(e))
	}
	token := d.core.Snapshot().Session.Token
	testutil.NoError(t, d.step(bridge.SourcePrepared(token, "remote-source")))
	now := time.Now()
	for i, kind := range []keyboard.Kind{keyboard.Down, keyboard.Up, keyboard.Escape, keyboard.Reset} {
		err := s.handleKeyboard(keyboard.Event{Kind: kind, At: now.Add(time.Duration(i) * time.Millisecond)})
		if (err != nil) != (kind == keyboard.Up) {
			t.Fatalf("edge %d error %v", kind, err)
		}
	}
	testutil.NoError(t, d.step(bridge.DeviceDisconnected(kb)))
	if st := d.core.Snapshot(); st.Session.Token != token || st.Session.Phase != bridge.PhaseCapturing || st.HasDeferredVoice || len(order) != 2 {
		t.Fatalf("keyboard displaced remote: %+v", st)
	}
}

func TestKeyboardPermissionReadbackTracksRequestedCapability(t *testing.T) {
	s := &shell{}
	s.permissionGuideNativeRequest = permissionGuideMicrophone
	s.finishPermissionGuideNativeRequest(permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideBluetooth, access: permissionGuideNotDetermined},
		{id: permissionGuideMicrophone, access: permissionGuideGranted},
	}})
	if s.permissionGuideNativeRequest != 0 {
		t.Fatal("unrelated capability retained microphone request")
	}
}
