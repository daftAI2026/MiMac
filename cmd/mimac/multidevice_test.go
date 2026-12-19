package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/testutil"
)

func otherDevice(t *testing.T, generation uint64) bridge.Device {
	t.Helper()
	b, err := bridge.NewDevice("other-input", generation)
	testutil.NoError(t, err)
	return b
}

func TestOtherInputCannotDisturbDeferredSource(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "F6")
	d, a, _ := newVoiceAudioTestCoordinator(t, plan)
	d.voiceAudioBinding = func(bridge.ActionPlan) (bridge.Binding, error) {
		return bridge.Binding{}, errAudioSessionResourcesNotReady
	}
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
		return deferredAudioRouteIdentity{generation: 1, toolID: "tool"}, true
	}
	discarded, admitted := 0, 0
	d.discardDeferredVoice = func(deferredAudioRouteIdentity) { discarded++ }
	d.voiceAdmitted = func() { admitted++ }
	press := voiceAudioTestPress(t, a, 1)
	acceptVoiceAudioEdge(t, d, a, press, devices.EdgeDown)
	old := d.deferredVoice
	if old == nil {
		t.Fatal("missing deferred press")
	}
	b := otherDevice(t, 8)
	early := voiceAudioTestPress(t, b, 4)
	for i, event := range []devices.InputEvent{
		{State: devices.InputStateConnected, Device: b},
		{State: devices.InputStateConnected, Device: otherDevice(t, 7)},
		{State: devices.InputStateConnected, Device: b, Edges: []devices.Edge{{Kind: devices.EdgeUp, Press: early}}},
		{State: devices.InputStateConnected, Device: b, Edges: []devices.Edge{{Kind: devices.EdgeDown, Press: voiceAudioTestPress(t, b, 5)}}},
		{State: devices.InputStateConnected, Device: b, Edges: []devices.Edge{{Kind: devices.EdgeUp, Press: voiceAudioTestPress(t, b, 5)}}},
		{State: devices.InputStateDisconnected, Device: b},
	} {
		accepted, err := d.acceptEdges(event, i == 2, false)
		testutil.NoError(t, err)
		state := d.core.Snapshot()
		if accepted != (i != 1) || discarded != 0 || admitted != 1 || old != d.deferredVoice || state.DeferredVoice != press || state.HasPending {
			t.Fatalf("event %d accepted=%t discarded=%d admitted=%d deferred=%v", i, accepted, discarded, admitted, state.DeferredVoice)
		}
	}
}

func TestOtherInputCannotPreemptCloudDrain(t *testing.T) {
	s, tasks, source, sink, delivered := newTranscriptAudioHost(t, nil)
	s.preferencesState.value.CopyDictationToClipboard = true
	copies, cancels := 0, 0
	s.clipboardWrite = func(string) error { copies++; return nil }
	d := s.coordinator
	d.voiceButton = "voice"
	d.resolveLocalVoice = func() (bridge.Binding, bool, error) { return bridge.NewAudioBinding(), true, nil }
	d.cancelDrainingVoice = func(bridge.SessionToken) { cancels++ }
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
		return deferredAudioRouteIdentity{generation: 1, toolID: "cloud"}, true
	}
	first, token := beginTranscriptAudioSession(t, s)
	old := s.desktopPress
	runHostTask(t, tasks)
	waitHostSignal(t, source.reading)
	testutil.NoError(t, d.step(bridge.VoiceEnded(first)))
	waitHostSignal(t, sink.drainStarted)
	queued := runAndReturnHostTask(t, tasks)
	b := otherDevice(t, 1)
	for _, kind := range []devices.EdgeKind{devices.EdgeDown, devices.EdgeUp} {
		acceptVoiceAudioEdge(t, d, b, voiceAudioTestPress(t, b, 2), kind)
		state := d.core.Snapshot()
		if state.HasPending || state.HasDeferredVoice || state.Session.Token != token || cancels != 0 || old == nil || old.revoked.Load() || s.clipboardPress != old || s.desktopPress != old {
			t.Fatalf("foreign edge displaced queued owner: %+v", state)
		}
	}
	queued()
	if copies != 1 || len(delivered.entries()) != 1 {
		t.Fatalf("copies=%d delivered=%d", copies, len(delivered.entries()))
	}
}

func TestPressFreezesDeliveryBeforeWorkerStarts(t *testing.T) {
	ack := make(chan struct{})
	s, tasks, source, sink, delivered := newTranscriptAudioHost(t, nil, func(r *audiosession.Resources) {
		r.WaitReceiver = func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ack:
				return nil
			}
		}
	})
	press, _ := beginTranscriptAudioSession(t, s)
	waitHostSignal(t, source.reading)
	stale := 0
	s.audioSession.deliver = func(bridge.SessionToken, string) (bool, error) { stale++; return false, nil }
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	close(ack)
	runHostTask(t, tasks)
	runHostTask(t, tasks)
	waitHostSignal(t, sink.closed)
	if stale != 0 || len(delivered.entries()) != 1 || sink.drains.Load() != 1 || !reflect.DeepEqual(<-sink.writes, []int16{7, -7, 9}) {
		t.Fatalf("delivery moved or tail lost (new callback=%d)", stale)
	}
}

type blockingOwnerSource struct {
	*hostPCMSource
	closing, release chan struct{}
	fail             bool
	once             sync.Once
}

func (s *blockingOwnerSource) Close() error {
	var err error
	s.once.Do(func() {
		close(s.closing)
		<-s.release
		if s.fail {
			err = errors.New("close failed")
		}
	})
	return err
}

func TestOtherInputBusyBeforeRevokingDesktop(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "closing", true: "failed"}[fail], func(t *testing.T) {
			block := &blockingOwnerSource{closing: make(chan struct{}), release: make(chan struct{}), fail: fail}
			s, tasks, source, _, _ := newTranscriptAudioHost(t, nil, func(r *audiosession.Resources) { block.hostPCMSource = r.Source.(*hostPCMSource); r.Source = block })
			var once sync.Once
			release := func() { once.Do(func() { close(block.release) }) }
			defer release()
			d := s.coordinator
			first, _ := beginTranscriptAudioSession(t, s)
			runHostTask(t, tasks)
			waitHostSignal(t, source.reading)
			testutil.NoError(t, d.step(bridge.DeviceDisconnected(first.Device())))
			waitHostSignal(t, block.closing)
			if fail {
				release()
				runHostTask(t, tasks)
			}
			old := &historyPress{}
			s.desktopPress, s.clipboardPress = old, old
			b := otherDevice(t, 2)
			d.voiceButton = "voice"
			d.resolveLocalVoice = func() (bridge.Binding, bool, error) { return bridge.NewAudioBinding(), true, nil }
			before := 0
			d.beforeAudioStart = func() error { before++; return nil }
			press := voiceAudioTestPress(t, b, 1)
			_, err := d.accept(devices.InputEvent{State: devices.InputStateConnected, Device: b, Edges: []devices.Edge{{Kind: devices.EdgeDown, Press: press}}})
			if !errors.Is(err, audiosession.ErrResourceBusy) || old.revoked.Load() || s.clipboardPress != old || s.desktopPress != old || before != 0 || d.core.Snapshot().HasSession {
				t.Fatalf("resource owner ignored: err=%v before=%d revoked=%t", err, before, old.revoked.Load())
			}
			acceptVoiceAudioEdge(t, d, b, press, devices.EdgeUp)
			release()
			testutil.NoError(t, s.audioSession.runtime.Close(t.Context()))
			if d.core.Snapshot().HasSession {
				t.Fatal("expired press started after cleanup")
			}
		})
	}
}

func TestLateRemoteCleanupPreservesOtherSession(t *testing.T) {
	s, tasks, source, _, _ := newTranscriptAudioHost(t, nil)
	d := s.coordinator
	a := connectedEvent(t, 1)
	s.handleDeviceEvent(a)
	old := &remoteTestReservation{}
	s.remoteState.reservation, s.remoteState.reservationGeneration = old, 1
	queue := make(chan func(), 4)
	s.remoteState.postMain = func(fn func()) { queue <- fn }
	b, err := bridge.NewDevice("transcript-host", 1)
	testutil.NoError(t, err)
	testutil.NoError(t, d.step(bridge.DeviceConnected(b)))
	s.handleDeviceEvent(disconnectedEvent(t, 1))
	cleanup := remoteDispatch(t, queue)
	host := s.audioSession
	_, token := beginTranscriptAudioSession(t, s)
	runHostTask(t, tasks)
	waitHostSignal(t, source.reading)
	cleanup()
	if s.audioSession != host || !s.plugins.Active(audioSessionPlugin) || d.core.Snapshot().Session.Token != token || source.closed.Load() != 0 || old.closeCalls != 1 {
		t.Fatalf("stale cleanup affected new session: %+v", d.core.Snapshot())
	}
}

func TestReplacementSessionSurvivesRemoteCleanupReceipt(t *testing.T) {
	s, tasks, source, _, _ := newTranscriptAudioHost(t, nil)
	s.remoteState.deviceID = "remote-test"
	s.remoteState.cleanupSequence = 1
	s.remoteState.cleanupInFlight = true
	reservation := &remoteTestReservation{}
	s.remoteState.reservation = reservation
	s.remoteState.reservationGeneration = 7
	prior := &audioSessionHost{owner: connectedEvent(t, 7).Device, connection: &liveAudioConnection{}}
	b, err := bridge.NewDevice("other-input", 7)
	testutil.NoError(t, err)
	d := s.coordinator
	testutil.NoError(t, d.step(bridge.DeviceConnected(b)))
	next := otherDevice(t, 8)
	testutil.NoError(t, d.step(bridge.DeviceConnected(next)))
	press := voiceAudioTestPress(t, next, 1)
	testutil.NoError(t, d.step(bridge.VoiceBeganWithBinding(press, bridge.NewAudioBinding())))
	runHostTask(t, tasks)
	waitHostSignal(t, source.reading)
	current := s.audioSession
	token := d.core.Snapshot().Session.Token
	s.finishRemoteDisconnect(1, 7, prior, nil)
	if source.closed.Load() != 0 || s.audioSession != current || d.core.Snapshot().Session.Token != token || !s.plugins.Active(audioSessionPlugin) || reservation.closeCalls != 1 {
		t.Fatalf("old host cleanup reached generation 8: %+v", d.core.Snapshot())
	}
}

func TestCancelEdgeRetiresPlanWithoutDraining(t *testing.T) {
	s, tasks, source, sink, delivery := newTranscriptAudioHost(t, nil)
	press, token := beginTranscriptAudioSession(t, s)
	h := s.audioSession
	plan, ok := h.planFor(token)
	if !ok || plan.press != press || plan.binding.Policy() != bridge.PolicyAudio || plan.prepare == nil || plan.deliver == nil {
		t.Fatal("missing source or delivery owner")
	}
	runHostTask(t, tasks)
	waitHostSignal(t, source.reading)
	acceptVoiceAudioEdge(t, s.coordinator, press.Device(), press, devices.EdgeCancel)
	waitHostSignal(t, sink.closed)
	if _, ok := h.planFor(token); ok || s.coordinator.core.Snapshot().HasSession || sink.drains.Load() != 0 || len(delivery.entries()) != 0 {
		t.Fatal("cancel treated as a normal release or retained the plan")
	}
}
