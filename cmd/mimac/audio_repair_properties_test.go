package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

// Exhaust the independent receipt gates: rearming needs a nonempty source
// read, a matching terminal session, completed cleanup, stable Core/live
// generations, and the same non-nil live connection.
func TestSourcePCMRearmPredicateExhaustiveModel(t *testing.T) {
	device, err := bridge.NewDevice("audio-repair-model", 1)
	testutil.NoError(t, err)
	core, err := bridge.NewCore(bridge.NewAudioBinding())
	testutil.NoError(t, err)
	for _, event := range []bridge.Event{bridge.DeviceConnected(device), bridge.RouteAvailable(true)} {
		_, err := core.Step(event)
		testutil.NoError(t, err)
	}
	press, err := bridge.NewPressToken(device, toolShortcutsTestButton, 1)
	testutil.NoError(t, err)
	_, err = core.Step(bridge.VoiceBegan(press))
	testutil.NoError(t, err)
	before := core.Snapshot()
	if !before.HasSession {
		t.Fatal("model did not create a voice session")
	}
	token := before.Session.Token
	_, err = core.Step(bridge.SourceFailed(token))
	testutil.NoError(t, err)
	after := core.Snapshot()

	const gateCount = 10
	for mask := 0; mask < 1<<gateCount; mask++ {
		for _, kind := range []string{"failed", "drained"} {
			completion := audiosession.Completion{SourcePCMRead: mask&1 != 0}
			if mask&2 == 0 {
				completion.CleanupFailed = true
			}
			if mask&4 != 0 {
				if kind == "failed" {
					completion.Event = bridge.SourceFailed(token)
				} else {
					completion.Event = bridge.SourceDrained(token)
				}
			} else {
				completion.Event = bridge.SourcePrepared(token, "ready")
			}

			beforeCase := before
			beforeCase.HasSession = mask&8 != 0
			if mask&16 == 0 {
				beforeCase.Session.Token = bridge.SessionToken{}
			}
			afterCase := after
			afterCase.HasSession = mask&32 == 0
			if mask&64 == 0 {
				afterCase.Generation++
			}
			liveGeneration := before.Generation
			if mask&128 == 0 {
				liveGeneration++
			}
			host := &liveAudioConnection{}
			if mask&256 == 0 {
				host = nil
			}
			current := host
			if mask&512 == 0 {
				current = &liveAudioConnection{}
			}

			want := mask == (1<<gateCount)-1
			got := sourcePCMReceiptMatchesCurrentLiveSession(completion, beforeCase, afterCase, host, current, liveGeneration)
			if got != want {
				t.Fatalf("mask=%010b event=%s accepted=%t want=%t", mask, kind, got, want)
			}
		}
	}
}

// Every possible optional saved value and external selection is checked at
// lease close. A confirmed route may restore only while the current value is
// still MiMac's compatibility UID; any other value belongs to the user.
func TestConfirmedSelectionLeaseModelPreservesExternalChoices(t *testing.T) {
	optional := func(value string, set bool) *string {
		if !set {
			return nil
		}
		copy := value
		return &copy
	}
	savedValues := []*string{
		optional("", false), optional("", true), optional("saved-input", true), optional(compatAudioDeviceUID, true),
	}
	currentValues := []*string{
		optional("", false), optional("", true), optional("user-headset-a", true),
		optional("user-headset-b", true), optional(compatAudioDeviceUID, true),
	}
	for savedIndex, saved := range savedValues {
		for currentIndex, current := range currentValues {
			t.Run(fmt.Sprintf("saved-%d/current-%d", savedIndex, currentIndex), func(t *testing.T) {
				state := &preparedSelectionState{current: cloneMicrophoneOptional(saved)}
				route, _, _, _, requests, _, _ := compatRouteTestFixtureForTarget(
					t, doubaoAudioRouteTarget(), saved, nil, nil, nil, state.configure,
				)
				if !route.preparedSelectionConfirmed {
					t.Fatal("fixture did not confirm the prepared compatibility selection")
				}
				testutil.NoError(t, route.BeforeStart(context.Background()))
				state.current = cloneMicrophoneOptional(current)

				if err := route.Close(context.Background()); err != nil {
					t.Fatalf("close route: %v", err)
				}
				wantCurrent := current
				wantRequests := 1 // Initial preparation only.
				if current != nil && *current == compatAudioDeviceUID {
					wantCurrent = saved
					wantRequests++
				}
				if !equalOptionalAudioRepairString(state.current, wantCurrent) {
					t.Fatalf("current=%v want=%v", state.current, wantCurrent)
				}
				if got := len(requests.snapshot()); got != wantRequests {
					t.Fatalf("selection writes=%d want=%d", got, wantRequests)
				}
			})
		}
	}
}

func equalOptionalAudioRepairString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// Concurrent Reads must share one readiness negotiation, while health remains
// observable during that negotiation (for example, before a remote START).
func TestRateCheckedSourceConcurrentReadinessDoesNotBlockHealth(t *testing.T) {
	for _, readers := range []int{1, 2, 8, 32} {
		t.Run(fmt.Sprintf("readers-%d", readers), func(t *testing.T) {
			underlying := &audioRepairNegotiatingSource{
				readyEntered: make(chan struct{}, readers),
				readyRelease: make(chan struct{}),
			}
			var releaseOnce sync.Once
			releaseReady := func() { releaseOnce.Do(func() { close(underlying.readyRelease) }) }
			defer releaseReady()
			checked := &xiaomiRateCheckedSource{inner: underlying, expectedRate: 16000}

			readErrors := make(chan error, readers)
			var reads sync.WaitGroup
			for range readers {
				reads.Add(1)
				go func() {
					defer reads.Done()
					_, err := checked.Read(context.Background(), make([]int16, 320))
					readErrors <- err
				}()
			}
			select {
			case <-underlying.readyEntered:
			case <-time.After(time.Second):
				releaseReady()
				reads.Wait()
				t.Fatal("readiness negotiation did not start")
			}

			health, returned := probeAudioRepairHealth(checked)
			fault := errors.New("synthetic transport loss during readiness")
			underlying.setHealthError(fault)
			faultHealth, faultReturned := probeAudioRepairHealth(checked)
			releaseReady()
			reads.Wait()
			for range readers {
				if err := <-readErrors; err != nil {
					t.Fatalf("read after readiness: %v", err)
				}
			}
			readyCalls, readCalls := underlying.counts()
			if !returned || health != nil || !faultReturned || !errors.Is(faultHealth, fault) {
				t.Fatalf("health while readiness pending: first=(%v,%t) fault=(%v,%t)", health, returned, faultHealth, faultReturned)
			}
			if readyCalls != 1 || readCalls != readers {
				t.Fatalf("ready calls=%d reads=%d, want 1 and %d", readyCalls, readCalls, readers)
			}
		})
	}
}

func probeAudioRepairHealth(source *xiaomiRateCheckedSource) (error, bool) {
	result := make(chan error, 1)
	go func() { result <- source.Err() }()
	select {
	case err := <-result:
		return err, true
	case <-time.After(100 * time.Millisecond):
		return nil, false
	}
}

type audioRepairNegotiatingSource struct {
	mu           sync.Mutex
	readyEntered chan struct{}
	readyRelease chan struct{}
	readyCalls   int
	readCalls    int
	healthErr    error
}

func (s *audioRepairNegotiatingSource) Ready(ctx context.Context) (int, error) {
	s.mu.Lock()
	s.readyCalls++
	s.mu.Unlock()
	select {
	case s.readyEntered <- struct{}{}:
	default:
	}
	select {
	case <-s.readyRelease:
		return 16000, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (s *audioRepairNegotiatingSource) Read(_ context.Context, dst []int16) (int, error) {
	s.mu.Lock()
	s.readCalls++
	s.mu.Unlock()
	if len(dst) == 0 {
		return 0, nil
	}
	dst[0] = 1
	return 1, nil
}

func (*audioRepairNegotiatingSource) Stop(context.Context) error { return nil }
func (*audioRepairNegotiatingSource) Close() error               { return nil }

func (s *audioRepairNegotiatingSource) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.healthErr
}

func (s *audioRepairNegotiatingSource) setHealthError(err error) {
	s.mu.Lock()
	s.healthErr = err
	s.mu.Unlock()
}

func (s *audioRepairNegotiatingSource) counts() (ready, reads int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readyCalls, s.readCalls
}

var _ audiosession.Source = (*audioRepairNegotiatingSource)(nil)
var _ interface {
	Ready(context.Context) (int, error)
} = (*audioRepairNegotiatingSource)(nil)
var _ interface{ Err() error } = (*audioRepairNegotiatingSource)(nil)
