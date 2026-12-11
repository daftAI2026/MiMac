package main

import (
	"context"
	"errors"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
)

func TestTargetStopKeepsHealthyBluetoothOwnerForNextPress(t *testing.T) {
	s, queue := liveHostFixture(t, nil)
	keys := &routedEffectsKeySink{}
	if err := s.coordinator.attachOutput(keys); err != nil {
		t.Fatal(err)
	}
	plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
	s.coordinator.resolveVoiceAction = func() (bridge.ActionPlan, error) { return plan, nil }

	// preparedAudioOwner keeps one idle stream ready after each sentence, so
	// two presses require a third resource group for the next possible press.
	sources := []*targetStopPCMSource{
		newTargetStopPCMSource(), newTargetStopPCMSource(), newTargetStopPCMSource(),
	}
	sinks := []*targetStopReceiverSink{
		newTargetStopReceiverSink(), newTargetStopReceiverSink(), newTargetStopReceiverSink(),
	}
	var sourceCalls, routeFactoryCalls, bluetoothCloseCalls atomic.Int32
	route, err := newXiaomiAudioRouteWithFactories(
		s.coordinator.core.Snapshot().Generation,
		func(_ context.Context, key atvv.StreamKey) (audiosession.Source, error) {
			call := sourceCalls.Add(1)
			if call > int32(len(sources)) || key.Session != uint64(call) {
				return nil, errors.New("unexpected prepared stream sequence")
			}
			return sources[call-1], nil
		},
		func() error {
			bluetoothCloseCalls.Add(1)
			return nil
		},
		audiooutput.Config{DeviceUID: "test-compat-output", SampleRate: targetStopSampleRate},
		func(_ audiooutput.Config) (xiaomiPreparedSink, error) {
			call := int(sourceCalls.Load()) - 1
			if call < 0 || call >= len(sinks) {
				return nil, errors.New("sink opened without its prepared source")
			}
			return sinks[call], nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	s.liveAudio.factory = func(context.Context, uint64, string) (liveAudioRoute, error) {
		routeFactoryCalls.Add(1)
		return route, nil
	}
	s.refreshLiveAudio()
	connection := s.liveAudio.connection
	if connection == nil {
		t.Fatal("live audio route was not created")
	}
	waitLiveAudioDone(t, connection)
	pumpLiveHost(t, queue, func() bool { return connection.Ready() && s.audioResourcesReady() })

	device, err := bridge.NewDevice("live-host", 1)
	if err != nil {
		t.Fatal(err)
	}
	press := func(id uint64) bridge.PressToken {
		t.Helper()
		result, err := bridge.NewPressToken(device, toolShortcutsTestButton, id)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	edge := func(token bridge.PressToken, kind devices.EdgeKind) {
		t.Helper()
		s.handleDeviceEvent(devices.InputEvent{
			State: devices.InputStateConnected, Device: device,
			Edges: []devices.Edge{{Kind: kind, Press: token}},
		})
	}
	waitCapturing := func(token bridge.PressToken) {
		t.Helper()
		pumpLiveHost(t, queue, func() bool {
			snapshot := s.coordinator.core.Snapshot()
			return snapshot.HasSession && snapshot.Session.Phase == bridge.PhaseCapturing && snapshot.Session.Press == token
		})
	}

	first := press(1)
	edge(first, devices.EdgeDown)
	waitCapturing(first)
	waitHostSignal(t, sources[0].readStarted)

	// This is the production receiver's target-only fault. The source stays
	// healthy, and the physical press remains down when target input stops.
	sinks[0].stopTarget()
	pumpLiveHost(t, queue, func() bool {
		return !s.coordinator.core.Snapshot().HasSession && sources[0].closeCount.Load() == 1 && sinks[0].closeCount.Load() == 1 &&
			sourceCalls.Load() == 2 && connection.Ready() && s.audioResourcesReady()
	})
	if s.liveAudio.connection != connection || s.liveAudio.retiring || !s.audioResourcesReady() || connection.sourceFailure() != nil {
		t.Fatalf("target-only stop retired or faulted the healthy route: same=%t retiring=%t ready=%t sourceFailure=%v",
			s.liveAudio.connection == connection, s.liveAudio.retiring, s.audioResourcesReady(), connection.sourceFailure())
	}
	if got := routeFactoryCalls.Load(); got != 1 {
		t.Fatalf("target-only stop rebuilt the Bluetooth route %d times, want one owner", got)
	}
	if got := sourceCalls.Load(); got != 2 {
		t.Fatalf("next session source was not prepared under the same owner: source calls=%d, want 2", got)
	}

	// The following physical press must use the still-ready owner and its new
	// per-session source, then deliver the next sentence's PCM.
	edge(first, devices.EdgeUp)
	second := press(2)
	edge(second, devices.EdgeDown)
	waitCapturing(second)
	waitHostSignal(t, sources[1].readStarted)
	sources[1].samples <- []int16{41, -42, 43}
	select {
	case got := <-sinks[1].writes:
		if !reflect.DeepEqual(got, []int16{41, -42, 43}) {
			t.Fatalf("next sentence PCM=%v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("next sentence did not reach the retained route sink")
	}
	if got := routeFactoryCalls.Load(); got != 1 || bluetoothCloseCalls.Load() != 0 || s.liveAudio.connection != connection {
		t.Fatalf("next sentence changed BLE owner: factories=%d owner closes=%d same connection=%t",
			got, bluetoothCloseCalls.Load(), s.liveAudio.connection == connection)
	}
	if starts := countVoiceStartEffects(keys); starts != 2 {
		t.Fatalf("target start effects after next press=%d, want one per physical press", starts)
	}

	edge(second, devices.EdgeUp)
	pumpLiveHost(t, queue, func() bool {
		return !s.coordinator.core.Snapshot().HasSession && sources[1].closeCount.Load() == 1 && sinks[1].closeCount.Load() == 1 &&
			sourceCalls.Load() == 3 && connection.Ready()
	})
	if connection.sourceFailure() != nil || s.liveAudio.connection != connection || routeFactoryCalls.Load() != 1 || bluetoothCloseCalls.Load() != 0 {
		t.Fatalf("second sentence damaged the retained BLE owner: failure=%v same=%t factories=%d owner closes=%d",
			connection.sourceFailure(), s.liveAudio.connection == connection, routeFactoryCalls.Load(), bluetoothCloseCalls.Load())
	}
}

const targetStopSampleRate = 16000

type targetStopPCMSource struct {
	readStarted chan struct{}
	samples     chan []int16
	stopped     chan struct{}
	readOnce    sync.Once
	stopOnce    sync.Once
	closeOnce   sync.Once
	closeCount  atomic.Int32
}

func newTargetStopPCMSource() *targetStopPCMSource {
	return &targetStopPCMSource{
		readStarted: make(chan struct{}), samples: make(chan []int16, 1),
		stopped: make(chan struct{}),
	}
}

func (s *targetStopPCMSource) Read(ctx context.Context, dst []int16) (int, error) {
	s.readOnce.Do(func() { close(s.readStarted) })
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case pcm := <-s.samples:
		return copy(dst, pcm), nil
	case <-s.stopped:
		return 0, io.EOF
	}
}

func (s *targetStopPCMSource) Stop(context.Context) error {
	s.stopOnce.Do(func() { close(s.stopped) })
	return nil
}

func (s *targetStopPCMSource) Close() error {
	s.closeCount.Add(1)
	s.closeOnce.Do(func() { s.stopOnce.Do(func() { close(s.stopped) }) })
	return nil
}

func (*targetStopPCMSource) Ready(context.Context) (int, error) { return targetStopSampleRate, nil }
func (*targetStopPCMSource) Err() error                         { return nil }

type targetStopReceiverSink struct {
	stopped    chan struct{}
	writes     chan []int16
	stopOnce   sync.Once
	closeCount atomic.Int32
}

func newTargetStopReceiverSink() *targetStopReceiverSink {
	return &targetStopReceiverSink{stopped: make(chan struct{}), writes: make(chan []int16, 4)}
}

func (*targetStopReceiverSink) Prepare(context.Context) error      { return nil }
func (*targetStopReceiverSink) WaitReceiver(context.Context) error { return nil }

func (s *targetStopReceiverSink) WatchReceiver(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stopped:
		return errCompatReceiverStopped
	}
}

func (s *targetStopReceiverSink) TryWrite(pcm []int16) error {
	select {
	case <-s.stopped:
		return errCompatReceiverStopped
	default:
	}
	s.writes <- append([]int16(nil), pcm...)
	return nil
}

func (*targetStopReceiverSink) Drain(context.Context) error { return nil }

func (s *targetStopReceiverSink) Close() error {
	s.closeCount.Add(1)
	return nil
}

func (s *targetStopReceiverSink) stopTarget() { s.stopOnce.Do(func() { close(s.stopped) }) }
