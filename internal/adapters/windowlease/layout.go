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
	if s == nil || s.IsReleased() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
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
		return policy(window, original, parked, size, active)
	}
	events := s.WindowEvents()
	if events == nil && ctx.Err() == nil {
		if err := s.startWindowEvents(); errors.Is(err, ErrIdentityChanged) || errors.Is(err, ErrWindowChanged) {
			return s.ReleaseWithoutRestore()
		}
		events = s.WindowEvents()
	}
	// Reconcile changes made between the initial readback and observer
	// registration, including a reflow that occurred before the first event.
	if s.reconcileWindowEvents && ctx.Err() == nil {
		select {
		case event, ok := <-events:
			if !ok {
				events = nil
			} else if event == WindowEventDestroyed {
				return s.ReleaseWithoutRestore()
			}
		default:
		}
		_, _ = s.ReparkIfLayout(repark)
	}
	const checkInterval = 250 * time.Millisecond
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	var offscreenSince time.Time
	for {
		finishEndedSession()
		select {
		case <-ctx.Done():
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
				_, _ = s.ReparkIfLayout(repark)
			}
		case <-ticker.C:
			if s.IsReleased() {
				return nil
			}
			observation, err := s.ObserveWindow()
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
