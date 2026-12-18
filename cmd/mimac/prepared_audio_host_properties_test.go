package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/testutil"
)

type preparedHostHealthSource struct {
	*hostPCMSource
	mu       sync.Mutex
	err      error
	errCalls int
}

func (s *preparedHostHealthSource) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errCalls++
	return s.err
}

func (s *preparedHostHealthSource) fail(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *preparedHostHealthSource) healthQueries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errCalls
}

// Exercise source health at the receiver gate and receiver loss after the
// gate through the real audio-session plugin and physical voice binding.
func TestPreparedAudioHostCombinesHealthGateAndReceiverWatch(t *testing.T) {
	for _, failAt := range []string{"receiver preparation", "active receiver watch"} {
		t.Run(failAt, func(t *testing.T) {
			sourceErr := errors.New("prepared source failed during receiver handoff")
			receiverErr := errors.New("active receiver stopped")
			type preparedSet struct {
				source *preparedHostHealthSource
				sink   *hostPCMSink
			}
			sets := make(chan preparedSet, 4)
			waitEntered, watchEntered := make(chan struct{}, 1), make(chan struct{}, 1)
			var waits, watches atomic.Int32
			owner, err := newPreparedAudioOwner(func(context.Context) (audiosession.Resources, error) {
				set := preparedSet{source: &preparedHostHealthSource{hostPCMSource: newHostPCMSource()}, sink: newHostPCMSink()}
				sets <- set
				resources := audiosession.Resources{Source: set.source, Sink: set.sink, SampleRate: 16000}
				resources.WaitReceiver = func(context.Context) error {
					waits.Add(1)
					waitEntered <- struct{}{}
					if failAt == "receiver preparation" {
						set.source.fail(sourceErr)
					}
					return nil
				}
				resources.WatchReceiver = func(ctx context.Context) error {
					watches.Add(1)
					watchEntered <- struct{}{}
					if failAt == "active receiver watch" {
						return receiverErr
					}
					<-ctx.Done()
					return ctx.Err()
				}
				return resources, nil
			})
			testutil.NoError(t, err)
			testutil.NoError(t, owner.Start())
			waitPreparedAudio(t, owner.Ready)
			first := <-sets

			host := &shell{}
			testutil.NoError(t, host.setupPluginsWith(nil))
			tasks := make(chan func(), 8)
			host.audioPost = func(fn func()) { tasks <- fn }
			host.audioResources = owner.Prepare
			host.audioResourcesReady = owner.Ready
			testutil.NoError(t, host.plugins.Enable(audioSessionPlugin))
			t.Cleanup(func() {
				if audioHost := host.audioSession; audioHost != nil {
					audioHost.cancel()
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					if err := audioHost.close(ctx); err != nil {
						t.Errorf("close audio host: %v", err)
					}
					cancel()
				}
				if host.plugins != nil {
					if host.audioSession != nil {
						if err := host.plugins.Disable(audioSessionPlugin); err != nil {
							t.Errorf("disable audio plugin: %v", err)
						}
					}
					if err := host.plugins.Close(); err != nil {
						t.Errorf("close plugins: %v", err)
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				if err := owner.Close(ctx); err != nil {
					t.Errorf("close prepared owner: %v", err)
				}
				cancel()
			})
			keys := &routedEffectsKeySink{}
			testutil.NoError(t, host.coordinator.attachOutput(keys))
			plan := voiceAudioTestPlan(t, bridge.ActionHold, bridge.RequestStart, bridge.RequestFinish, "RightCommand")
			host.coordinator.voiceButton = "voice"
			host.coordinator.preflightAction = func(bridge.ActionPlan) error { return nil }
			host.coordinator.resolveVoiceAction = func() (bridge.ActionPlan, error) { return plan, nil }
			testutil.NoError(t, host.coordinator.step(bridge.ScopeAvailable(true)))
			device, err := bridge.NewDevice("prepared-audio-host-test", 301)
			testutil.NoError(t, err)
			press := voiceAudioTestPress(t, device, 1)
			acceptVoiceAudioEdge(t, host.coordinator, device, press, devices.EdgeDown)
			if host.coordinator.voiceAudioBinding == nil {
				t.Fatal("audio plugin did not install physical voice binding")
			}
			waitHostSignal(t, waitEntered)

			if failAt == "active receiver watch" {
				runHostTask(t, tasks) // SourcePrepared opens Core's gate.
				waitHostSignal(t, watchEntered)
			}
			runHostTask(t, tasks) // SourceFailed is serialized through the host/Core owner.
			acceptVoiceAudioEdge(t, host.coordinator, device, press, devices.EdgeUp)
			waitHostSignal(t, first.sink.closed)

			if len(keys.batches) == 0 || host.coordinator.core.Snapshot().HasSession || len(host.coordinator.core.Snapshot().PressedButtons) != 0 {
				t.Fatalf("host/Core did not retire the failed session: core=%+v effects=%v", host.coordinator.core.Snapshot(), keys.batches)
			}
			select {
			case pcm := <-first.sink.writes:
				t.Fatalf("failed receiver path delivered PCM: %v", pcm)
			default:
			}
			if waits.Load() != 1 {
				t.Fatalf("receiver preparation calls=%d, want 1", waits.Load())
			}
			if failAt == "receiver preparation" {
				if watches.Load() != 0 || !errors.Is(owner.sourceFailure(), sourceErr) || !errors.Is(owner.Error(), sourceErr) {
					t.Fatalf("source fault was not retained before readiness: watch=%d source=%v owner=%v ready=%t", watches.Load(), owner.sourceFailure(), owner.Error(), owner.Ready())
				}
				before := first.source.healthQueries()
				for i := 0; i < 20; i++ {
					if !errors.Is(owner.Error(), sourceErr) {
						t.Fatalf("repeated source observation %d lost fault", i)
					}
				}
				if first.source.healthQueries() != before {
					t.Fatalf("repeated fault observations re-queried source: before=%d after=%d", before, first.source.healthQueries())
				}
			} else if watches.Load() != 1 || host.report.AudioError == "" {
				t.Fatalf("active receiver loss was not reported: watches=%d report=%+v", watches.Load(), host.report)
			}
		})
	}
}
