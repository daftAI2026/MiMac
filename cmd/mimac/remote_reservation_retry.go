package main

import (
	"errors"
	"time"

	"mimac.local/mimac/internal/adapters/xiaomi"
)

const remoteReservationRetryBudget = 2 * time.Second

var remoteReservationRetryBackoff = [...]time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	400 * time.Millisecond,
	800 * time.Millisecond,
}

type remoteReservationRetryTimer interface {
	Stop() bool
}

type remoteReservationRetryAfterFunc func(time.Duration, func()) remoteReservationRetryTimer

type reservationPhase uint8

const (
	reservationIdle reservationPhase = iota
	reservationWaiting
	reservationExhausted
	reservationFailed
)

// remoteReservationRetry owns one bounded attempt sequence for one device
// generation. Its epoch is independent of the device generation so an old
// timer callback cannot revive a later enable intent for the same generation.
type remoteReservationRetry struct {
	generation uint64
	epoch      uint64
	phase      reservationPhase
	startedAt  time.Time
	lastErr    error
	nextDelay  int
	timer      remoteReservationRetryTimer
}

func (r *remoteReservationRetry) reset(phase reservationPhase, generation uint64, err error) {
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = remoteReservationRetry{epoch: r.epoch + 1}
	if generation != 0 {
		r.phase, r.generation, r.lastErr = phase, generation, err
	}
}

func (r *remoteReservationRetry) begin(generation uint64, now time.Time, err error) uint64 {
	r.reset(reservationWaiting, generation, err)
	r.startedAt = now
	return r.epoch
}

func (r *remoteReservationRetry) cancel() { r.reset(reservationIdle, 0, nil) }

func (r *remoteReservationRetry) current(generation, epoch uint64) bool {
	return r.phase == reservationWaiting && r.generation == generation && r.epoch == epoch
}

func (r *remoteReservationRetry) blocks(generation uint64) bool {
	return generation != 0 && r.generation == generation
}

// Within an epoch each backoff slot is issued once. Claim it before any
// host work so repeated posts cannot run or consume a replacement timer.
func (r *remoteReservationRetry) timerFired(generation, epoch uint64, attempt int) bool {
	if !r.current(generation, epoch) || attempt != r.nextDelay || r.timer == nil {
		return false
	}
	r.timer = nil
	return true
}

func (r *remoteReservationRetry) nextDelayAt(now time.Time) (time.Duration, bool) {
	if r.phase != reservationWaiting || r.timer != nil {
		return 0, false
	}
	deadline := r.startedAt.Add(remoteReservationRetryBudget)
	if r.nextDelay >= len(remoteReservationRetryBackoff) {
		r.exhaust()
		return 0, false
	}
	delay := remoteReservationRetryBackoff[r.nextDelay]
	if !now.Add(delay).Before(deadline) {
		r.exhaust()
		return 0, false
	}
	r.nextDelay++
	return delay, true
}

func (r *remoteReservationRetry) exhaust() {
	r.reset(reservationExhausted, r.generation, r.lastErr)
}

var errRemoteReservationRetryDispatcherUnavailable = errors.New("remote control: retry dispatcher is unavailable")

func (s *shell) remoteReservationRetryNow() time.Time {
	if s.remoteState.retryNow != nil {
		return s.remoteState.retryNow()
	}
	return time.Now()
}

func (s *shell) beginRemoteReservationRetry(generation uint64, err error, deferArm bool) bool {
	if generation == 0 || err == nil || !errors.Is(err, xiaomi.ErrVoiceMappingServiceNotReady) || s.remoteState.reservation != nil {
		return false
	}
	retry := &s.remoteState.reservationRetry
	if !retry.blocks(generation) {
		retry.begin(generation, s.remoteReservationRetryNow(), err)
	}
	s.remoteState.err = retry.lastErr
	if retry.phase == reservationWaiting {
		s.remoteState.err = nil
	}
	s.syncVoiceBinding()
	if !deferArm {
		s.armRemoteReservationRetry()
	}
	s.invalidateDeviceView()
	return true
}

func (s *shell) armRemoteReservationRetry() {
	retry := &s.remoteState.reservationRetry
	if retry.phase == reservationWaiting && retry.timer == nil {
		s.scheduleRemoteReservationRetry(retry.generation, retry.epoch)
	}
}

func (s *shell) scheduleRemoteReservationRetry(generation, epoch uint64) bool {
	retry := &s.remoteState.reservationRetry
	if !retry.current(generation, epoch) || retry.timer != nil {
		return false
	}
	delay, ok := retry.nextDelayAt(s.remoteReservationRetryNow())
	if !ok {
		s.remoteState.err = retry.lastErr
		s.syncVoiceBinding()
		s.invalidateDeviceView()
		return false
	}
	after := s.remoteState.retryAfter
	if after == nil {
		after = func(delay time.Duration, fn func()) remoteReservationRetryTimer {
			return time.AfterFunc(delay, fn)
		}
	}
	post := s.remoteState.postMain
	if post == nil {
		retry.lastErr = errors.Join(retry.lastErr, errRemoteReservationRetryDispatcherUnavailable)
		retry.exhaust()
		s.remoteState.err = retry.lastErr
		s.syncVoiceBinding()
		s.invalidateDeviceView()
		return false
	}
	attempt := retry.nextDelay
	retry.timer = after(delay, func() {
		go post(func() { s.fireRemoteReservationRetry(generation, epoch, attempt) })
	})
	return true
}

func (s *shell) fireRemoteReservationRetry(generation, epoch uint64, attempt int) {
	retry := &s.remoteState.reservationRetry
	if !retry.timerFired(generation, epoch, attempt) {
		return
	}
	if !s.remoteReservationRetryEligible(generation) {
		s.cancelRemoteReservationRetry()
	} else if !s.remoteReservationRetryNow().Before(retry.startedAt.Add(remoteReservationRetryBudget)) {
		retry.exhaust()
		s.remoteState.err = retry.lastErr
	} else {
		err := s.acquireRemoteReservation(generation, false)
		switch {
		case err == nil && s.remoteState.reservation != nil && s.remoteState.reservationGeneration == generation:
			s.cancelRemoteReservationRetry()
			s.remoteState.err = nil
			s.syncVoiceBinding()
			s.refreshRemoteOutput(false)
			s.invalidateDeviceView()
			return
		case s.remoteState.reservation == nil && errors.Is(err, xiaomi.ErrVoiceMappingServiceNotReady):
			retry.lastErr = err
			s.remoteState.err = nil
			if !s.scheduleRemoteReservationRetry(generation, epoch) {
				return
			}
		case err != nil:
			s.failRemoteReservation(generation, err)
		case s.remoteState.reservation == nil:
			s.failRemoteReservation(generation, errRemoteNoReservation)
		default:
			s.cancelRemoteReservationRetry()
		}
	}
	s.syncVoiceBinding()
	s.invalidateDeviceView()
}

func (s *shell) failRemoteReservation(generation uint64, err error) {
	s.invalidateQueuedRemoteReserve()
	s.remoteState.reservationRetry.reset(reservationFailed, generation, err)
	s.remoteState.err = err
}

// Used after both reconnect and cleanup. Startup defers arming the timer
// until the plugin is enabled.
func (s *shell) reserveConnectedRemote(generation uint64) {
	if err := s.acquireRemoteReservation(generation, false); err != nil && !s.beginRemoteReservationRetry(generation, err, false) {
		s.failRemoteReservation(generation, err)
	}
}

func (s *shell) remoteReservationRetryEligible(generation uint64) bool {
	if s.closing || s.powerInputBlocked() || s.remoteState.cleanupInFlight || s.remoteState.stopPending ||
		!s.remoteEnabled() || s.coordinator == nil || s.remoteState.reserveInFlight || s.remoteState.reservation != nil {
		return false
	}
	snapshot := s.coordinator.core.Snapshot()
	return snapshot.Connected && snapshot.Generation == generation
}

func (s *shell) cancelRemoteReservationRetry() {
	s.remoteState.reservationRetry.cancel()
	s.invalidateQueuedRemoteReserve()
	if errors.Is(s.remoteState.err, xiaomi.ErrVoiceMappingServiceNotReady) {
		s.remoteState.err = nil
	}
}

func (s *shell) invalidateQueuedRemoteReserve() {
	s.remoteState.reserveQueueSequence++
	s.remoteState.reserveQueued = 0
}
