// [INPUT] Host permission snapshots, persisted preferences and fake remote owners.
// [OUTPUT] Regression coverage for default remote activation and explicit opt-out.
// [POS] Host remote activation tests. Update CLAUDE.md with this contract.
package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/bridge"
)

func remotePermissionSnapshot(input, output permissionGuideAccess) permissionGuideSnapshot {
	return permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideInput, access: input},
		{id: permissionGuidePostEvent, access: output},
	}}
}

func TestRemoteAutoEnableWithGrantedPermissions(t *testing.T) {
	s, factory, _, _ := newPowerPermissionRecoveryShell(t, 1)
	ready := remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	s.remoteState.readPermissions = func() permissionGuideSnapshot { return ready }
	s.refreshRemotePermissions()
	s.refreshRemotePermissions()
	if !s.remoteEnabled() || !s.remoteHasReservation() || factory.starts != 1 || len(factory.reservations) != 1 {
		t.Fatalf("granted launch: enabled=%t reserved=%t starts=%d", s.remoteEnabled(), s.remoteHasReservation(), factory.starts)
	}
}

func TestRemoteAutoEnableAfterPermissionReadback(t *testing.T) {
	s, factory, _, _ := newPowerPermissionRecoveryShell(t)
	for _, output := range []permissionGuideAccess{permissionGuideDenied, permissionGuideUnknown} {
		s.publishPermissionGuideSnapshot(remotePermissionSnapshot(permissionGuideGranted, output))
		if factory.starts != 0 {
			t.Fatalf("started without confirmed device control: %d", factory.starts)
		}
	}
	s.publishPermissionGuideSnapshot(remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted))
	if !s.remoteEnabled() || factory.starts != 1 {
		t.Fatalf("grant readback: enabled=%t starts=%d", s.remoteEnabled(), factory.starts)
	}
}

func TestRemoteAutomaticFailureWaitsForNewPermissionCycle(t *testing.T) {
	s, factory, _, _ := newPowerPermissionRecoveryShell(t)
	factory.failAt[1] = errors.New("HID unavailable")
	ready := remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	s.applyRemotePermissionSnapshot(ready)
	s.applyRemotePermissionSnapshot(remotePermissionSnapshot(permissionGuideUnknown, permissionGuideGranted))
	s.applyRemotePermissionSnapshot(ready)
	if factory.starts != 1 || s.remoteEnabled() {
		t.Fatalf("same permission cycle: starts=%d enabled=%t", factory.starts, s.remoteEnabled())
	}
	s.applyRemotePermissionSnapshot(remotePermissionSnapshot(permissionGuideDenied, permissionGuideGranted))
	s.applyRemotePermissionSnapshot(ready)
	if factory.starts != 2 || !s.remoteEnabled() {
		t.Fatalf("new permission cycle: starts=%d enabled=%t", factory.starts, s.remoteEnabled())
	}
}

func TestRemoteAutoEnableSkipsIsolatedDevelopment(t *testing.T) {
	s, _ := setupRemoteTest(t, func(func(xiaomi.MonitorEvent), *remoteTestMonitor) error {
		t.Fatal("isolated Dev started a HID monitor")
		return nil
	})
	s.isolatedDevelopment = true
	s.applyRemotePermissionSnapshot(remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted))
	if s.remoteEnabled() || s.monitor != nil || s.audioSession != nil || s.liveAudio.connection != nil {
		t.Fatal("isolated Dev acquired a device or audio route")
	}
}

func TestRemoteManualStopSurvivesPermissionRefreshAndRelaunch(t *testing.T) {
	s, factory, queue, _ := newPowerPermissionRecoveryShell(t)
	path := s.preferencesState.path
	legacy := []byte(`{"version":1,"show_in_dock":false}`)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	s.preferencesState.value, err = readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}

	ready := remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	s.applyRemotePermissionSnapshot(ready)
	if !s.remoteEnabled() {
		t.Fatal("legacy preferences should enable by default")
	}
	s.toggleRemote()
	s.applyRemotePermissionSnapshot(ready)
	nextRemoteDispatch(t, queue)
	s.applyRemotePermissionSnapshot(remotePermissionSnapshot(permissionGuideDenied, permissionGuideDenied))
	s.applyRemotePermissionSnapshot(ready)
	if s.remoteEnabled() || factory.starts != 1 {
		t.Fatal("permission refresh revived a manually stopped remote")
	}

	reopened, reopenedFactory, _, _ := newPowerPermissionRecoveryShell(t)
	reopened.preferencesState.path = path
	reopened.preferencesState.value, err = readHostPreferences(path)
	if err != nil || !reopened.preferencesState.value.RemoteManuallyDisabled {
		t.Fatalf("load opt-out: disabled=%t error=%v", reopened.preferencesState.value.RemoteManuallyDisabled, err)
	}
	reopened.applyRemotePermissionSnapshot(ready)
	if reopened.remoteEnabled() || reopenedFactory.starts != 0 {
		t.Fatal("relaunch ignored saved opt-out")
	}
	reopened.toggleRemote()
	if !reopened.remoteEnabled() || reopenedFactory.starts != 1 {
		t.Fatal("explicit enable did not immediately start the remote")
	}
	saved, err := readHostPreferences(path)
	if err != nil || saved.RemoteManuallyDisabled {
		t.Fatalf("explicit enable did not clear saved opt-out: disabled=%t error=%v", saved.RemoteManuallyDisabled, err)
	}
}

func TestRemoteAutomaticEnableDefersWhileBusy(t *testing.T) {
	s, factory, _, _ := newPowerPermissionRecoveryShell(t)
	ready := remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	s.remoteState.reserveInFlight = true
	s.applyRemotePermissionSnapshot(ready)
	if factory.starts != 0 {
		t.Fatal("permission readback started a concurrent takeover")
	}
	s.remoteState.reserveInFlight = false
	s.applyRemotePermissionSnapshot(ready)
	if !s.remoteEnabled() || factory.starts != 1 {
		t.Fatal("busy readback consumed the next safe attempt")
	}
}

func TestRemotePermissionRefreshPreservesActiveVoiceSession(t *testing.T) {
	s, factory, _, _ := newPowerPermissionRecoveryShell(t, 1)
	ready := remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	s.applyRemotePermissionSnapshot(ready)
	if err := s.plugins.Enable(outputPlugin); err != nil {
		t.Fatal(err)
	}
	d := s.coordinator
	if err := d.step(bridge.RouteAvailable(true)); err != nil {
		t.Fatal(err)
	}
	d.audio = &routedEffectsAudioSink{}
	d.voiceButton = "voice-button"
	plan := voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "Option")
	d.resolveLocalVoice = func() (bridge.Binding, bool, error) { return bridge.Binding{}, false, nil }
	d.resolveVoiceAction = func() (bridge.ActionPlan, error) { return plan, nil }
	d.voiceAudioBinding = voiceAudioBindingForAction
	event := connectedEvent(t, 1)
	state := d.core.Snapshot()
	device, err := bridge.NewDevice(state.DeviceID, state.Generation)
	if err != nil {
		t.Fatal(err)
	}
	press, err := bridge.NewPressToken(device, d.voiceButton, 1)
	if err != nil {
		t.Fatal(err)
	}
	event.Device = device
	event.Edges = []xiaomi.Edge{{Kind: xiaomi.EdgeDown, Press: press}}
	s.handleDeviceEvent(event)
	before := d.core.Snapshot()
	if !before.HasSession {
		t.Fatal("fixture did not start a voice session")
	}
	s.applyRemotePermissionSnapshot(ready)
	after := d.core.Snapshot()
	if !after.HasSession || after.Session.Token != before.Session.Token ||
		after.Session.Phase != before.Session.Phase || factory.starts != 1 || len(factory.reservations) != 1 {
		t.Fatal("permission refresh restarted an active remote or changed its voice session")
	}
}

func TestRemoteAudioWaitsForBluetoothGrantWithoutOpeningTransport(t *testing.T) {
	s, _ := liveHostFixture(t, nil)
	s.deviceProfiles[0].UsesBluetoothAudio = true
	granted := false
	s.liveAudio.bluetoothAuthorized = func() bool { return granted }
	started := make(chan struct{}, 1)
	s.liveAudio.factory = func(context.Context, uint64, string) (liveAudioRoute, error) {
		started <- struct{}{}
		return newLiveAudioConnectionTestRoute(), nil
	}
	s.refreshLiveAudio()
	if !s.remoteEnabled() || s.audioSession != nil || s.liveAudio.connection != nil ||
		!errors.Is(s.liveAudio.audioFailure, atvv.ErrBluetoothPermission) {
		t.Fatal("missing Bluetooth permission did not leave HID running and audio deferred")
	}
	granted = true
	s.reconcileRemotePermissions(permissionGuideSnapshot{})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("Bluetooth readback did not prepare the existing audio route")
	}
}

func TestRemoteAutomaticEnableIsFencedDuringStart(t *testing.T) {
	ready := remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	var s *shell
	starts := 0
	s, _ = setupRemoteTest(t, func(func(xiaomi.MonitorEvent), *remoteTestMonitor) error {
		starts++
		s.applyRemotePermissionSnapshot(remotePermissionSnapshot(permissionGuideDenied, permissionGuideGranted))
		s.applyRemotePermissionSnapshot(ready)
		if s.remoteState.err != nil {
			t.Fatalf("permission readback reentered the runtime: %v", s.remoteState.err)
		}
		return errors.New("HID unavailable")
	})
	s.applyRemotePermissionSnapshot(ready)
	s.applyRemotePermissionSnapshot(ready)
	if starts != 1 {
		t.Fatalf("reentrant readback reset the current attempt: starts=%d", starts)
	}
}
