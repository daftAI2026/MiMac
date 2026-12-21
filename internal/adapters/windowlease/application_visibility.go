// [INPUT] Empty application baseline, visibility snapshots, and fixed classifiers.
// [OUTPUT] Application-hidden or parked leases with candidate diagnostics.
// [POS] Shared app visibility ownership and prepaint verification.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package windowlease

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	ErrVisibilityUnavailable = errors.New("application visibility: accessibility state unavailable")
	ErrVisibilityConflict    = errors.New("application visibility: target UI or focus changed")
)

// ApplicationVisibility contains no window title, value, or editor content.
// ContainsElement is authoritative only after a successful AXWindows read.
type ApplicationVisibility struct {
	Hidden          bool
	WindowCount     int
	ContainsElement bool
	FocusedPID      int32
}

type ApplicationEvent uint8

const (
	ApplicationEventWindowCreated ApplicationEvent = iota + 1
	ApplicationEventShown
)

type ApplicationNotice struct {
	Event      ApplicationEvent
	Element    uintptr
	receivedAt time.Time
}

type ApplicationEventSource interface {
	Events() <-chan ApplicationNotice
	Close()
}

type applicationEventRegistration struct {
	mu     sync.Mutex
	state  uint8
	source ApplicationEventSource
}

const (
	applicationEventsUnprepared uint8 = iota
	applicationEventsPrepared
	applicationEventsClaimed
	applicationEventsClosed
)

func (r *applicationEventRegistration) prepare(pid int32, checkIdentity func() error, probe ApplicationVisibilityProbe) error {
	if r == nil || pid <= 0 || checkIdentity == nil || probe == nil {
		return ErrVisibilityUnavailable
	}
	r.mu.Lock()
	switch r.state {
	case applicationEventsPrepared:
		r.mu.Unlock()
		return nil
	case applicationEventsClosed:
		r.mu.Unlock()
		return ErrVisibilityUnavailable
	case applicationEventsClaimed:
		r.mu.Unlock()
		return ErrAlreadyUsed
	}
	r.mu.Unlock()
	if err := checkIdentity(); err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	source, err := probe.WatchApplication(pid)
	if err != nil || source == nil {
		if source != nil {
			source.Close()
		}
		if err == nil {
			err = ErrVisibilityUnavailable
		}
		return fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	if err := checkIdentity(); err != nil {
		source.Close()
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	r.mu.Lock()
	if r.state != applicationEventsUnprepared {
		state := r.state
		r.mu.Unlock()
		source.Close()
		if state == applicationEventsClosed {
			return ErrVisibilityUnavailable
		}
		return ErrAlreadyUsed
	}
	r.source = source
	r.state = applicationEventsPrepared
	r.mu.Unlock()
	return nil
}

func (r *applicationEventRegistration) take() (ApplicationEventSource, bool, error) {
	if r == nil {
		return nil, false, ErrVisibilityUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.state {
	case applicationEventsUnprepared:
		r.state = applicationEventsClaimed
		return nil, false, nil
	case applicationEventsPrepared:
		source := r.source
		r.source = nil
		r.state = applicationEventsClaimed
		if source == nil {
			return nil, true, ErrVisibilityUnavailable
		}
		return source, true, nil
	case applicationEventsClosed:
		return nil, true, ErrVisibilityUnavailable
	default:
		return nil, true, ErrAlreadyUsed
	}
}

func (r *applicationEventRegistration) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	source := r.source
	r.source = nil
	if r.state != applicationEventsClaimed {
		r.state = applicationEventsClosed
	}
	r.mu.Unlock()
	if source != nil {
		source.Close()
	}
}

// ApplicationVisibilityProbe is optional so existing position leases retain
// their current native dependencies and behavior.
type ApplicationVisibilityProbe interface {
	ApplicationVisibility(pid int32, element uintptr) (ApplicationVisibility, error)
	SetApplicationHidden(pid int32, hidden bool) error
	WatchApplication(pid int32) (ApplicationEventSource, error)
}

// prepaintWindowProbe is intentionally separate from Probe.Windows: only an
// adapter that opts into prepaint suppression can inspect off-screen CG rows.
type prepaintWindowProbe interface {
	WindowForPrepaint(pid int32, element uintptr) (Window, int, bool, error)
}

type HiddenBaseline struct {
	mu            sync.Mutex
	pid           int32
	checkIdentity func() error
	probe         Probe
	appProbe      ApplicationVisibilityProbe
	events        applicationEventRegistration
	focusedPID    int32
	used          bool
}

// CaptureHiddenBaseline only permits an app-wide AXHidden change from a
// visible, empty application baseline. CG covers on-screen windows; AXWindows
// also rejects app windows on another Space or minimized windows.
func CaptureHiddenBaseline(pid int32, checkIdentity func() error, probe Probe) (*HiddenBaseline, error) {
	if pid <= 0 || checkIdentity == nil || probe == nil {
		return nil, ErrVisibilityUnavailable
	}
	appProbe, ok := probe.(ApplicationVisibilityProbe)
	if !ok {
		return nil, ErrVisibilityUnavailable
	}
	if err := checkIdentity(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	ids, err := probe.WindowNumbers(pid)
	if err != nil || len(ids) != 0 {
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
		}
		return nil, ErrVisibilityConflict
	}
	state, err := appProbe.ApplicationVisibility(pid, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	if state.Hidden || state.WindowCount != 0 || state.FocusedPID <= 0 || state.FocusedPID == pid {
		return nil, ErrVisibilityConflict
	}
	if err := checkIdentity(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	return &HiddenBaseline{pid: pid, checkIdentity: checkIdentity, probe: probe, appProbe: appProbe, focusedPID: state.FocusedPID}, nil
}

// PrepareObservation registers the app-level AX observer before a caller
// triggers the target. Suppress consumes this registration, including any
// prepaint notification that arrives in the gap.
func (b *HiddenBaseline) PrepareObservation() error {
	if b == nil {
		return ErrVisibilityUnavailable
	}
	return b.events.prepare(b.pid, b.checkIdentity, b.appProbe)
}

// CloseObservation releases an observer that was prepared for an action that
// never produced a session.
func (b *HiddenBaseline) CloseObservation() {
	if b != nil {
		b.events.close()
	}
}

// Suppress claims one fresh, fully classified window. A CG window can precede
// its AXWindows entry, so incomplete matches wait for the next event or bounded
// observation rather than being treated as the recording panel.
func (b *HiddenBaseline) Suppress(ctx context.Context, eligible func(Window) bool, observeLimit, pollInterval time.Duration) (*HiddenLease, Outcome, error) {
	return b.suppress(ctx, eligible, nil, nil, observeLimit, pollInterval)
}

// SuppressWithWindowCreatedPrepaint allows a caller with an exact off-screen
// classifier to claim a window only on AXWindowCreated. The regular visible
// discovery path remains unchanged.
func (b *HiddenBaseline) SuppressWithWindowCreatedPrepaint(ctx context.Context, eligible, prepaintEligible func(Window) bool, observeLimit, pollInterval time.Duration) (*HiddenLease, Outcome, error) {
	if prepaintEligible == nil {
		return nil, OutcomeUnavailable, ErrVisibilityUnavailable
	}
	return b.suppress(ctx, eligible, prepaintEligible, nil, observeLimit, pollInterval)
}

// SuppressWithWindowCreatedPrepaintOrPark selects a position lease for a sole
// window accepted by parkEligible after the empty application baseline.
// The same classifier may opt into an off-screen AXWindowCreated notice.
func (b *HiddenBaseline) SuppressWithWindowCreatedPrepaintOrPark(ctx context.Context, eligible, prepaintEligible, parkEligible func(Window) bool, observeLimit, pollInterval time.Duration) (*HiddenLease, *Lease, Outcome, error) {
	if b == nil || prepaintEligible == nil || parkEligible == nil {
		return nil, nil, OutcomeUnavailable, ErrVisibilityUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var parked *Lease
	position := Baseline{pid: b.pid, probe: b.probe, checkIdentity: b.checkIdentity, focusProbe: b.appProbe}
	hidden, outcome, err := b.suppress(ctx, eligible, prepaintEligible, func(window Window) (Outcome, error) {
		if !parkEligible(window) {
			return OutcomeUnchanged, nil
		}
		var outcome Outcome
		var err error
		parked, outcome, err = position.moveWindow(ctx, window, true, !window.OnScreen, time.Now())
		return outcome, err
	}, observeLimit, pollInterval)
	return hidden, parked, outcome, err
}

func (b *HiddenBaseline) suppress(ctx context.Context, eligible, prepaintEligible func(Window) bool, park func(Window) (Outcome, error), observeLimit, pollInterval time.Duration) (*HiddenLease, Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if b == nil || eligible == nil || observeLimit <= 0 || pollInterval <= 0 {
		return nil, OutcomeUnavailable, ErrVisibilityUnavailable
	}
	b.mu.Lock()
	if b.used {
		b.mu.Unlock()
		return nil, OutcomeUnavailable, ErrAlreadyUsed
	}
	b.used = true
	b.mu.Unlock()
	events, prepared, err := b.events.take()
	if err != nil {
		return nil, OutcomeUnavailable, err
	}
	transferEvents := false
	defer func() {
		if !transferEvents && events != nil {
			events.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, err
	}
	if err := b.checkIdentity(); err != nil {
		return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	if !prepared {
		events, err = b.appProbe.WatchApplication(b.pid)
		if err != nil || events == nil {
			if events != nil {
				events.Close()
				events = nil
			}
			if err == nil {
				err = ErrVisibilityUnavailable
			}
			return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
		}
	}

	deadline := time.NewTimer(observeLimit)
	defer deadline.Stop()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	sampling := true
	tickerC := ticker.C
	deadlineC := deadline.C
	notices := events.Events()
	timing := timingFromContext(ctx)
	rejectAdapterCandidate := func(window Window) {
		rejectWindowCandidate(ctx, window, CandidateRejectOther)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, OutcomeCancelled, err
		}
		// Prefer an already delivered creation notice over a second full
		// window scan. The notification path still verifies the sole row.
		var notice ApplicationNotice
		var ready, open bool
		if prepaintEligible != nil {
			select {
			case notice, open = <-notices:
				ready = true
			default:
			}
		}
		if sampling && !ready {
			if err := b.checkIdentity(); err != nil {
				return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
			}
			var classifyAt time.Time
			if timing != nil {
				classifyAt = time.Now()
			}
			windows, err := b.probe.Windows(b.pid, nil)
			if err != nil {
				return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
			}
			if len(windows) > 1 {
				for _, window := range windows {
					observeWindowCandidate(ctx, window.ID)
				}
				timing.reject(CandidateRejectAmbiguous)
				releaseWindows(b.probe, windows)
				return nil, OutcomeAmbiguous, ErrAmbiguous
			}
			if len(windows) == 1 {
				window := windows[0]
				if window.ID != 0 && window.OwnerPID == b.pid {
					observeWindowCandidate(ctx, window.ID)
				}
				if window.OwnerPID != b.pid || window.ID == 0 {
					timing.reject(CandidateRejectIdentity)
					releaseWindows(b.probe, windows)
					return nil, OutcomeAmbiguous, ErrAmbiguous
				}
				if window.AXMatchCount > 1 {
					timing.reject(CandidateRejectAmbiguous)
					releaseWindows(b.probe, windows)
					return nil, OutcomeAmbiguous, ErrAmbiguous
				}
				if !window.OnScreen {
					timing.reject(CandidateRejectVisibility)
					releaseWindows(b.probe, windows)
					return nil, OutcomeAmbiguous, ErrAmbiguous
				}
				if window.AXMatchCount == 1 && window.Element != 0 {
					timing.classify(classifyAt, time.Time{})
					if !eligible(window) {
						if park != nil {
							outcome, err := park(window)
							releaseWindows(b.probe, windows)
							if outcome == OutcomeUnchanged && err == nil {
								rejectAdapterCandidate(window)
							}
							return nil, outcome, err
						}
						rejectAdapterCandidate(window)
						releaseWindows(b.probe, windows)
						return nil, OutcomeUnchanged, nil
					}
					// Pass the sole retained element and observer to the lease.
					timing.classified("hidden")
					transferEvents = true
					return b.hideCandidate(ctx, window, events, OutcomeSuppressed)
				}
				timing.reject(CandidateRejectIdentity)
				releaseWindows(b.probe, windows)
			}
		}
		if !ready {
			select {
			case <-ctx.Done():
				return nil, OutcomeCancelled, ctx.Err()
			case <-deadlineC:
				// Stop sampling while an active session is idle. A later application
				// event resumes the same bounded sampling window.
				if notices == nil || ctx.Done() == nil {
					return nil, OutcomeUnchanged, nil
				}
				ticker.Stop()
				sampling = false
				tickerC, deadlineC = nil, nil
				continue
			case <-tickerC:
				continue
			case notice, open = <-notices:
			}
		}
		if !open {
			return nil, OutcomeUnavailable, ErrVisibilityUnavailable
		}
		if notice.Event == ApplicationEventWindowCreated && prepaintEligible != nil && notice.Element != 0 {
			if timing != nil {
				timing.classify(time.Now(), notice.receivedAt)
			}
			lease, outcome, done, consumed, err := b.suppressPrepaintCandidate(ctx, eligible, prepaintEligible, park, events, notice.Element)
			if consumed {
				transferEvents = true
			}
			if lease != nil {
				transferEvents = true
				return lease, outcome, err
			}
			if !consumed {
				b.probe.Release(notice.Element)
			}
			if err != nil {
				return nil, outcome, err
			}
			if done {
				return nil, outcome, nil
			}
		} else if notice.Element != 0 {
			b.probe.Release(notice.Element)
		}
		if !sampling {
			sampling = true
			ticker.Reset(pollInterval)
			deadline.Reset(observeLimit)
			tickerC, deadlineC = ticker.C, deadline.C
		}
	}
}

func (b *HiddenBaseline) suppressPrepaintCandidate(ctx context.Context, visibleEligible, prepaintEligible func(Window) bool, park func(Window) (Outcome, error), events ApplicationEventSource, element uintptr) (*HiddenLease, Outcome, bool, bool, error) {
	probe, ok := b.probe.(prepaintWindowProbe)
	if !ok {
		return nil, OutcomeUnchanged, false, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, true, false, err
	}
	if err := b.checkIdentity(); err != nil {
		return nil, OutcomeUnavailable, true, false, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	window, onScreenCount, found, err := probe.WindowForPrepaint(b.pid, element)
	if err != nil {
		if errors.Is(err, ErrAmbiguous) {
			timingFromContext(ctx).reject(CandidateRejectAmbiguous)
			return nil, OutcomeAmbiguous, true, false, err
		}
		return nil, OutcomeUnavailable, true, false, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, true, false, err
	}
	if !found || window.ID == 0 || window.OwnerPID != b.pid || window.Element != element {
		if window.ID != 0 && window.OwnerPID == b.pid {
			rejectWindowCandidate(ctx, window, CandidateRejectIdentity)
		}
		return nil, OutcomeUnchanged, false, false, nil
	}
	observeWindowCandidate(ctx, window.ID)
	windowIsOffscreen := !window.OnScreen && onScreenCount == 0 && prepaintEligible(window)
	windowIsOnscreen := window.OnScreen && onScreenCount == 1 && visibleEligible(window)
	if !windowIsOffscreen && !windowIsOnscreen {
		// A position lease retains its own element. The notification and
		// application observer remain owned by the caller.
		// A new recorder can become visible during the AX lookup. Reuse
		// the exact match only if no other window is visible. The position
		// lease still verifies identity, geometry, AX membership and focus.
		sole := (!window.OnScreen && onScreenCount == 0) || (window.OnScreen && onScreenCount == 1)
		if park != nil && sole {
			outcome, err := park(window)
			if outcome == OutcomeUnchanged && err == nil {
				rejectWindowCandidate(ctx, window, CandidateRejectOther)
			}
			return nil, outcome, err != nil || outcome != OutcomeUnchanged, false, err
		}
		if onScreenCount > 1 {
			timingFromContext(ctx).reject(CandidateRejectAmbiguous)
		} else {
			rejectWindowCandidate(ctx, window, CandidateRejectOther)
		}
		return nil, OutcomeUnchanged, false, false, nil
	}
	timing := timingFromContext(ctx)
	timing.classified("hidden")
	if windowIsOnscreen {
		// The full CG snapshot and event element already match. Let the normal
		// claim perform the fresh unique-ID, AX-membership, and focus checks.
		lease, outcome, err := b.hideCandidate(ctx, window, events, OutcomeSuppressedOnShow)
		return lease, outcome, true, true, err
	}
	if err := b.checkIdentity(); err != nil {
		return nil, OutcomeUnavailable, true, false, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	current, found, err := b.probe.WindowByID(b.pid, window.ID)
	if err != nil {
		return nil, OutcomeUnavailable, true, false, err
	}
	if !found {
		rejectWindowCandidate(ctx, window, CandidateRejectIdentity)
		return nil, OutcomeUnchanged, false, false, nil
	}
	if current.Layer != window.Layer {
		rejectWindowCandidate(ctx, window, CandidateRejectLayer)
		return nil, OutcomeUnchanged, false, false, nil
	}
	if !samePrepaintCGWindow(window, current) {
		rejectWindowCandidate(ctx, window, CandidateRejectGeometry)
		return nil, OutcomeUnchanged, false, false, nil
	}
	if current.OnScreen {
		visibleWindow := window
		visibleWindow.OnScreen = true
		if !visibleEligible(visibleWindow) {
			rejectWindowCandidate(ctx, visibleWindow, CandidateRejectOther)
			return nil, OutcomeUnchanged, false, false, nil
		}
		lease, outcome, err := b.hideCandidate(ctx, visibleWindow, events, OutcomeSuppressedOnShow)
		return lease, outcome, true, true, err
	}
	timing.beginFocus()
	state, err := b.appProbe.ApplicationVisibility(b.pid, element)
	timing.endFocus()
	if err != nil {
		return nil, OutcomeUnavailable, true, false, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, true, false, err
	}
	if state.WindowCount > 1 {
		timing.reject(CandidateRejectAmbiguous)
		return nil, OutcomeAmbiguous, true, false, ErrAmbiguous
	}
	if state.Hidden || state.WindowCount != 1 || !state.ContainsElement || state.FocusedPID != b.focusedPID {
		timing.reject(CandidateRejectVisibility)
		return nil, OutcomeUnchanged, false, false, nil
	}
	if err := b.checkIdentity(); err != nil {
		return nil, OutcomeUnavailable, true, false, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, true, false, err
	}
	if !claimWindow(b.pid, window.ID) {
		return nil, OutcomeUnchanged, true, false, nil
	}
	transferClaim := false
	defer func() {
		if !transferClaim {
			releaseWindow(b.pid, window.ID)
		}
	}()
	timing.beginSet()
	err = b.appProbe.SetApplicationHidden(b.pid, true)
	timing.endSet()
	if err != nil {
		return nil, OutcomeUnchanged, true, false, err
	}
	if err := ctx.Err(); err != nil {
		if b.checkIdentity() == nil {
			_ = b.appProbe.SetApplicationHidden(b.pid, false)
		}
		return nil, OutcomeCancelled, true, false, err
	}
	state, err = b.appProbe.ApplicationVisibility(b.pid, element)
	timing.readback()
	if err != nil {
		if b.checkIdentity() == nil {
			_ = b.appProbe.SetApplicationHidden(b.pid, false)
		}
		return nil, OutcomeUnavailable, true, false, err
	}
	if !state.Hidden {
		return nil, OutcomeUnchanged, false, false, nil
	}
	if state.WindowCount != 1 || !state.ContainsElement || state.FocusedPID != b.focusedPID {
		if b.checkIdentity() == nil {
			_ = b.appProbe.SetApplicationHidden(b.pid, false)
		}
		return nil, OutcomeUnchanged, true, false, nil
	}
	transferClaim = true
	return &HiddenLease{baseline: b, element: element, windowID: window.ID, frame: window.Frame, events: events, hiddenByLease: true}, OutcomeSuppressedPrepaint, true, true, nil
}

func (b *HiddenBaseline) hideCandidate(ctx context.Context, window Window, events ApplicationEventSource, successOutcome Outcome) (result *HiddenLease, outcome Outcome, err error) {
	if !claimWindow(b.pid, window.ID) {
		rejectWindowCandidate(ctx, window, CandidateRejectIdentity)
		b.probe.Release(window.Element)
		events.Close()
		return nil, OutcomeUnchanged, nil
	}
	lease := &HiddenLease{
		baseline: b, element: window.Element, windowID: window.ID, frame: window.Frame, events: events,
	}
	defer func() {
		if result == nil {
			err = errors.Join(err, lease.Restore(context.Background()))
		}
	}()
	timing := timingFromContext(ctx)
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, OutcomeCancelled, err
		}
		if err := b.checkIdentity(); err != nil {
			return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
		}
		// CG and AX must still agree on the sole window immediately before
		// a process-wide change. The retained element was already classified.
		ids, err := b.probe.WindowNumbers(b.pid)
		if err != nil {
			return nil, OutcomeUnavailable, err
		}
		_, found := ids[window.ID]
		timing.beginFocus()
		state, err := b.appProbe.ApplicationVisibility(b.pid, window.Element)
		timing.endFocus()
		if err != nil {
			return nil, OutcomeUnavailable, err
		}
		if len(ids) != 1 {
			timing.reject(CandidateRejectAmbiguous)
			return nil, OutcomeUnchanged, ErrVisibilityConflict
		}
		if !found {
			timing.reject(CandidateRejectIdentity)
			return nil, OutcomeUnchanged, ErrVisibilityConflict
		}
		if state.Hidden || !lease.ownsPanel(state) {
			timing.reject(CandidateRejectVisibility)
			return nil, OutcomeUnchanged, ErrVisibilityConflict
		}
		if err := ctx.Err(); err != nil {
			return nil, OutcomeCancelled, err
		}
		timing.beginSet()
		err = b.appProbe.SetApplicationHidden(b.pid, true)
		timing.endSet()
		if err != nil {
			return nil, OutcomeUnchanged, err
		}
		lease.hiddenByLease = true
		state, err = b.appProbe.ApplicationVisibility(b.pid, window.Element)
		timing.readback()
		if err != nil {
			return nil, OutcomeUnavailable, err
		}
		if !lease.ownsPanel(state) {
			timing.reject(CandidateRejectVisibility)
			return nil, OutcomeUnchanged, ErrVisibilityConflict
		}
		if state.Hidden {
			return lease, successOutcome, nil
		}
		// The target can finish showing the very same panel during its first
		// Hidden write. Retry only during this handoff, never during dictation.
		lease.hiddenByLease = false
	}
	return nil, OutcomeUnchanged, nil
}

func samePrepaintCGWindow(a, b Window) bool {
	return a.ID == b.ID && a.OwnerPID == b.OwnerPID && a.Layer == b.Layer && a.Frame == b.Frame
}

type HiddenLease struct {
	windowID      uint32
	frame         Rect
	mu            sync.Mutex
	baseline      *HiddenBaseline
	element       uintptr
	events        ApplicationEventSource
	hiddenByLease bool
	released      bool
}

func (s *HiddenLease) ownsPanel(state ApplicationVisibility) bool {
	return state.FocusedPID == s.baseline.focusedPID && state.WindowCount == 1 && state.ContainsElement
}

func (s *HiddenLease) IsReleased() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.released
}

// Maintain holds the lease through Fn-up and text delivery. Only the native
// window's dismissal (or a user override) ends visibility ownership.
func (s *HiddenLease) Maintain(ctx context.Context, sessionEnd <-chan struct{}) error {
	return s.MaintainRecorder(ctx, sessionEnd, nil)
}

// MaintainRecorder lets the owning adapter identify a known in-session layout
// transition. A different window, multiple surfaces or activating the input
// method itself always yields display ownership back to the input method.
func (s *HiddenLease) MaintainRecorder(ctx context.Context, sessionEnd <-chan struct{}, expanded func(Rect, Window) bool) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	events := s.events.Events()
	var unreadableSince time.Time
	for {
		s.mu.Lock()
		if s.released {
			s.mu.Unlock()
			return nil
		}
		b := s.baseline
		identityErr := b.checkIdentity()
		restore := false
		if identityErr == nil {
			state, err := b.appProbe.ApplicationVisibility(b.pid, s.element)
			// A failed AXWindows query is not evidence that the recorder left.
			if err == nil {
				unreadableSince = time.Time{}
				active := sessionEnd != nil && ctx.Err() == nil
				if active {
					select {
					case <-sessionEnd:
						active = false
						sessionEnd = nil
					default:
					}
				}
				owns := s.ownsPanel(state)
				if expanded != nil && state.WindowCount == 1 && state.ContainsElement && state.FocusedPID > 0 && state.FocusedPID != b.pid {
					// A move between editors does not explicitly show the input method.
					owns = true
					if active && !state.Hidden && s.rehideExpanded(ctx, expanded) {
						state.Hidden = true
					}
				}
				restore = !state.Hidden || !owns
			} else if unreadableSince.IsZero() {
				unreadableSince = time.Now()
			} else if time.Since(unreadableSince) >= time.Second {
				// Lost inspection capability; give display control back to the
				// input method rather than keeping an unobservable application hidden.
				restore = true
			}
		}
		s.mu.Unlock()
		if identityErr != nil || restore {
			return s.Restore(context.Background())
		}
		select {
		case <-ctx.Done():
			return s.Restore(context.Background())
		case <-sessionEnd:
			sessionEnd = nil
		case notice, ok := <-events:
			if !ok {
				events = nil
			} else if notice.Element != 0 {
				s.baseline.probe.Release(notice.Element)
			}
		case <-ticker.C:
		}
	}
}

func (s *HiddenLease) RestoreAfterDismissal(ctx context.Context) error {
	return s.Maintain(ctx, nil)
}

// Restore immediately returns the original visibility on an explicit opt-out,
// even if the discovery or session context was previously cancelled.
func (s *HiddenLease) Restore(_ context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.released {
		return nil
	}
	s.released = true
	defer s.events.Close()
	b := s.baseline
	defer releaseWindow(b.pid, s.windowID)
	defer b.probe.Release(s.element)
	if !s.hiddenByLease {
		return nil
	}
	var restoreErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := b.checkIdentity(); err != nil {
			return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
		}
		state, err := b.appProbe.ApplicationVisibility(b.pid, s.element)
		if err == nil && !state.Hidden {
			return nil
		}
		restoreErr = b.appProbe.SetApplicationHidden(b.pid, false)
		if restoreErr == nil {
			state, err = b.appProbe.ApplicationVisibility(b.pid, s.element)
			if err == nil && !state.Hidden {
				return nil
			}
			restoreErr = errors.Join(ErrVisibilityUnavailable, err)
		}
	}
	return restoreErr
}

// The initial claim has already retained the recorder AX element. Recheck its
// membership and the sole visible CG window immediately before changing state.
func (s *HiddenLease) rehideExpanded(ctx context.Context, expanded func(Rect, Window) bool) bool {
	b := s.baseline
	windows, err := b.probe.Windows(b.pid, nil)
	defer releaseWindows(b.probe, windows)
	if err != nil || len(windows) != 1 {
		return false
	}
	w := windows[0]
	if w.ID != s.windowID || w.OwnerPID != b.pid || !expanded(s.frame, w) || b.checkIdentity() != nil {
		return false
	}
	state, err := b.appProbe.ApplicationVisibility(b.pid, s.element)
	if err != nil || state.Hidden || state.WindowCount != 1 || !state.ContainsElement || state.FocusedPID <= 0 || state.FocusedPID == b.pid || ctx.Err() != nil {
		return false
	}
	if b.appProbe.SetApplicationHidden(b.pid, true) != nil {
		return false
	}
	state, err = b.appProbe.ApplicationVisibility(b.pid, s.element)
	return err == nil && state.Hidden && state.WindowCount == 1 && state.ContainsElement
}
