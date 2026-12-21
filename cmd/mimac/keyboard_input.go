// [INPUT] Keyboard binding, permissions and asynchronous microphone inventory.
// [OUTPUT] Token-bound press and release receipts for accepted keyboard gestures.
// [POS] Main-thread owner of the listener, confirmation timer and bound token.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"errors"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/pluginrt"
)

type keyboardInput struct {
	listener    *keyboard.Listener
	device      bridge.Device
	uid         string // UI estimate only
	source      string
	actual      sysmic.Device
	microphones []sysmic.Device
	gesture     keyboard.Gesture
	timer       *time.Timer
	sequence    uint64
	press       bridge.PressToken
	token       bridge.SessionToken
	selection   recognitionIdentity
	action      bridge.ActionPlan
	err         error
}

func (s *shell) keyboardManifest() pluginrt.Manifest {
	return pluginrt.Manifest{ID: keyboard.ProfileID, Requires: []string{corePlugin}, Start: s.startKeyboard}
}

func (s *shell) startKeyboard() (pluginrt.StopFunc, error) {
	noop := func() error { return nil }
	if err := s.requireDeviceAccess(); err != nil {
		return noop, err
	}
	config := s.keyboardSettings()
	if config.Intent == inputIntentOff || s.powerInputBlocked() || s.closing || !keyboard.MicrophoneAuthorized() {
		return noop, errAudioSessionResourcesNotReady
	}
	return s.connectKeyboard(config, keyboard.ListenWithFeedback, readKeyboardMicrophones)
}

func readKeyboardMicrophones(apply func([]sysmic.Device, error)) {
	go func() {
		devices, err := sysmic.Devices()
		mygo.RunOnMain(func() { apply(devices, err) })
	}()
}

func (s *shell) connectKeyboard(config keyboardSettings,
	listen func(string, func(keyboard.Event), func(), bool) (*keyboard.Listener, error),
	read func(func([]sysmic.Device, error))) (pluginrt.StopFunc, error) {
	noop := func() error { return nil }
	device, err := bridge.NewDevice(keyboard.ProfileID, s.keyboardInput.device.Generation()+1)
	if err != nil {
		return noop, err
	}
	listener, err := listen(config.Trigger, func(e keyboard.Event) {
		mygo.RunOnMain(func() {
			if s.keyboardCurrent(device) {
				if err := s.handleKeyboard(e); err != nil {
					s.keyboardInput.err = err
				}
				s.updateTrayMenu()
			}
		})
	}, func() {
		mygo.RunOnMain(func() {
			if s.keyboardCurrent(device) && s.window != nil && s.page == pageMappings && !s.window.IsDestroyed() {
				s.window.Invalidate()
			}
		})
	}, s.keyboardPaused())
	if err != nil {
		return noop, err
	}
	s.keyboardInput = keyboardInput{source: config.Source, listener: listener, device: device, gesture: keyboard.Gesture{Mode: config.Gesture}}
	stop := func() error {
		closeErr := listener.Close()
		s.keyboardInput.listener = nil
		err := s.coordinator.step(bridge.DeviceDisconnected(device))
		s.keyboardInput.clearPress()
		s.syncKeyboardIME()
		return errors.Join(closeErr, err)
	}
	if err := s.coordinator.step(bridge.DeviceConnected(device)); err != nil {
		return stop, err
	}
	read(func(devices []sysmic.Device, err error) {
		if s.keyboardCurrent(device) && s.keyboardInput.sequence == 0 {
			s.keyboardInput.selectMicrophone(config.Source, devices, err)
			s.invalidateDeviceView()
		}
	})
	return stop, nil
}

func (k *keyboardInput) selectMicrophone(source string, devices []sysmic.Device, err error) {
	k.microphones = devices
	var selected sysmic.Device
	if err == nil {
		selected, err = sysmic.Select(devices, microphoneUID(source))
	}
	k.uid, k.err = selected.UID, err
}

func (k *keyboardInput) acceptCapture(token bridge.SessionToken, plan sessionPlan, err error) {
	if token != k.token || token.Device() != k.device || plan.system.device != k.device {
		return
	}
	k.err = err
	if d := plan.micDevice.Load(); d != nil && d.UID != "" {
		k.actual, k.uid = *d, d.UID
	} else if err != nil {
		k.uid = ""
	}
}

func (s *shell) keyboardCurrent(d bridge.Device) bool {
	return !s.closing && !s.audioQuitPending && !s.powerInputBlocked() && s.keyboardInput.device == d && s.plugins.Active(keyboard.ProfileID)
}

func (s *shell) stopKeyboard() error {
	if s.plugins != nil && s.plugins.Active(keyboard.ProfileID) {
		return s.plugins.Disable(keyboard.ProfileID)
	}
	return nil
}

func (s *shell) reconcileKeyboard(input, output, mic permissionGuideAccess) {
	if s.plugins == nil || s.isolatedDevelopment || s.closing || s.powerInputBlocked() {
		return
	}
	ready := s.keyboardSettings().Intent != inputIntentOff && input == permissionGuideGranted && output == permissionGuideGranted && mic == permissionGuideGranted
	if !ready {
		if err := s.stopKeyboard(); err != nil {
			s.keyboardInput.err = err
		}
	} else if !s.plugins.Active(keyboard.ProfileID) {
		s.keyboardInput.err = s.plugins.Enable(keyboard.ProfileID)
		s.syncKeyboardGate()
	}
}

func (k *keyboardInput) stopTimer() {
	if k.timer != nil {
		k.timer.Stop()
		k.timer = nil
	}
}

// A failed source can retire before physical release. Drop only its own
// press ledger entry, including when a late completion follows a new press.
func (s *shell) cancelKeyboardPress(token bridge.SessionToken) error {
	k := &s.keyboardInput
	if token.ID() == 0 || token != k.token || token.Device() != k.device {
		return nil
	}
	if err := s.coordinator.step(bridge.PressCancelled(k.press)); err != nil {
		return err
	}
	if k.token == token {
		k.clearPress()
	}
	return nil
}

func (s *shell) handleKeyboard(e keyboard.Event) error {
	defer s.syncKeyboardGate()
	k := &s.keyboardInput
	state := s.coordinator.core.Snapshot()
	if k.token.ID() != 0 && state.Session.Token != k.token {
		if err := s.cancelKeyboardPress(k.token); err != nil {
			return err
		}
	}
	if s.editButton != "" || s.closing || s.powerInputBlocked() {
		e.Kind = keyboard.Reset
	}
	if e.Kind != keyboard.Down {
		k.stopTimer()
	}
	if e.Kind == keyboard.Down && k.token.ID() == 0 && voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) {
		plan, err := s.keyboardIMEAction()
		if err != nil {
			k.clearPress()
			return err
		}
		k.action = plan
		k.gesture.Mode = s.keyboardSettings().Gesture
		if plan.Spec().Trigger == bridge.ActionHold {
			k.gesture.Mode = keyboard.Hold
		}
	}
	if e.Kind == keyboard.Down && k.token.ID() == 0 && !voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) && s.keyboardSettings().Intent != inputIntentOff {
		k.gesture.Mode = s.keyboardSettings().Gesture
	}
	decision := k.gesture.Step(e)
	if e.Kind == keyboard.Down && decision != keyboard.Stop && k.token.ID() == 0 {
		if tool := s.selectedVoiceTool(); tool != nil {
			k.selection = recognitionFor(tool, 0)
		} else {
			k.selection = recognitionIdentity{}
		}
	}
	switch decision {
	case keyboard.Wait:
		device := k.device
		deadline := e.At.Add(keyboard.HoldDelay)
		// Test hosts drive Confirm explicitly with the same event clock.
		if s.plugins.Active(keyboard.ProfileID) {
			var timer *time.Timer
			timer = time.AfterFunc(time.Until(deadline), func() {
				mygo.RunOnMain(func() {
					if s.keyboardCurrent(device) && k.timer == timer {
						if err := s.handleKeyboard(keyboard.Event{Kind: keyboard.Confirm, At: deadline}); err != nil {
							k.err = err
						}
						s.updateTrayMenu()
					}
				})
			})
			k.timer = timer
		}
	case keyboard.Start, keyboard.StartLocked:
		if err := s.beginKeyboardVoice(); err != nil {
			k.clearPress()
			return err
		}
		if decision == keyboard.StartLocked {
			return s.lockKeyboardVoice()
		}
	case keyboard.Lock:
		return s.lockKeyboardVoice()
	case keyboard.Stop:
		return s.endKeyboardVoice(bridge.StopLockedVoice(k.token))
	case keyboard.Finish:
		return s.endKeyboardVoice(bridge.VoiceEnded(k.press))
	case keyboard.Cancel:
		defer s.syncVoiceOverlay()
		return s.cancelKeyboardPress(k.token)
	}
	return nil
}

func (s *shell) keyboardPaused() bool {
	if s.editButton != "" || s.closing || s.audioQuitPending || s.powerInputBlocked() || s.report.AudioCleanupFailed {
		return true
	}
	if s.coordinator != nil && s.coordinator.core != nil {
		state := s.coordinator.core.Snapshot()
		if state.HasSession {
			// Keep receiving release and stop for this device's admitted gesture.
			return state.Session.Token.Device() != s.keyboardInput.device || state.Session.Phase == bridge.PhaseDraining
		}
		if state.HasDeferredVoice {
			return true
		}
	}
	if voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) {
		m := s.liveAudio.system
		if m == nil || m.device != s.keyboardInput.device || m.compat == nil || m.identity.changed(s.selectedVoiceTool()) || !m.compat.Ready() || s.toggleRecoveryNeeded() || s.coordinator == nil || s.coordinator.sink == nil {
			return true
		}
	}
	return s.liveAudio.micRetiring || s.liveAudio.retiring || !s.systemMicReady() || s.remoteCleanupBlocksKeyboard()
}

func (s *shell) remoteCleanupBlocksKeyboard() bool {
	h := s.audioSession
	return h != nil && h.connection != nil && h.system == nil && (s.remoteState.cleanupInFlight || s.remoteState.stopPending)
}

func (s *shell) syncKeyboardGate() {
	if l := s.keyboardInput.listener; l != nil {
		s.syncKeyboardIME()
		l.SetPaused(s.keyboardPaused())
	}
}

func (s *shell) beginKeyboardVoice() error {
	k := &s.keyboardInput
	state := s.coordinator.core.Snapshot()
	if state.HasSession || state.HasDeferredVoice || s.audioQuitPending || s.liveAudio.retiring || s.report.AudioCleanupFailed || !supportsSystemMic(k.selection.tool, k.selection.cloud.provider) || k.selection.changed(s.selectedVoiceTool()) || !s.systemMicReady() {
		return errAudioSessionResourcesNotReady
	}
	// A keyboard candidate never participates in remote route recovery or deferral.
	if s.remoteCleanupBlocksKeyboard() {
		return errAudioSessionResourcesNotReady
	}
	m := s.liveAudio.system
	if s.liveAudio.micRetiring {
		return errAudioSessionResourcesNotReady
	}
	if voiceToolUsesNativeMarkedText(s.selectedVoiceTool()) {
		if m == nil || m.compat == nil || m.device != k.device || m.identity.changed(s.selectedVoiceTool()) || s.validateKeyboardAction(k.action) != nil {
			return errAudioSessionResourcesNotReady
		}
		if err := m.compat.checkKeyboardEndpoint(); err != nil {
			s.liveAudio.componentStatus = audioComponentMissing
			return err
		}
		m.action = k.action
	}
	if m == nil || m.device != k.device || m.source != k.source || m.identity.changed(s.selectedVoiceTool()) {
		resources, err := mygo.App.Path(mygo.PathResources)
		if err != nil {
			return err
		}
		if err := s.configureSystemMic(k.device, k.source, resources); err != nil {
			return err
		}
	}
	k.sequence++
	press, err := bridge.NewPressToken(k.device, "voice", k.sequence)
	if err != nil {
		return err
	}
	input, _, err := s.coordinator.voiceInput(press)
	if err == nil {
		err = s.coordinator.step(input)
	}
	state = s.coordinator.core.Snapshot()
	session := state.Session
	if err != nil || session.Press != press {
		return errors.Join(err, errAudioSessionResourcesNotReady, s.coordinator.step(bridge.PressCancelled(press)))
	}
	k.press, k.token, k.err, k.actual = press, session.Token, nil, sysmic.Device{}
	if h := s.audioSession; h != nil {
		traceVoiceEdgeTo(h.tracePath, press, state, "press", nil)
	}
	return nil
}

// A quick release can retire the session during the step. Keep the admitted
// binding for the receipt, including when a later tap ends a locked gesture.
func (s *shell) endKeyboardVoice(event bridge.Event) error {
	state := s.coordinator.core.Snapshot()
	h, press, token := s.audioSession, s.keyboardInput.press, s.keyboardInput.token
	err := s.coordinator.step(event)
	if h != nil && state.HasSession && state.Session.Token == token && state.Session.Press == press && state.Session.Phase != bridge.PhaseDraining {
		traceVoiceEdgeTo(h.tracePath, press, state, "release", err)
	}
	return err
}

func (s *shell) setWorkspaceKeyboard(enabled bool, request func(func()), guide func(permissionGuideID, permissionGuideEntry)) error {
	wasOff := s.keyboardSettings().Intent == inputIntentOff
	if err := s.setKeyboardEnabled(enabled); err != nil {
		return err
	}
	if !enabled || !wasOff || s.closing || s.audioQuitPending || s.requireDeviceAccess() != nil || s.keyboardSettings().Intent != inputIntentOn {
		return nil
	}
	for _, id := range []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideMicrophone} {
		access, _ := permissionGuideAccessForID(s.keyboardAccess, id)
		if access == permissionGuideGranted {
			continue
		}
		if id == permissionGuideMicrophone && access == permissionGuideNotDetermined {
			request(func() {
				if !s.closing && !s.audioQuitPending && s.keyboardSettings().Intent == inputIntentOn && s.requireDeviceAccess() == nil {
					s.refreshRemotePermissions()
				}
			})
		} else {
			guide(id, permissionGuideOverview)
		}
		break
	}
	return nil
}

func (s *shell) toggleWorkspaceKeyboard(enabled bool) error {
	// saveKeyboardSettings already reconciles capabilities for a live runtime,
	// including when no workspace exists. Publish the intent even on partial failure.
	defer s.updateTrayMenu()
	if s.window == nil || s.window.IsDestroyed() {
		return s.setKeyboardEnabled(enabled)
	}
	return s.setWorkspaceKeyboard(enabled, func(done func()) {
		if s.permissionGuideAppBundlePath() == "" {
			return
		}
		keyboard.RequestMicrophoneWithCompletion(func() { mygo.RunOnMain(done) })
	}, func(id permissionGuideID, entry permissionGuideEntry) {
		s.onboarding.permissionGuideOpened = false
		s.showPermissionGuideFor(id, entry)
	})
}
