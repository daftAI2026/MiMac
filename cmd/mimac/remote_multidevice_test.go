package main

import (
	"os"
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

func TestMonitorStopAndReconnectCannotCloseOtherCapture(t *testing.T) {
	s, monitor := setupRemoteTest(t, func(emit func(xiaomi.MonitorEvent), _ *remoteTestMonitor) error {
		emit(connectedEvent(t, 7))
		return nil
	})
	testutil.NoError(t, s.plugins.Enable(xiaomiPlugin))
	t.Cleanup(func() { testutil.NoError(t, s.plugins.Close()) })
	d := s.coordinator
	order := []string{}
	d.audio = &routedEffectsAudioSink{order: &order}
	b, err := bridge.NewDevice("second-device", 7)
	testutil.NoError(t, err)
	testutil.NoError(t, d.step(bridge.DeviceConnected(b)))
	testutil.NoError(t, d.step(bridge.RouteAvailable(true)))
	testutil.NoError(t, d.step(bridge.Configure(bridge.NewAudioBinding())))
	press := voiceAudioTestPress(t, b, 1)
	testutil.NoError(t, d.step(bridge.VoiceBegan(press)))
	token := d.core.Snapshot().Session.Token
	if token.Device() != b {
		t.Fatal("second device did not get its own connection")
	}
	testutil.NoError(t, d.step(bridge.SourcePrepared(token, "b-source")))
	monitor.emit(connectedEvent(t, 8))
	monitor.emit(disconnectedEvent(t, 7))
	testutil.NoError(t, s.plugins.Disable(xiaomiPlugin))
	if !monitor.closed || d.core.Snapshot().Session.Token != token || d.core.Snapshot().Session.Phase != bridge.PhaseCapturing || len(order) != 2 {
		t.Fatalf("monitor stop touched unrelated session: %v, %+v", order, d.core.Snapshot())
	}
	testutil.NoError(t, d.disconnect())
	if d.core.Snapshot().HasSession {
		t.Fatal("global shutdown left a live session")
	}
}

func TestRemoteToggleWritesIntentWithoutRewritingPreferences(t *testing.T) {
	s, _ := setupRemoteTest(t, func(func(xiaomi.MonitorEvent), *remoteTestMonitor) error { return nil })
	dir := filepath.Dir(s.preferencesState.path)
	s.mappingPath = filepath.Join(dir, "mappings.json")
	legacy := []byte("{\"version\":1}\n")
	testutil.NoError(t, os.WriteFile(s.preferencesState.path, legacy, 0600))
	s.setRemoteManuallyDisabled(true)
	data, err := os.ReadFile(s.preferencesState.path)
	testutil.NoError(t, err)
	if string(data) != string(legacy) {
		t.Error("device intent rewrote legacy preferences")
	}
	if _, err := os.Stat(filepath.Join(dir, "input-bindings.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteSleepPreservesOtherCapture(t *testing.T) {
	s, _, queue := newPowerTestShell(t, 1)
	enablePowerTestRemote(t, s)
	defer s.plugins.Close()
	d := s.coordinator
	var order []string
	d.audio = &routedEffectsAudioSink{order: &order}
	b := otherDevice(t, 7)
	testutil.NoError(t, d.step(bridge.DeviceConnected(b)))
	testutil.NoError(t, d.step(bridge.RouteAvailable(true)))
	testutil.NoError(t, d.step(bridge.VoiceBeganWithBinding(voiceAudioTestPress(t, b, 1), bridge.NewAudioBinding())))
	token := d.core.Snapshot().Session.Token
	testutil.NoError(t, d.step(bridge.SourcePrepared(token, "b-source")))
	s.setPowerSuspended(true)
	nextRemoteDispatch(t, queue)
	state := d.core.SnapshotForDevice(b.ID())
	if !state.Connected || state.Session.Token != token || state.Session.Phase != bridge.PhaseCapturing {
		t.Fatalf("remote sleep retired another device: %+v", state)
	}
}

func TestUnreservedPeerCannotBorrowRemoteReservation(t *testing.T) {
	s, _, queue := newPowerTestShell(t, 1)
	enablePowerTestRemote(t, s)
	defer s.plugins.Close()
	deviceID := s.remoteState.deviceID
	b := otherDevice(t, 1)
	press := voiceAudioTestPress(t, b, 1)
	s.handleDeviceEvent(xiaomi.MonitorEvent{State: xiaomi.MonitorStateConnected, Device: b,
		Edges: []xiaomi.Edge{{Kind: xiaomi.EdgeDown, Press: press}}})
	if s.remoteState.deviceID != deviceID || !s.remoteHasReservation() || len(queue) != 0 ||
		len(s.coordinator.core.SnapshotForDevice(b.ID()).PressedButtons) != 1 {
		t.Fatal("another device changed the reserved monitor")
	}
	s.handleDeviceEvent(xiaomi.MonitorEvent{State: xiaomi.MonitorStateDisconnected, Device: b})
	if !s.remoteHasReservation() || s.remoteState.cleanupInFlight || len(queue) != 0 {
		t.Fatal("foreign disconnect initiated remote cleanup")
	}
}
