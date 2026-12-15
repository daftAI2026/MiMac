package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	"mimac.local/mimac/internal/platform/audioroute"
	"mimac.local/mimac/internal/platform/processidentity"
	"mimac.local/mimac/internal/voicetools"
)

type receiverProbeSink struct {
	*compatRouteTestSink
	writes, drains int
	blocks         [][]int16
	onDrain        func()
}

func (s *receiverProbeSink) TryWrite(pcm []int16) error {
	s.writes++
	s.blocks = append(s.blocks, append([]int16(nil), pcm...))
	return nil
}
func (s *receiverProbeSink) Drain(context.Context) error {
	s.drains++
	if s.onDrain != nil {
		s.onDrain()
	}
	return nil
}

type receiverProbeInspector struct {
	*compatRouteTestInspector
	inspectErr   error
	afterInspect func()
	waitInput    func(context.Context) error
}

func (i *receiverProbeInspector) WaitForInput(ctx context.Context, pid int32, uid string) error {
	if i.waitInput != nil {
		return i.waitInput(ctx)
	}
	return i.compatRouteTestInspector.WaitForInput(ctx, pid, uid)
}

func (i *receiverProbeInspector) ProcessInput(pid int32) (audioroute.ProcessInput, error) {
	if i.inspectErr != nil {
		return audioroute.ProcessInput{}, i.inspectErr
	}
	v, err := i.compatRouteTestInspector.ProcessInput(pid)
	if i.afterInspect != nil {
		i.afterInspect()
	}
	return v, err
}

func readyReceiverProbe(t *testing.T) (*compatAudioReceiverSink, *receiverProbeInspector, *compatRouteTestIdentity, *receiverProbeSink) {
	t.Helper()
	i := &receiverProbeInspector{compatRouteTestInspector: newCompatRouteTestInspector()}
	i.input = audioroute.ProcessInput{Found: true, PID: 42, RunningInput: true, InputDeviceUIDs: []string{compatAudioDeviceUID}}
	identity := &compatRouteTestIdentity{}
	sink := &receiverProbeSink{compatRouteTestSink: &compatRouteTestSink{}}
	receiver := &compatAudioReceiverSink{xiaomiPreparedSink: sink, inspector: i, identity: identity, pid: 42, deviceUID: compatAudioDeviceUID}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := receiver.WaitReceiver(ctx); err != nil {
		t.Fatal(err)
	}
	return receiver, i, identity, sink
}

func TestCompatReceiverRejectsChangedTargetBeforeFirstPCM(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*receiverProbeInspector, *compatRouteTestIdentity)
	}{
		{"externally stopped", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) { i.input.RunningInput = false }},
		{"missing process", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) { i.input.Found = false }},
		{"wrong pid", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) { i.input.PID = 43 }},
		{"wrong input", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) {
			i.input.InputDeviceUIDs = []string{"another-microphone"}
		}},
		{"unknown input", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) { i.input.InputDeviceUIDs = nil }},
		{"multiple inputs", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) {
			i.input.InputDeviceUIDs = []string{compatAudioDeviceUID, "another-microphone"}
		}},
		{"read error", func(i *receiverProbeInspector, _ *compatRouteTestIdentity) {
			i.inspectErr = errors.New("native query failed")
		}},
		{"process identity no longer readable", func(_ *receiverProbeInspector, id *compatRouteTestIdentity) {
			id.setError(processidentity.ErrReadFailed)
		}},
		{"identity changed", func(_ *receiverProbeInspector, id *compatRouteTestIdentity) {
			id.setError(processidentity.ErrIdentityChanged)
		}},
		{"identity changes during snapshot", func(i *receiverProbeInspector, id *compatRouteTestIdentity) {
			i.afterInspect = func() { id.setError(processidentity.ErrIdentityChanged) }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, i, id, s := readyReceiverProbe(t)
			tc.mutate(i, id)
			err := r.TryWrite([]int16{11, -11})
			if err == nil {
				t.Fatal("target loss accepted PCM")
			}
			recoverable := tc.name != "read error" && tc.name != "identity changed" &&
				tc.name != "identity changes during snapshot"
			if retainSourceAfterReceiverLoss(err) != recoverable {
				t.Fatalf("unexpected source capture policy after ready receiver failure: %v", err)
			}
			if s.writes != 0 {
				t.Fatalf("wrote %d blocks after target loss", s.writes)
			}
			i.inspectErr = nil
			i.afterInspect = nil
			i.input = audioroute.ProcessInput{Found: true, PID: 42, RunningInput: true, InputDeviceUIDs: []string{compatAudioDeviceUID}}
			id.setError(nil)
			if err := r.TryWrite([]int16{12}); err == nil {
				t.Fatal("failed receiver resumed after target restarted")
			}
			if err := r.Drain(context.Background()); err == nil {
				t.Fatal("failed receiver reported successful drain")
			}
			if s.writes != 0 || s.drains != 0 {
				t.Fatalf("failed receiver touched sink: writes=%d drains=%d", s.writes, s.drains)
			}
		})
	}
}

func TestCompatReceiverChecksBothDrainBoundaries(t *testing.T) {
	for _, when := range []string{"before", "during"} {
		t.Run(when, func(t *testing.T) {
			r, i, _, s := readyReceiverProbe(t)
			if err := r.TryWrite([]int16{11}); err != nil {
				t.Fatal(err)
			}
			stop := func() { i.input.RunningInput = false }
			if when == "before" {
				stop()
			} else {
				s.onDrain = stop
			}
			if err := r.Drain(context.Background()); err == nil {
				t.Fatal("target stopped but receiver reported successful drain")
			}
			want := 0
			if when == "during" {
				want = 1
			}
			if s.drains != want {
				t.Fatalf("drains=%d want=%d", s.drains, want)
			}
		})
	}
}

func TestCompatReceiverHealthyWritesReuseRecentObservation(t *testing.T) {
	r, i, _, s := readyReceiverProbe(t)
	now := time.Unix(100, 0)
	r.now = func() time.Time { return now }
	for range 20 {
		if err := r.TryWrite([]int16{1}); err != nil {
			t.Fatal(err)
		}
	}
	_, _, _, _, calls := i.snapshot()
	if calls != 1 || s.writes != 20 {
		t.Fatalf("queries=%d writes=%d", calls, s.writes)
	}
	now = now.Add(compatReceiverCheckInterval)
	if err := r.TryWrite([]int16{2}); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, calls = i.snapshot()
	if calls != 2 {
		t.Fatalf("expired observation not refreshed: %d", calls)
	}
	if err := r.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _, _, _, calls = i.snapshot()
	if calls != 4 || s.drains != 1 {
		t.Fatalf("final checks=%d drains=%d", calls, s.drains)
	}
}

func TestCompatReceiverWatchDetectsStopWithoutPCM(t *testing.T) {
	r, i, _, s := readyReceiverProbe(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.WatchReceiver(ctx) }()
	i.setRunning(false)
	select {
	case err := <-done:
		if !errors.Is(err, errCompatReceiverStopped) {
			t.Fatalf("watch error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("watch waited for source PCM")
	}
	if s.writes != 0 || s.drains != 0 {
		t.Fatal("watch started output")
	}
}

func TestCompatReceiverWatchCancellationDoesNotPoisonHealthyReceiver(t *testing.T) {
	r, _, _, s := readyReceiverProbe(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.WatchReceiver(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("watch cancellation=%v", err)
	}
	if err := r.TryWrite([]int16{1}); err != nil {
		t.Fatal(err)
	}
	if s.writes != 1 {
		t.Fatal("cancelled observation changed sink")
	}
}

func TestDoubaoStartupGraphReplacement(t *testing.T) {
	for _, tc := range []struct {
		name string
		next audioroute.ProcessInput
		want error
	}{
		{"same receiver returns", audioroute.ProcessInput{Found: true, PID: 42, RunningInput: true, InputDeviceUIDs: []string{compatAudioDeviceUID}}, nil},
		{"receiver stays idle", audioroute.ProcessInput{Found: true, PID: 42}, errCompatReceiverStopped},
		{"input changed", audioroute.ProcessInput{Found: true, PID: 42, RunningInput: true, InputDeviceUIDs: []string{"other-input"}}, audioroute.ErrInputRouteMismatch},
		{"process exited", audioroute.ProcessInput{}, errCompatRouteTargetMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, i, _, sink := readyReceiverProbe(t)
			r.confirmStartup = true
			at := time.Unix(100, 0)
			r.now = func() time.Time { return at }
			r.startupDeadline = at.Add(2 * time.Second)
			if err := r.TryWrite([]int16{1}); err != nil {
				t.Fatal(err)
			}
			at = at.Add(compatReceiverCheckInterval)
			i.setRunning(false)
			for range 2 {
				if err := r.TryWrite([]int16{2}); !errors.Is(err, audiosession.ErrReceiverTransition) {
					t.Fatalf("idle startup write=%v", err)
				}
			}
			if sink.writes != 1 || r.fault != nil {
				t.Fatalf("pending transition writes=%d fault=%v", sink.writes, r.fault)
			}
			// The observed daily graph handoff lasted 264 ms, spanning more
			// than two polls. No block went to the idle receiver.
			for range 2 {
				at = at.Add(compatReceiverCheckInterval)
				if err := r.TryWrite([]int16{2}); !errors.Is(err, audiosession.ErrReceiverTransition) {
					t.Fatalf("startup rotation: %v", err)
				}
			}
			i.input = tc.next
			at = at.Add(compatReceiverCheckInterval)
			if tc.name == "receiver stays idle" {
				at = r.startupDeadline
			}
			err := r.TryWrite([]int16{2})
			if !errors.Is(err, tc.want) {
				t.Fatalf("resolved write=%v want %v", err, tc.want)
			}
			if tc.want != nil {
				if sink.writes != 1 {
					t.Fatal("retired receiver received more PCM")
				}
				return
			}
			if sink.writes != 2 {
				t.Fatalf("writes=%d", sink.writes)
			}
			at = at.Add(compatReceiverCheckInterval)
			i.setRunning(false)
			if err := r.TryWrite([]int16{3}); !errors.Is(err, errCompatReceiverStopped) {
				t.Fatalf("established receiver stop=%v", err)
			}
		})
	}
}

func TestDoubaoStartupWatchSurvivesAnIdleSnapshotWithoutPCM(t *testing.T) {
	r, inspector, _, sink := readyReceiverProbe(t)
	r.confirmStartup = true
	inspector.setRunning(false)
	observed := make(chan struct{}, 3)
	inspector.afterInspect = func() {
		select {
		case observed <- struct{}{}:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.WatchReceiver(ctx) }()
	for range 2 {
		select {
		case <-observed:
			inspector.setRunning(true)
		case err := <-done:
			t.Fatalf("watch retired during startup: %v", err)
		case <-time.After(time.Second):
			t.Fatal("watch did not recheck the target")
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if sink.writes != 0 || sink.drains != 0 {
		t.Fatal("watch forwarded audio")
	}
}

func TestDoubaoReceiverRechecksRunningInputWithNoPublishedDevices(t *testing.T) {
	for _, startup := range []bool{true, false} {
		name := "established receiver"
		if startup {
			name = "startup handoff"
		}
		t.Run(name, func(t *testing.T) {
			r, inspector, _, sink := readyReceiverProbe(t)
			r.confirmStartup = startup
			at := time.Now()
			r.now = func() time.Time { return at }
			r.startupDeadline = at.Add(time.Second)
			if err := r.TryWrite([]int16{10}); err != nil {
				t.Fatal(err)
			}
			at = at.Add(compatReceiverCheckInterval)
			// Core Audio can still report running input after withdrawing the
			// input device list during a graph replacement.
			inspector.input.InputDeviceUIDs = nil
			block := []int16{17, 18}
			if startup {
				if err := r.TryWrite(block); !errors.Is(err, audiosession.ErrReceiverTransition) || sink.writes != 1 || r.fault != nil {
					t.Fatalf("missing startup device: err=%v writes=%d fault=%v", err, sink.writes, r.fault)
				}
				inspector.input.InputDeviceUIDs = []string{compatAudioDeviceUID}
				inspector.waitInput = func(ctx context.Context) error {
					if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(r.startupDeadline) {
						t.Fatal("missing device opened a new readiness budget")
					}
					return nil
				}
				if err := r.WaitReceiver(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else {
				inspector.afterInspect = func() { inspector.input.InputDeviceUIDs = []string{compatAudioDeviceUID} }
			}
			if err := r.TryWrite(block); err != nil {
				t.Fatal(err)
			}
			if want := [][]int16{{10}, block}; !reflect.DeepEqual(sink.blocks, want) {
				t.Fatalf("accepted blocks=%v, want %v", sink.blocks, want)
			}
		})
	}
}

func TestDoubaoRecheckRespectsOriginalBudgetAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		running, cancel bool
		want            error
	}{
		{"still idle", false, false, errCompatReceiverStopped},
		{"returned at deadline", true, false, nil},
		{"session was cancelled", true, true, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, i, _, _ := readyReceiverProbe(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			i.waitInput = func(wait context.Context) error {
				if limit, ok := wait.Deadline(); !ok || !limit.Equal(r.startupDeadline) {
					t.Fatal("graph transition started a new readiness budget")
				}
				i.setRunning(tc.running)
				if tc.cancel {
					cancel()
					return wait.Err()
				}
				return context.DeadlineExceeded
			}
			r.startupIdle, r.confirmStartup = true, true
			if err := r.WaitReceiver(ctx); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

type outputRouteFaultTransport struct {
	mu           sync.Mutex
	handler      atvv.NativeEventHandler
	stopRequests []byte
	closeCalls   int
}

func (*outputRouteFaultTransport) Ready(ctx context.Context) error { return ctx.Err() }

func (t *outputRouteFaultTransport) RequestStop(_ context.Context, streamID byte) error {
	t.mu.Lock()
	t.stopRequests = append(t.stopRequests, streamID)
	t.mu.Unlock()
	return nil
}

func (t *outputRouteFaultTransport) Close() error {
	t.mu.Lock()
	t.closeCalls++
	t.mu.Unlock()
	return nil
}

func (t *outputRouteFaultTransport) counts() (stops int, closes int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.stopRequests), t.closeCalls
}

type outputRouteFaultSink struct {
	mu          sync.Mutex
	writes      chan []int16
	writeErr    error
	drainErr    error
	writeCalls  atomic.Int32
	closeCalls  atomic.Int32
	faultAfter1 error
}

func newOutputRouteFaultSink(faultAfter1, drainErr error) *outputRouteFaultSink {
	return &outputRouteFaultSink{
		writes:      make(chan []int16, 16),
		faultAfter1: faultAfter1,
		drainErr:    drainErr,
	}
}

func (*outputRouteFaultSink) Prepare(context.Context) error { return nil }

func (s *outputRouteFaultSink) TryWrite(pcm []int16) error {
	call := s.writeCalls.Add(1)
	s.mu.Lock()
	err := s.writeErr
	if call > 1 && s.faultAfter1 != nil {
		err = s.faultAfter1
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.writes <- append([]int16(nil), pcm...)
	return nil
}

func (s *outputRouteFaultSink) Drain(context.Context) error {
	s.mu.Lock()
	err := s.drainErr
	s.mu.Unlock()
	return err
}

func (s *outputRouteFaultSink) Close() error {
	s.closeCalls.Add(1)
	return nil
}

func TestCompatOutputRouteFaultKeepsHealthyATVVSourceAndOwnerForNextPress(t *testing.T) {
	cases := []struct {
		name        string
		faultAfter1 error
		drainErr    error
		expectEarly bool
	}{
		{
			name:        "output route changed during TryWrite",
			faultAfter1: errors.New("audiooutput: queue route changed"),
			expectEarly: true,
		},
		{
			name:        "output queue backpressure timeout",
			faultAfter1: audiooutput.ErrBackpressure,
			expectEarly: true,
		},
		{
			name:     "output queue stopped during Drain",
			drainErr: errors.New("audiooutput: queue stopped unexpectedly"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, queue := liveHostFixture(t, nil)
			keys := &routedEffectsKeySink{}
			if err := s.coordinator.attachOutput(keys); err != nil {
				t.Fatal(err)
			}
			plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
			s.coordinator.resolveVoiceAction = func() (bridge.ActionPlan, error) { return plan, nil }

			root := t.TempDir()
			inputMethods := filepath.Join(root, "Library", "Input Methods")
			executable := filepath.Join(inputMethods, "DoubaoIme.app", "Contents", "MacOS", compatDoubaoExecutableName)
			if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(executable, []byte("fixture"), 0o700); err != nil {
				t.Fatal(err)
			}
			locator := voicetools.Locator{Home: root, InputMethodDirs: []string{inputMethods}}

			inspector := newCompatRouteTestInspector()
			inspector.mu.Lock()
			inspector.processes = []audioroute.ProcessInput{{Found: true, PID: 42}}
			inspector.input = audioroute.ProcessInput{Found: true, PID: 42}
			inspector.mu.Unlock()
			identity := &compatRouteTestIdentity{}

			transport := &outputRouteFaultTransport{}
			deviceOwner, err := atvv.NewDeviceOwner(1, func(h atvv.NativeEventHandler) (atvv.DeviceTransport, error) {
				transport.handler = h
				return transport, nil
			})
			if err != nil {
				t.Fatal(err)
			}

			sinks := []*outputRouteFaultSink{
				newOutputRouteFaultSink(tc.faultAfter1, tc.drainErr),
				newOutputRouteFaultSink(nil, nil),
				newOutputRouteFaultSink(nil, nil),
			}
			var sinkOpens, routeFactoryCalls atomic.Int32
			deps := compatAudioRouteDependencies{
				newInspector: func() (compatAudioInspector, error) { return inspector, nil },
				readSelection: func(context.Context, voicetools.Locator) (compatAudioSelection, error) {
					return compatAudioSelection{}, nil
				},
				requestSelection: func(context.Context, voicetools.Locator, *string) error { return nil },
				captureIdentity:  func(int32, string) (compatProcessIdentity, error) { return identity, nil },
				openDeviceOwner: func(uint64, string) (compatATVVOwner, error) {
					return &nativeCompatATVVOwner{owner: deviceOwner}, nil
				},
				openSink: func(audiooutput.Config) (xiaomiPreparedSink, error) {
					idx := int(sinkOpens.Add(1)) - 1
					if idx >= len(sinks) {
						return nil, errors.New("unexpected sink open")
					}
					return sinks[idx], nil
				},
				idleTimeout: 50 * time.Millisecond,
				idlePoll:    time.Millisecond,
			}

			s.liveAudio.factory = func(ctx context.Context, generation uint64, _ string) (liveAudioRoute, error) {
				if routeFactoryCalls.Add(1) > 1 {
					return nil, errors.New("healthy BLE route was unexpectedly rebuilt")
				}
				return openLiveXiaomiRouteWithDependencies(ctx, generation, "/tmp/libMiMacATVV.dylib", compatDoubaoBundleID, executable, locator, deps)
			}

			s.refreshLiveAudio()
			connection := s.liveAudio.connection
			if connection == nil {
				t.Fatal("live audio connection was not created")
			}
			waitLiveAudioDone(t, connection)

			emit := func(kind atvv.NativeEventKind, data ...byte) {
				t.Helper()
				if err := transport.handler(atvv.NativeEvent{Kind: kind, Bytes: data}); err != nil {
					t.Fatalf("wire event kind=%d: %v", kind, err)
				}
			}
			// Deliver device CAPS so DeviceOwner arms the first SessionSource.
			emit(atvv.NativeEventControlValue, 0x0b, 1, 0, 0xa5, 0x5a, 0, 0x78, 0xcc)
			pumpLiveHost(t, queue, func() bool { return connection.Ready() && s.audioResourcesReady() })

			device, err := bridge.NewDevice("live-host", 1)
			if err != nil {
				t.Fatal(err)
			}
			press := func(id uint64) bridge.PressToken {
				t.Helper()
				p, err := bridge.NewPressToken(device, toolShortcutsTestButton, id)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			edge := func(p bridge.PressToken, kind devices.EdgeKind) {
				t.Helper()
				s.handleDeviceEvent(devices.InputEvent{
					State: devices.InputStateConnected, Device: device,
					Edges: []devices.Edge{{Kind: kind, Press: p}},
				})
			}

			// Press 1: target starts reading MiMac compat device, first ATVV packet succeeds.
			first := press(1)
			edge(first, devices.EdgeDown)
			inspector.setProcessInput(audioroute.ProcessInput{
				Found: true, PID: 42, RunningInput: true, InputDeviceUIDs: []string{compatAudioDeviceUID},
			})
			pumpLiveHost(t, queue, func() bool {
				snap := s.coordinator.core.Snapshot()
				return snap.HasSession && snap.Session.Phase == bridge.PhaseCapturing && snap.Session.Press == first
			})
			emit(atvv.NativeEventControlValue, 0x04, 0x03, 0x02, 0x01)
			emit(atvv.NativeEventAudioValue, 0x70)
			select {
			case got := <-sinks[0].writes:
				if !reflect.DeepEqual(got, []int16{11, 13}) {
					t.Fatalf("first decoded block = %v, want [11 13]", got)
				}
			case <-time.After(time.Second):
				t.Fatal("first ATVV packet did not reach sink")
			}

			// Second ATVV packet triggers MiMac audio output route fault while button is still held.
			emit(atvv.NativeEventAudioValue, 0x70)
			if tc.expectEarly {
				pumpLiveHost(t, queue, func() bool {
					snap := s.coordinator.core.Snapshot()
					return snap.HasSession && len(snap.HeldKeys) == 0
				})
				if snap := s.coordinator.core.Snapshot(); !snap.HasSession || snap.Session.Phase != bridge.PhaseCapturing {
					t.Fatalf("output route fault terminated healthy ATVV capture while held: %+v", snap)
				}
			}

			// Third ATVV packet arrives AFTER output fault, while button is still held.
			emit(atvv.NativeEventAudioValue, 0x70)

			// Physical release + wire AUDIO_STOP finishes Session 1 cleanly.
			edge(first, devices.EdgeUp)
			emit(atvv.NativeEventControlValue, 0x00)
			pumpLiveHost(t, queue, func() bool {
				return !s.coordinator.core.Snapshot().HasSession && s.interruptedRecording != nil &&
					sinks[0].closeCalls.Load() == 1 && connection.Ready() && s.audioResourcesReady()
			})
			if got := s.interruptedRecording; got == nil || got.Status != audiosession.PCMHistoryComplete || len(got.Samples) != 6 {
				t.Fatalf("retained recording after output route fault = %+v, want complete 6 samples", got)
			}
			if _, closes := transport.counts(); closes != 0 || routeFactoryCalls.Load() != 1 || s.liveAudio.connection != connection || connection.sourceFailure() != nil {
				t.Fatalf("output route fault destroyed healthy BLE owner: closes=%d factories=%d same=%t sourceFailure=%v",
					closes, routeFactoryCalls.Load(), s.liveAudio.connection == connection, connection.sourceFailure())
			}

			// Press 2 must continue immediately on the SAME healthy DeviceOwner and fresh sink.
			inspector.setProcessInput(audioroute.ProcessInput{Found: true, PID: 42})
			second := press(2)
			edge(second, devices.EdgeDown)
			inspector.setProcessInput(audioroute.ProcessInput{
				Found: true, PID: 42, RunningInput: true, InputDeviceUIDs: []string{compatAudioDeviceUID},
			})
			pumpLiveHost(t, queue, func() bool {
				snap := s.coordinator.core.Snapshot()
				return snap.HasSession && snap.Session.Phase == bridge.PhaseCapturing && snap.Session.Press == second
			})
			emit(atvv.NativeEventControlValue, 0x04, 0x03, 0x02, 0x02)
			emit(atvv.NativeEventAudioValue, 0xf0)
			select {
			case got := <-sinks[1].writes:
				if !reflect.DeepEqual(got, []int16{-11, -9}) {
					t.Fatalf("second press decoded PCM = %v, want [-11 -9]", got)
				}
			case <-time.After(time.Second):
				t.Fatal("next press did not reach the fresh sink")
			}
			edge(second, devices.EdgeUp)
			emit(atvv.NativeEventControlValue, 0x00)
			pumpLiveHost(t, queue, func() bool {
				return !s.coordinator.core.Snapshot().HasSession && sinks[1].closeCalls.Load() == 1 && connection.Ready()
			})
			inspector.setProcessInput(audioroute.ProcessInput{Found: true, PID: 42})
			if _, closes := transport.counts(); closes != 0 || routeFactoryCalls.Load() != 1 {
				t.Fatalf("next press damaged healthy BLE owner: closes=%d factories=%d", closes, routeFactoryCalls.Load())
			}
		})
	}
}

func TestR7ReceiverResumesSameBlockAfterTransientIdle(t *testing.T) {
	r, i, _, sink := readyReceiverProbe(t)
	faults := 0
	r.onFault = func(error) { faults++ }
	i.setRunning(false)
	i.afterInspect = func() { i.setRunning(true) }
	if err := r.TryWrite([]int16{17}); err != nil || sink.writes != 1 || faults != 0 {
		t.Fatalf("transient idle: write=%v writes=%d faults=%d", err, sink.writes, faults)
	}
	if err := r.TryWrite([]int16{18, 19}); err != nil {
		t.Fatal(err)
	}
	if want := [][]int16{{17}, {18, 19}}; !reflect.DeepEqual(sink.blocks, want) {
		t.Fatalf("accepted blocks=%v, want %v", sink.blocks, want)
	}
	timeline := r.receiverTimeline()
	if timeline.FirstReady.IsZero() || timeline.FirstFalse.Before(timeline.FirstReady) ||
		timeline.TransientRecovered.Before(timeline.FirstFalse) || !timeline.SustainedStop.IsZero() {
		t.Fatalf("transient receipt=%+v", timeline)
	}
}

func TestR7ReceiverConfirmsSustainedIdleBeforeRetainingSource(t *testing.T) {
	r, i, _, sink := readyReceiverProbe(t)
	i.setRunning(false)
	faults := 0
	r.onFault = func(error) { faults++ }
	for range 2 {
		if err := r.TryWrite([]int16{17}); !errors.Is(err, errCompatReceiverStopped) || !retainSourceAfterReceiverLoss(err) {
			t.Fatalf("sustained idle: %v", err)
		}
	}
	_, _, _, _, probes := i.snapshot()
	if probes < 2 || probes > 3 || faults != 1 || sink.writes != 0 {
		t.Fatalf("probes=%d faults=%d writes=%d", probes, faults, sink.writes)
	}
}

func TestR7IdleSnapshotWithDifferentUIDRetiresImmediately(t *testing.T) {
	r, i, _, sink := readyReceiverProbe(t)
	i.input.RunningInput = false
	i.input.InputDeviceUIDs = []string{"other-input"}
	err := r.TryWrite([]int16{17})
	_, _, _, _, probes := i.snapshot()
	if !errors.Is(err, audioroute.ErrInputRouteMismatch) || !retainSourceAfterReceiverLoss(err) || probes != 1 || sink.writes != 0 {
		t.Fatalf("changed UID: error=%v probes=%d writes=%d", err, probes, sink.writes)
	}
}

func TestCompatReceiverStartupRecheckRetainsSourceOnlyForSameTarget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		initial        bool
		identityChange bool
		want           error
		retain         bool
	}{
		{name: "first readiness", initial: true, want: audioroute.ErrInputRouteMismatch},
		{name: "same target after readiness", want: errCompatActiveRouteChanged, retain: true},
		{name: "identity changes during recheck", identityChange: true, want: processidentity.ErrIdentityChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, i, id, sink := readyReceiverProbe(t)
			if tc.initial {
				r.ready = false
			} else {
				r.confirmStartup = true
				i.setRunning(false)
				if err := r.TryWrite([]int16{17}); !errors.Is(err, audiosession.ErrReceiverTransition) {
					t.Fatalf("enter startup recheck: %v", err)
				}
			}
			i.waitInput = func(context.Context) error {
				if tc.identityChange {
					id.setError(processidentity.ErrIdentityChanged)
				}
				return audioroute.ErrInputRouteMismatch
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := r.WaitReceiver(ctx)
			if !errors.Is(err, tc.want) || retainSourceAfterReceiverLoss(err) != tc.retain || sink.writes != 0 {
				t.Fatalf("wait error=%v retain=%t writes=%d", err, retainSourceAfterReceiverLoss(err), sink.writes)
			}
			if tc.retain && !errors.Is(err, audioroute.ErrInputRouteMismatch) {
				t.Fatalf("missing observed input mismatch: %v", err)
			}
			if tc.retain {
				i.setRunning(true)
				if err := r.TryWrite([]int16{18}); !errors.Is(err, tc.want) || sink.writes != 0 {
					t.Fatalf("receiver reopened after route change: error=%v writes=%d", err, sink.writes)
				}
			}
		})
	}
}
