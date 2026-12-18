package main

import (
	"errors"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/xiaomi"
)

func TestRemoteReserveCallbackConsumedOnce(t *testing.T) {
	s, queue := liveHostFixture(t, nil)
	s.remoteState.reservation = nil
	s.remoteState.reservationGeneration = 0
	s.remoteState.snapshotPath = t.TempDir() + "/mapping.plist"
	calls := 0
	s.remoteState.reserve = func(string) (remoteVoiceReservation, error) {
		calls++
		return &remoteTestReservation{}, nil
	}
	s.queueRemoteReserve(1)
	posted := awaitToolCallback(t, queue)
	// The original callback runs while cleanup owns the device. Replaying
	// it after cleanup must not acquire a reservation without a fresh request.
	s.remoteState.cleanupInFlight = true
	posted()
	s.remoteState.cleanupInFlight = false
	posted()
	if calls != 0 || s.remoteState.reserveQueued != 0 {
		t.Fatalf("consumed callback resurrected a reservation: calls=%d", calls)
	}
	s.queueRemoteReserve(1)
	fresh := awaitToolCallback(t, queue)
	posted()
	if s.remoteState.reserveQueued != 1 {
		t.Fatal("old callback consumed its replacement")
	}
	fresh()
	if calls != 1 {
		t.Fatalf("fresh request: calls=%d", calls)
	}
}

func TestRemoteRetryStrictDeadlineProperty(t *testing.T) {
	start := time.Unix(0, 0)
	for i, d := range remoteReservationRetryBackoff {
		for _, delta := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
			var retry remoteReservationRetry
			epoch := retry.begin(1, start, xiaomi.ErrVoiceMappingServiceNotReady)
			for j := 0; j < i; j++ {
				if _, ok := retry.nextDelayAt(start); !ok {
					t.Fatal("prefix exhausted")
				}
			}
			due := start.Add(remoteReservationRetryBudget + delta)
			got, ok := retry.nextDelayAt(due.Add(-d))
			if ok != (delta < 0) || ok && got != d || retry.current(1, epoch) != ok || !retry.blocks(1) {
				t.Errorf("slot=%d deadline offset=%v got=%v admitted=%v", i, delta, got, ok)
			}
		}
	}
}

func TestRemoteRetryDispatcherFailureRemainsObservable(t *testing.T) {
	s, _, queue, clock, _, _ := newRemoteReservationRetryFixture(t, 1)
	s.remoteState.reserve = func(string) (remoteVoiceReservation, error) { return nil, xiaomi.ErrVoiceMappingServiceNotReady }
	enableRemoteRetryTestPlugin(t, s)
	clock.fireNext()
	callback := remoteDispatch(t, queue)
	s.remoteState.postMain = nil
	callback()
	if !errors.Is(s.remoteState.err, errRemoteReservationRetryDispatcherUnavailable) || !errors.Is(s.remoteState.err, xiaomi.ErrVoiceMappingServiceNotReady) {
		t.Fatalf("lost retry cause: %v", s.remoteState.err)
	}
}

func TestRemoteRetryClaimModel(t *testing.T) {
	for _, phase := range []reservationPhase{reservationIdle, reservationWaiting, reservationExhausted, reservationFailed} {
		for slot := 1; slot <= len(remoteReservationRetryBackoff); slot++ {
			for mask := 0; mask < 16; mask++ {
				r := remoteReservationRetry{}
				r.begin(1, time.Unix(0, 0), xiaomi.ErrVoiceMappingServiceNotReady)
				switch phase {
				case reservationIdle:
					r.cancel()
				case reservationExhausted:
					r.exhaust()
				case reservationFailed:
					r.reset(phase, 1, errRemoteNoReservation)
				}
				if phase == reservationWaiting {
					r.nextDelay = slot
					if mask&1 != 0 {
						r.timer = &remoteRetryFakeTimer{}
					}
				}
				old := r
				g, e, n := uint64(1+mask>>1&1), r.epoch+uint64(mask>>2&1), slot-(mask>>3&1)
				got := r.timerFired(g, e, n)
				want := phase == reservationWaiting && mask == 1
				if got != want || !got && old != r || got && (r.timer != nil || r.timerFired(g, e, n)) {
					t.Fatalf("phase=%d slot=%d mask=%04b accepted=%v", phase, slot, mask, got)
				}
			}
		}
	}
}
