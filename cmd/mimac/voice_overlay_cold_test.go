package main

import (
	"errors"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"path/filepath"
	"testing"
)

func TestVoiceOverlayColdStartConnected(t *testing.T) {
	for _, variant := range []string{"connected", "late", "rollback", "stop_failure"} {
		t.Run(variant, func(t *testing.T) {
			var s *shell
			failure := errors.New("monitor failure")
			var monitor *remoteTestMonitor
			s, monitor = setupRemoteTest(t, func(event func(xiaomi.MonitorEvent), m *remoteTestMonitor) error {
				if variant != "late" {
					event(connectedEvent(t, 1))
				}
				if variant == "rollback" {
					return failure
				}
				if variant == "stop_failure" {
					m.closeErr = failure
				}
				return nil
			})
			// The release-ready local tool and fake HID monitor need no Dev handoff.
			prefs := defaultHostPreferences()
			prefs.VoicePresentation = voicePresentationFollowTool
			prefs.DirectVoicePresentation = voicePresentationDotBar
			testutil.NoError(t, saveHostPreferences(s.preferencesState.path, prefs))
			var err error
			s.preferencesState.value, err = readHostPreferences(s.preferencesState.path)
			testutil.NoError(t, err)
			s.toolPreferencesPath = filepath.Join(filepath.Dir(s.preferencesState.path), "tools.json")
			testutil.NoError(t, saveToolPreferences(s.toolPreferencesPath, toolPreferences{Version: 1, Current: localASRToolID, Enabled: []string{localASRToolID}}))
			tools, err := readToolPreferences(s.toolPreferencesPath)
			testutil.NoError(t, err)
			opens, reserved := 0, 0
			s.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) {
				opens++
				return &fakeVoiceOverlay{}, nil
			}
			s.remoteState.reserve = func(string) (remoteVoiceReservation, error) { reserved++; return &remoteTestReservation{}, nil }
			s.restoreVoiceTools(tools, func(string) error { return nil })
			s.applyVoicePresentationSelection()
			s.toggleRemote()
			if variant == "late" {
				monitor.emit(connectedEvent(t, 1))
			}
			check := func() {
				if !s.voicePresentationActive() || s.voiceOverlay.err != nil || s.voiceOverlay.mode != voicePresentationDotBar || opens != 0 || s.window != nil {
					t.Fatalf("mode=%s active=%v err=%v opens=%d", s.voiceOverlay.mode, s.voicePresentationActive(), s.voiceOverlay.err, opens)
				}
			}
			check()
			if variant != "rollback" && (reserved != 1 || !s.remoteHasReservation()) {
				t.Fatalf("reservations=%d", reserved)
			}
			s.closing = true
			err = s.plugins.Close()
			if errors.Is(err, failure) != (variant == "stop_failure") || s.voicePresentationActive() || s.voiceOverlay.err != nil {
				t.Fatalf("shutdown=%v overlay=%v", err, s.voiceOverlay.err)
			}
		})
	}
}

func TestVoiceOverlayResume(t *testing.T) {
	s, factory, queue := newPowerTestShell(t, 1, 2)
	s.currentVoiceTool = localASRToolID
	s.applyVoicePresentationSelection()
	enablePowerTestRemote(t, s)
	s.setPowerSuspended(true)
	s.setPowerSuspended(false)
	pumpPowerDispatches(t, queue, func() bool { return !s.remoteBusy() && s.remoteEnabled() && factory.starts == 2 })
	if len(factory.reservedFor) != 2 || !s.voicePresentationActive() || s.voiceOverlay.err != nil || s.voiceOverlay.view != nil {
		t.Fatal(factory.reservedFor, s.voiceOverlay.err)
	}
	testutil.NoError(t, s.plugins.Close())
}

func TestVoiceOverlayDeferredSelection(t *testing.T) {
	for _, quit := range []bool{false, true} {
		s := &shell{}
		s.preferencesState.value = defaultHostPreferences()
		failure := errors.New("failed start")
		var err error
		s.plugins, err = pluginrt.New(s.voicePresentationManifest(), pluginrt.Manifest{ID: "outer", Start: func() (pluginrt.StopFunc, error) {
			s.applyVoicePresentationSelection()
			s.preferencesState.value.VoicePresentation = voicePresentationDotBar
			s.applyVoicePresentationSelection()
			if s.voiceOverlay.mode != "" || s.voiceOverlay.err != nil {
				t.Fatal("configuration applied inside start")
			}
			return func() error { s.audioQuitPending = quit; return nil }, failure
		}})
		testutil.NoError(t, err)
		if !errors.Is(s.plugins.Enable("outer"), failure) || s.voiceOverlay.err != nil || s.voicePresentationActive() == quit || !quit && s.voiceOverlay.mode != voicePresentationDotBar {
			t.Fatal("lost rollback or selection")
		}
		testutil.NoError(t, s.plugins.Close())
	}
}
