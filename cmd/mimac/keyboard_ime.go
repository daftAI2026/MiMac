// [INPUT] Selected external action, physical trigger and verified compatibility endpoint.
// [OUTPUT] Selected-target conflict advice and an independently prepared keyboard receiver.
// [POS] Main-thread keyboard admission and off-thread receiver lifecycle.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/voicetools"
)

func (s *shell) keyboardIMEBlocked(t *voiceTool) string {
	trigger := s.keyboardSettings().Trigger
	for _, action := range t.snapshot.Actions {
		if !action.Disabled && shortcutOverlaps(trigger, action) {
			return (shortcutOverlap{t.id, t.name}).message(trigger, s.currentVoiceTool)
		}
	}
	if s.liveAudio.componentStatus != audioComponentAvailable {
		return "请安装或重新检查声音组件"
	}
	return ""
}

func (s *shell) keyboardIMEAction() (bridge.ActionPlan, error) {
	t := s.selectedVoiceTool()
	if s.toolLoadFailed || !voiceToolUsesNativeMarkedText(t) || t.audioRouteFactory == nil || s.keyboardIMEBlocked(t) != "" {
		return bridge.ActionPlan{}, errAudioSessionResourcesNotReady
	}
	return s.voiceAction(s.keyboardSettings().Gesture != keyboard.Hold)
}

func (s *shell) validateKeyboardAction(plan bridge.ActionPlan) error {
	spec := plan.Spec()
	current, err := s.resolveToolAction(voicetools.ActionRef{ToolID: spec.ToolID, ActionID: spec.ActionID, CandidateRaw: spec.CandidateRaw})
	if err != nil || !sameActionPlan(plan, current) || s.keyboardIMEBlocked(s.selectedVoiceTool()) != "" {
		return errAudioSessionResourcesNotReady
	}
	return nil
}

// Prepare the receiver without opening a physical microphone. Each source
// owns only its own prepared sink. Core arbitrates their session tokens.
func (s *shell) syncKeyboardIME() {
	if s.plugins == nil || s.closing || s.audioQuitPending || s.liveAudio.retiring || s.report.AudioCleanupFailed || s.liveAudio.micRetiring {
		return
	}
	if s.plugins.AfterLifecycle(s.syncKeyboardIME) {
		return
	}
	k := &s.keyboardInput
	m := s.liveAudio.system
	t := s.selectedVoiceTool()
	wanted := s.plugins.Active(keyboard.ProfileID) && k.listener != nil && !s.powerInputBlocked() && voiceToolUsesNativeMarkedText(t) && s.systemMicReady()
	if m != nil && m.compat != nil {
		if wanted && m.device == k.device && !m.identity.changed(t) {
			if s.coordinator.sink == nil {
				k.err = s.plugins.Enable(outputPlugin)
			}
			return
		}
		if state := s.coordinator.core.Snapshot(); state.HasSession && state.Session.Token.Device() == m.device {
			return
		}
		s.retireKeyboardIME(m)
		return
	}
	if !wanted || s.coordinator.core.Snapshot().HasSession || s.liveAudio.connection != nil && s.liveAudio.toolID != t.id {
		return
	}
	if s.coordinator.sink == nil {
		if err := s.plugins.Enable(outputPlugin); err != nil {
			k.err = err
			return
		}
	}
	s.liveAudio.epoch++
	m = &systemMicRoute{device: k.device, source: k.source, identity: recognitionFor(t, s.liveAudio.epoch), prepare: sysmic.Prepare}
	cfg := audioRouteConfig{Generation: k.device.Generation(), AppPath: t.snapshot.AppPath, Locator: s.toolLocator, systemMic: true, preference: s.compatPreferenceFor(t.id)}
	factory := t.audioRouteFactory
	if err := s.installSystemMic(m); err != nil {
		k.err = err
		return
	}
	m.compat = newLiveAudioConnection(func(ctx context.Context) (liveAudioRoute, error) { return factory(ctx, cfg) })
	go s.watchKeyboardIME(m, s.remoteState.postMain)
}

func (s *shell) watchKeyboardIME(m *systemMicRoute, post func(func())) {
	c := m.compat
	<-c.Done()
	changes := c.Changes()
	for {
		postRemoteMainWith(post, func() {
			if s.closing || s.liveAudio.system != m || s.liveAudio.micRetiring {
				return
			}
			if err := c.Err(); err != nil {
				s.keyboardInput.err = err
				if errors.Is(err, errCompatRouteDeviceUID) {
					s.liveAudio.componentStatus = audioComponentMissing
				}
			} else if c.Ready() {
				s.keyboardInput.err = nil
			}
			s.invalidateDeviceView()
		})
		select {
		case <-c.Closed():
			return
		case _, ok := <-changes:
			if !ok {
				return
			}
		}
	}
}

func (s *shell) retireKeyboardIME(m *systemMicRoute) {
	s.liveAudio.micRetiring = true
	post := s.remoteState.postMain
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		err := m.compat.Close(ctx)
		postRemoteMainWith(post, func() {
			s.liveAudio.micRetiring = false
			if s.closing || s.liveAudio.system != m {
				return
			}
			if err != nil {
				s.report.AudioCleanupFailed = true
				s.report.AudioError = err.Error()
				return
			}
			s.liveAudio.system = nil
			// The host retains its closed route until the next install, so a
			// remote disconnect still sees a reusable system-microphone host.
			s.invalidateDeviceView()
		})
	}()
}

func (s *shell) lockKeyboardVoice() error {
	k := &s.keyboardInput
	state := s.coordinator.core.Snapshot().Session
	if state.Token != k.token || k.token.ID() == 0 {
		return errAudioSessionResourcesNotReady
	}
	if state.Binding.SupportsLock() && !state.ReceiverStopped {
		if err := s.coordinator.step(bridge.LockVoice(k.token)); err != nil {
			return errors.Join(err, s.cancelKeyboardPress(k.token))
		}
		if current := s.coordinator.core.Snapshot().Session; current.Token == k.token && current.Locked {
			return nil
		}
	}
	k.gesture.Clear()
	return s.endKeyboardVoice(bridge.VoiceEnded(k.press))
}

func (s *shell) settleKeyboard(event bridge.Event) error {
	k := &s.keyboardInput
	token := k.token
	if token.ID() == 0 {
		return nil
	}
	state := s.coordinator.core.Snapshot()
	current := state.Session
	if current.Token == token {
		if event == bridge.ReceiverStopped(token) && current.Locked && current.Phase != bridge.PhaseDraining {
			return s.endKeyboardVoice(bridge.StopLockedVoice(token))
		}
		return nil
	}
	press := k.press
	k.clearPress()
	// Only the original physical slot may survive an early terminal event.
	if slices.Contains(state.PressedButtons, press) {
		return s.coordinator.step(bridge.PressCancelled(press))
	}
	return nil
}

func (k *keyboardInput) clearPress() {
	k.stopTimer()
	k.gesture.Clear()
	k.token, k.press, k.selection, k.action = bridge.SessionToken{}, bridge.PressToken{}, recognitionIdentity{}, bridge.ActionPlan{}
}

// The construction barrier publishes an immutable receiver identity. Neither
// endpoint loss nor a delayed drain callback can authorize an unverified tap.
func (c *liveAudioConnection) keyboardReceiver() (*compatLiveAudioRoute, error) {
	if c == nil {
		return nil, errLiveAudioNotReady
	}
	select {
	case <-c.Done():
	default:
		return nil, errLiveAudioNotReady
	}
	r, ok := c.route.(*compatLiveAudioRoute)
	if !ok || r.sinks == nil {
		return nil, errCompatRouteTarget
	}
	return r, nil
}

func (c *liveAudioConnection) checkKeyboardEndpoint() error {
	r, err := c.keyboardReceiver()
	if err != nil {
		return err
	}
	caps, err := r.inspector.DeviceByUID(compatAudioDeviceUID)
	if err != nil || !caps.Exists || caps.InputChannels == 0 || caps.OutputChannels == 0 {
		return errors.Join(errCompatRouteDeviceUID, err)
	}
	return nil
}

func (c *liveAudioConnection) verifyKeyboardReceiver() error {
	r, err := c.keyboardReceiver()
	if err != nil {
		return err
	}
	process, err := uniqueCompatTargetProcess(r.inspector, r.target.bundleID)
	if err != nil || process.PID != r.pid {
		return errors.Join(errCompatRouteTargetMissing, err)
	}
	receiver := compatAudioReceiverSink{identity: r.identity, inspector: r.inspector, pid: r.pid, deviceUID: compatAudioDeviceUID}
	return receiver.observeReceiver()
}
