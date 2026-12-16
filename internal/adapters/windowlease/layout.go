package windowlease

import (
	"context"
	"errors"
	"time"
)

// MaintainLayout follows only the window already owned by this lease. AX is
// the fast path. A single-window CG lookup catches re-entry and dismissal
// without enumerating windows or querying AX while the frame is still parked.
func (s *Lease) MaintainLayout(ctx context.Context, sessionEnd <-chan struct{}, policy func(Window, Point, Point, Size, bool) ReparkDecision) error {
	return s.maintainLayout(ctx, sessionEnd, policy, 0)
}

// MaintainLayoutThroughDismissal keeps parking the owned window until its
// dismissal, then releases the lease without writing the original position.
// A quiet period covers transient CG disappearance when AX sends no notice.
// The policy can also act on a move or resize notification while CG still
// reports the retained window at its parked point.
func (s *Lease) MaintainLayoutThroughDismissal(ctx context.Context, sessionEnd <-chan struct{}, policy func(Window, Point, Point, Size, bool) ReparkDecision, quietPeriod time.Duration) error {
	return s.maintainLayout(ctx, sessionEnd, policy, max(quietPeriod, orderOutConfirmationInterval))
}

func (s *Lease) maintainLayout(ctx context.Context, sessionEnd <-chan struct{}, policy func(Window, Point, Point, Size, bool) ReparkDecision, quietPeriod time.Duration) error {
	if s == nil || s.IsReleased() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	releaseOnDismissal := quietPeriod > 0
	var offscreenSince time.Time
	active := sessionEnd != nil
	finishEndedSession := func() {
		select {
		case <-sessionEnd:
			active = false
			sessionEnd = nil
		default:
		}
	}
	repark := func(window Window, original, parked Point, size Size) ReparkDecision {
		if ctx.Err() != nil {
			return ReparkWait
		}
		// An AX lookup can span a session ending. Decide with the current
		// lifecycle even if the loop woke for a move before the end.
		finishEndedSession()
		decision := policy(window, original, parked, size, active)
		if releaseOnDismissal && (window.OnScreen || decision == ReparkNow) {
			offscreenSince = time.Time{}
		}
		return decision
	}
	events := s.WindowEvents()
	if events == nil && s.reconcileWindowEvents && !releaseOnDismissal && ctx.Err() == nil {
		// An input method can re-anchor its recorder after the first AX
		// readback. Fix an already-visible re-anchor before AX subscription
		// work, which can wait on that same input method.
		if observation, err := s.ObserveWindow(); err == nil && observation.Found &&
			observation.Window.OnScreen && !observation.AtParked {
			_, _ = s.ReparkIfLayout(repark)
		}
	}
	if events == nil && ctx.Err() == nil {
		if err := s.startWindowEvents(); errors.Is(err, ErrIdentityChanged) || errors.Is(err, ErrWindowChanged) {
			return s.ReleaseWithoutRestore()
		}
		events = s.WindowEvents()
	}
	// Reconcile changes made between the initial readback and observer
	// registration, including a reflow that occurred before the first event.
	if s.reconcileWindowEvents && ctx.Err() == nil {
		var layoutEvent bool
		select {
		case event, ok := <-events:
			if !ok {
				events = nil
			} else if event == WindowEventDestroyed {
				return s.ReleaseWithoutRestore()
			} else {
				layoutEvent = event == WindowEventMoved || event == WindowEventResized
			}
		default:
		}
		_, _ = s.reparkIfLayout(repark, releaseOnDismissal && layoutEvent)
	}
	const checkInterval = 250 * time.Millisecond
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	for {
		finishEndedSession()
		select {
		case <-ctx.Done():
			if releaseOnDismissal {
				return s.ReleaseWithoutRestore()
			}
			return s.Restore(context.Background())
		case <-sessionEnd:
			finishEndedSession()
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			switch event {
			case WindowEventDestroyed:
				return s.ReleaseWithoutRestore()
			case WindowEventMoved, WindowEventResized:
				_, _ = s.reparkIfLayout(repark, releaseOnDismissal)
			}
		case <-ticker.C:
			if s.IsReleased() {
				return nil
			}
			observation, err := s.ObserveWindow()
			if releaseOnDismissal {
				switch {
				case active || err != nil || (observation.Found && observation.Window.OnScreen):
					offscreenSince = time.Time{}
				case offscreenSince.IsZero():
					offscreenSince = time.Now()
				case time.Since(offscreenSince) >= quietPeriod:
					return s.ReleaseWithoutRestore()
				}
				if err != nil || !observation.Found || !observation.Window.OnScreen {
					continue
				}
			}
			if err != nil || !observation.Found {
				if !active {
					return s.ReleaseWithoutRestore()
				}
				continue
			}
			if !observation.Window.OnScreen {
				if !active {
					now := time.Now()
					if offscreenSince.IsZero() {
						offscreenSince = now
						ticker.Reset(orderOutConfirmationInterval)
					} else if now.Sub(offscreenSince) >= orderOutConfirmationInterval {
						err := s.restore(true)
						if err != errStillOnScreen {
							return err
						}
						offscreenSince = time.Time{}
						ticker.Reset(checkInterval)
					}
				}
				continue
			}
			if !offscreenSince.IsZero() {
				offscreenSince = time.Time{}
				ticker.Reset(checkInterval)
			}
			if !observation.AtParked {
				_, _ = s.ReparkIfLayout(repark)
				if !active && s.reparkingDisabled() {
					return s.ReleaseWithoutRestore()
				}
			}
		}
	}
}

func (s *Lease) reparkingDisabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reparkDisabled
}
