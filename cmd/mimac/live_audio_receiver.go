// [INPUT] Target process input activity and the prepared microphone route.
// [OUTPUT] Receiver readiness or a scoped route fault that can preserve source PCM.
// [POS] Compatibility receiver observation and route validation. Update CLAUDE.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/platform/audioroute"
	"mimac.local/mimac/internal/platform/processidentity"
)

const (
	compatReceiverCheckInterval   = 100 * time.Millisecond
	compatReceiverConfirmInterval = 30 * time.Millisecond
	compatReceiverConfirmBudget   = 120 * time.Millisecond
)

var (
	errCompatActiveReceiverMissing = fmt.Errorf("previously ready receiver: %w", errCompatRouteTargetMissing)
	errCompatReceiverUnready       = errors.New("mimac-compat route: receiver has not passed readiness")
	errCompatReceiverStopped       = errors.New("mimac-compat route: captured target stopped receiving input")
	errCompatActiveRouteChanged    = errors.New("mimac-compat route: captured receiver route changed")
	errCompatOutputRouteFailed     = errors.New("mimac-compat route: MiMac audio output route failed")
)

// These outcomes end delivery to the current target or MiMac output queue while
// the verified device source remains healthy. Finish the same physical press
// without resolving another recipient.
func retainSourceAfterReceiverLoss(err error) bool {
	return errors.Is(err, errCompatReceiverStopped) ||
		errors.Is(err, errCompatActiveReceiverMissing) ||
		errors.Is(err, errCompatActiveRouteChanged) ||
		errors.Is(err, errCompatOutputRouteFailed) ||
		(errors.Is(err, audiooutput.ErrBackpressure) && errors.Is(err, context.DeadlineExceeded))
}

// This adapter owns observation of the target, not the voice state machine.
// A fault stays latched for this resource generation. Runtime owns cancellation
// and joins WatchReceiver before releasing the source or sink.
type compatAudioReceiverSink struct {
	xiaomiPreparedSink
	inspector compatAudioInspector
	identity  compatProcessIdentity
	pid       int32
	deviceUID string
	onFault   func(error)
	onDrained func()

	// At startup Doubao can replace its active input graph under the same PID.
	// Keep the first readiness deadline across one such replacement.
	confirmStartup  bool
	startupIdle     bool
	startupDeadline time.Time

	mu        sync.Mutex
	ready     bool
	fault     error
	checkedAt time.Time
	now       func() time.Time
	timeline  atomic.Pointer[audiosession.ReceiverTimeline]
}

func (s *compatAudioReceiverSink) WaitReceiver(ctx context.Context) error {
	if s == nil || s.inspector == nil || s.identity == nil || s.pid <= 0 || s.deviceUID != compatAudioDeviceUID {
		return errors.New("mimac-compat route: receiver guard is incomplete")
	}
	if ctx == nil {
		return audioroute.ErrReadinessDeadlineRequired
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	rechecking, deadline, fault := s.ready, s.startupDeadline, s.fault
	s.mu.Unlock()
	if fault != nil {
		return fault
	}
	waitCtx := ctx
	if rechecking {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	if err := s.identity.Check(); err != nil {
		return fmt.Errorf("mimac-compat route: verify target before receiver wait: %w", err)
	}
	waitErr := s.inspector.WaitForInput(waitCtx, s.pid, s.deviceUID)
	routeChanged := rechecking && errors.Is(waitErr, audioroute.ErrInputRouteMismatch)
	if waitErr != nil && !routeChanged {
		if !rechecking || !errors.Is(waitErr, context.DeadlineExceeded) || ctx.Err() != nil {
			return waitErr
		}
		// The watcher may have seen the replacement as the startup budget
		// expired. Resolve against the live route before retiring this session.
		if observed := s.checkReceiver(true); observed != nil {
			return observed
		}
	}
	if err := s.identity.Check(); err != nil {
		return fmt.Errorf("mimac-compat route: verify target after receiver wait: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault != nil {
		return s.fault
	}
	if routeChanged {
		// The same previously ready receiver changed input during the startup
		// handoff. Stop writing to it and let Runtime finish the physical press.
		s.fault = errors.Join(errCompatActiveRouteChanged, waitErr)
		if s.onFault != nil {
			s.onFault(s.fault)
		}
		return s.fault
	}
	if rechecking {
		s.markReceiverTime("transient_recovered")
		s.confirmStartup, s.startupIdle = false, false
		s.checkedAt = s.clock()
	} else {
		s.startupDeadline, _ = ctx.Deadline()
		s.markReceiverTime("first_ready")
	}
	s.ready = true
	return nil
}

func (s *compatAudioReceiverSink) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Native identity and input-property reads are serialized off the UI thread.
// Their result is a snapshot, not an atomic lease on a third-party recorder.
// An in-flight native query cannot be interrupted by a context deadline.
func (s *compatAudioReceiverSink) checkReceiver(force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault != nil {
		return s.fault
	}
	if !s.ready {
		s.fault = errCompatReceiverUnready
		return s.fault
	}
	if !force && !s.checkedAt.IsZero() && s.clock().Before(s.checkedAt.Add(compatReceiverCheckInterval)) {
		if s.startupIdle {
			return audiosession.ErrReceiverTransition
		}
		return nil
	}
	observed := s.observeReceiver()
	if errors.Is(observed, errCompatReceiverStopped) {
		s.markReceiverTime("first_false")
		if !force && s.confirmStartup && s.clock().Before(s.startupDeadline) {
			s.startupIdle = true
			s.checkedAt = s.clock()
			return audiosession.ErrReceiverTransition
		}
		// Hold the first unaccepted block on the caller's stack. Serializing
		// these probes also keeps the watcher from retiring a recovered graph.
		// The existing startup deadline handles the separate initial handoff.
		if !s.startupIdle {
			observed = s.confirmReceiverIdle()
		}
		if errors.Is(observed, errCompatReceiverStopped) {
			s.markReceiverTime("sustained_stop")
		} else if observed == nil {
			s.markReceiverTime("transient_recovered")
		}
	} else if observed == nil && s.startupIdle {
		s.markReceiverTime("transient_recovered")
	}
	if errors.Is(observed, errCompatRouteTargetMissing) {
		observed = errors.Join(errCompatActiveReceiverMissing, observed)
	}
	if errors.Is(observed, audioroute.ErrInputRouteMismatch) {
		observed = errors.Join(errCompatActiveRouteChanged, observed)
	}

	s.fault = observed
	if s.fault == nil {
		if s.startupIdle || !s.clock().Before(s.startupDeadline) {
			s.confirmStartup = false
		}
		s.startupIdle = false
		s.checkedAt = s.clock()
	} else if s.onFault != nil {
		s.onFault(s.fault)
	}
	return s.fault
}

// The budget bounds scheduling of retries. A Core Audio property read
// already in flight is synchronous and can outlast that budget.
func (s *compatAudioReceiverSink) confirmReceiverIdle() error {
	deadline := time.Now().Add(compatReceiverConfirmBudget)
	for range 2 {
		if time.Until(deadline) < compatReceiverConfirmInterval {
			break
		}
		time.Sleep(compatReceiverConfirmInterval)
		if !time.Now().Before(deadline) {
			break
		}
		if observed := s.observeReceiver(); !errors.Is(observed, errCompatReceiverStopped) {
			return observed
		}
	}
	return errCompatReceiverStopped
}

func (s *compatAudioReceiverSink) markReceiverTime(event string) {
	var timeline audiosession.ReceiverTimeline
	if previous := s.timeline.Load(); previous != nil {
		timeline = *previous
	}
	now := s.clock()
	switch event {
	case "first_ready":
		timeline.FirstReady = now
	case "first_false":
		if !timeline.FirstFalse.IsZero() {
			return
		}
		timeline.FirstFalse = now
	case "transient_recovered":
		if !timeline.TransientRecovered.IsZero() {
			return
		}
		timeline.TransientRecovered = now
	case "sustained_stop":
		timeline.SustainedStop = now
	}
	s.timeline.Store(&timeline)
}

func (s *compatAudioReceiverSink) receiverTimeline() audiosession.ReceiverTimeline {
	if value := s.timeline.Load(); value != nil {
		return *value
	}
	return audiosession.ReceiverTimeline{}
}

func (s *compatAudioReceiverSink) observeReceiver() error {
	if err := s.identity.Check(); err != nil {
		if errors.Is(err, processidentity.ErrReadFailed) {
			return errors.Join(errCompatActiveReceiverMissing, err)
		}
		return fmt.Errorf("mimac-compat route: receiver identity: %w", err)
	}
	input, err := s.inspector.ProcessInput(s.pid)
	if err != nil {
		return fmt.Errorf("mimac-compat route: receiver input: %w", err)
	}
	if err := s.identity.Check(); err != nil {
		if errors.Is(err, processidentity.ErrReadFailed) {
			return errors.Join(errCompatActiveReceiverMissing, err)
		}
		return fmt.Errorf("mimac-compat route: receiver identity after input query: %w", err)
	}
	if !input.Found || input.PID != s.pid {
		return errCompatRouteTargetMissing
	}
	// Core Audio reads running state and device membership separately. A
	// graph transition can withdraw the device list while input still reports
	// running. Confirm an unpublished route before writing or retiring it.
	if len(input.InputDeviceUIDs) != 0 &&
		(len(input.InputDeviceUIDs) != 1 || input.InputDeviceUIDs[0] != s.deviceUID) {
		return fmt.Errorf("%w: expected UID %q, got %q", audioroute.ErrInputRouteMismatch, s.deviceUID, input.InputDeviceUIDs)
	}
	if !input.RunningInput || len(input.InputDeviceUIDs) == 0 {
		return errCompatReceiverStopped
	}
	return nil
}

// WatchReceiver exists only while this session is active, including a source
// Read with no PCM available. Idle/prepared routes have no polling worker.
func (s *compatAudioReceiverSink) WatchReceiver(ctx context.Context) error {
	if ctx == nil {
		return errors.New("mimac-compat route: receiver watch requires context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkReceiver(false); err != nil && !errors.Is(err, audiosession.ErrReceiverTransition) {
		return err
	}
	ticker := time.NewTicker(compatReceiverCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.checkReceiver(false); err != nil && !errors.Is(err, audiosession.ErrReceiverTransition) {
				return err
			}
		}
	}
}

func (s *compatAudioReceiverSink) latchOutputRouteFault(err error) error {
	wrapped := fmt.Errorf("%w: %w", errCompatOutputRouteFailed, err)
	s.mu.Lock()
	if s.fault == nil {
		s.fault = wrapped
	}
	fault := s.fault
	s.mu.Unlock()
	return fault
}

func (s *compatAudioReceiverSink) TryWrite(pcm []int16) error {
	if err := s.checkReceiver(false); err != nil {
		return err
	}
	err := s.xiaomiPreparedSink.TryWrite(pcm)
	if err == nil || errors.Is(err, audiooutput.ErrBackpressure) {
		return err
	}
	return s.latchOutputRouteFault(err)
}

// Short utterances must not skip the health check just because the last normal
// write was recent. A target that stops during Drain cannot produce a success
// completion that Core would translate into another toggle.
func (s *compatAudioReceiverSink) Drain(ctx context.Context) error {
	if ctx == nil {
		return errors.New("mimac-compat route: drain requires context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkReceiver(true); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.xiaomiPreparedSink.Drain(ctx); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return s.latchOutputRouteFault(err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkReceiver(true); err != nil {
		return err
	}
	if s.onDrained != nil {
		s.onDrained()
	}
	return nil
}
