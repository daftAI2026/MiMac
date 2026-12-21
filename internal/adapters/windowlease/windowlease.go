// [INPUT] Bound process identity, one-shot baseline, and adapter eligibility.
// [OUTPUT] Exact position leases and fixed discovery rejection diagnostics.
// [POS] Shared window identity and lease lifecycle.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package windowlease

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"sync"
	"time"
)

var (
	ErrUnavailable     = errors.New("recording window: accessibility or window metadata unavailable")
	ErrAmbiguous       = errors.New("recording window: more than one new window")
	ErrIdentityChanged = errors.New("recording window: process identity changed")
	ErrWindowChanged   = errors.New("recording window: window identity changed")
	ErrMovedByUser     = errors.New("recording window: position changed externally")
	ErrAlreadyUsed     = errors.New("recording window: baseline already consumed")
	errStillOnScreen   = errors.New("recording window: order-out is no longer current")
)

const orderOutConfirmationInterval = 40 * time.Millisecond

type Outcome string

const (
	OutcomeUnchanged          Outcome = "unchanged"
	OutcomeSuppressed         Outcome = "suppressed"
	OutcomeSuppressedPrepaint Outcome = "suppressed_prepaint"
	OutcomeSuppressedOnShow   Outcome = "suppressed_on_show"
	OutcomeAmbiguous          Outcome = "ambiguous"
	OutcomeCancelled          Outcome = "cancelled"
	OutcomeUnavailable        Outcome = "unavailable"
)

type Point struct{ X, Y float64 }
type Size struct{ Width, Height float64 }
type Rect struct {
	Origin Point
	Size   Size
}

// Window contains only window and accessibility identity metadata. It never
// includes AXValue, title, or application content.
type Window struct {
	ID               uint32
	OwnerPID         int32
	Layer            int32
	Frame            Rect
	OnScreen         bool
	Role             string
	Subrole          string
	IdentifierEmpty  bool
	IdentifierKnown  bool
	DescriptionEmpty bool
	DescriptionKnown bool
	Element          uintptr
	Position         Point
	Size             Size
	AXMatchCount     int
	PositionSettable bool
	ChildrenKnown    bool
	ChildRoles       []string
	geometryReadAt   time.Time
}

type Probe interface {
	WindowNumbers(pid int32) (map[uint32]struct{}, error)
	Windows(pid int32, newerThan map[uint32]struct{}) ([]Window, error)
	WindowByID(pid int32, id uint32) (Window, bool, error)
	SetPosition(element uintptr, point Point) error
	Position(element uintptr) (Point, error)
	Size(element uintptr) (Size, error)
	ElementPID(element uintptr) (int32, error)
	Retain(element uintptr) uintptr
	Release(element uintptr)
}

// splitWindowPollProbe separates a read-only CG snapshot from AX classification.
type splitWindowPollProbe interface {
	VisibleCandidates(pid int32, excluded map[uint32]struct{}) ([]Window, error)
	ClassifyVisibleCandidate(pid int32, records []Window) ([]Window, error)
}

type windowPollResult struct {
	windows    []Window
	err        error
	detectedAt time.Time
	classifyAt time.Time
}

// completeWindowNumberProbe includes windows already present off-screen.
type completeWindowNumberProbe interface {
	WindowNumbersIncludingOffscreen(pid int32) (map[uint32]struct{}, error)
}

type WindowEvent uint8

const (
	WindowEventMoved WindowEvent = iota + 1
	WindowEventResized
	WindowEventDestroyed
)

type WindowEventSource interface {
	Events() <-chan WindowEvent
	Close()
}

type windowEventProbe interface {
	WatchWindow(pid int32, element uintptr) (WindowEventSource, error)
}

type boundWindowProbe interface {
	// WindowByIDWithAX returns one CG record and one geometry snapshot for the
	// already-retained AX element. It verifies that element's PID and does not
	// enumerate the application's AXWindows for this bound lookup.
	WindowByIDWithAX(pid int32, id uint32, element uintptr) (Window, bool, error)
}

type ReparkDecision uint8

const (
	ReparkWait ReparkDecision = iota
	ReparkNow
	ReparkDisable
)

type ReparkPolicy func(window Window, original, parked Point, originalSize Size) ReparkDecision

type Baseline struct {
	mu               sync.Mutex
	pid              int32
	checkIdentity    func() error
	probe            Probe
	existing         map[uint32]struct{}
	prepaintExisting map[uint32]struct{}
	focusProbe       ApplicationVisibilityProbe
	events           applicationEventRegistration
	used             bool
}

// CaptureBaseline snapshots visible window numbers for one already running
// process after checking its caller-supplied identity fence.
func CaptureBaseline(pid int32, checkIdentity func() error, probe Probe) (*Baseline, error) {
	if pid <= 0 || checkIdentity == nil || probe == nil {
		return nil, ErrUnavailable
	}
	if err := checkIdentity(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	// Keep windows held at capture excluded for this entire baseline, even
	// if their owner finishes restoring them during discovery.
	existingLeases := excludeActiveWindowLeases(pid, nil)
	existing, err := probe.WindowNumbers(pid)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := checkIdentity(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	copyOfIDs := make(map[uint32]struct{}, len(existing))
	for id := range existing {
		if id != 0 {
			copyOfIDs[id] = struct{}{}
		}
	}
	maps.Copy(copyOfIDs, existingLeases)
	return &Baseline{pid: pid, checkIdentity: checkIdentity, probe: probe, existing: copyOfIDs}, nil
}

// CaptureFocusProtectedBaseline requires an external frontmost application
// and separates the visible baseline from the prepaint baseline. An unleased
// window that already exists off-screen must show before it can be claimed.
func CaptureFocusProtectedBaseline(pid int32, checkIdentity func() error, probe Probe) (*Baseline, error) {
	baseline, err := CaptureBaseline(pid, checkIdentity, probe)
	if err != nil {
		return nil, err
	}
	allWindows, ok := probe.(completeWindowNumberProbe)
	if !ok {
		return nil, ErrUnavailable
	}
	appProbe, ok := probe.(ApplicationVisibilityProbe)
	if !ok {
		return nil, ErrVisibilityUnavailable
	}
	if err := checkIdentity(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	ids, err := allWindows.WindowNumbersIncludingOffscreen(pid)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	state, err := appProbe.ApplicationVisibility(pid, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	if state.FocusedPID <= 0 || state.FocusedPID == pid {
		return nil, ErrVisibilityConflict
	}
	if err := checkIdentity(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	baseline.existing = excludeActiveWindowLeases(pid, baseline.existing)
	baseline.prepaintExisting = maps.Clone(ids)
	baseline.focusProbe = appProbe
	return baseline, nil
}

// PrepareObservation registers the app-level AX observer before a caller
// triggers the target. Suppress consumes this registration and any queued
// creation notification.
func (b *Baseline) PrepareObservation() error {
	if b == nil {
		return ErrUnavailable
	}
	watcher, ok := b.probe.(ApplicationVisibilityProbe)
	if !ok {
		return ErrUnavailable
	}
	return b.events.prepare(b.pid, b.checkIdentity, watcher)
}

// CloseObservation releases an observer prepared for an action that never
// produced a session.
func (b *Baseline) CloseObservation() {
	if b != nil {
		b.events.close()
	}
}

func (b *Baseline) Suppress(ctx context.Context, eligible func(Window) bool, observeLimit, pollInterval, stableInterval time.Duration) (*Lease, Outcome, error) {
	return b.suppress(ctx, eligible, PollSchedule{Limit: observeLimit, Interval: pollInterval}, stableInterval, false, nil, nil)
}

// SuppressWithWindowEvents acquires a lease with an exact-element observer.
// The lease owner consumes its event stream for the session.
func (b *Baseline) SuppressWithWindowEvents(ctx context.Context, eligible func(Window) bool, observeLimit, pollInterval, stableInterval time.Duration) (*Lease, Outcome, error) {
	return b.suppress(ctx, eligible, PollSchedule{Limit: observeLimit, Interval: pollInterval}, stableInterval, true, nil, nil)
}

// PollSchedule bounds each observation burst. FastFor and FastInterval
// optionally subdivide the beginning of that burst.
type PollSchedule struct {
	Limit        time.Duration
	Interval     time.Duration
	FastFor      time.Duration
	FastInterval time.Duration
}

// SuppressWithWindowCreatedPrepaint may claim one newly-created exact AX
// window while it is still off-screen. It moves only that retained element;
// the baseline and focus fences remain in force, so existing app windows and
// leases are not affected.
func (b *Baseline) SuppressWithWindowCreatedPrepaint(ctx context.Context, eligible, prepaintEligible func(Window) bool, schedule PollSchedule, stableInterval time.Duration) (*Lease, Outcome, error) {
	if prepaintEligible == nil {
		return nil, OutcomeUnavailable, ErrUnavailable
	}
	return b.suppress(ctx, eligible, schedule, stableInterval, true, prepaintEligible, nil)
}

// SuppressOnWindowCreated checks the exact notified element before polling.
// A recording-bar owner can subscribe after this first position write.
func (b *Baseline) SuppressOnWindowCreated(ctx context.Context, eligible, prepaintEligible func(Window) bool, observeLimit, pollInterval time.Duration) (*Lease, Outcome, error) {
	return b.SuppressOnWindowCreatedWithRetry(ctx, eligible, prepaintEligible, nil, observeLimit, pollInterval)
}

// SuppressOnWindowCreatedWithRetry can recheck missing metadata on the same
// notified AX element and matched CG row for at most one observation burst.
// That classified element may still be used if it is the only window that
// became visible while the initial position write was being prepared.
func (b *Baseline) SuppressOnWindowCreatedWithRetry(ctx context.Context, eligible, prepaintEligible, retryable func(Window) bool, observeLimit, pollInterval time.Duration) (*Lease, Outcome, error) {
	if prepaintEligible == nil {
		return nil, OutcomeUnavailable, ErrUnavailable
	}
	return b.suppress(ctx, eligible, PollSchedule{Limit: observeLimit, Interval: pollInterval}, 0, false, prepaintEligible, retryable)
}

func (b *Baseline) suppress(ctx context.Context, eligible func(Window) bool, schedule PollSchedule, stableInterval time.Duration, watchWindowEvents bool, prepaintEligible, retryable func(Window) bool) (*Lease, Outcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if b == nil || eligible == nil {
		return nil, OutcomeUnavailable, ErrUnavailable
	}
	b.mu.Lock()
	if b.used {
		b.mu.Unlock()
		return nil, OutcomeUnavailable, ErrAlreadyUsed
	}
	b.used = true
	b.mu.Unlock()
	appEvents, prepared, err := b.events.take()
	if err != nil {
		return nil, OutcomeUnavailable, err
	}
	if appEvents != nil {
		defer appEvents.Close()
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, err
	}
	if schedule.Limit <= 0 || schedule.Interval <= 0 || stableInterval < 0 ||
		schedule.FastFor < 0 || schedule.FastFor >= schedule.Limit ||
		(schedule.FastFor > 0 && schedule.FastInterval <= 0) {
		return nil, OutcomeUnavailable, ErrUnavailable
	}
	initialInterval := schedule.Interval
	if schedule.FastFor > 0 {
		initialInterval = schedule.FastInterval
	}
	started := time.Now()
	pollUntil := started.Add(schedule.Limit)
	fastUntil := started.Add(schedule.FastFor)
	fast := schedule.FastFor > 0
	deadline := time.NewTimer(time.Until(pollUntil))
	defer deadline.Stop()
	ticker := time.NewTicker(initialInterval)
	defer ticker.Stop()
	// A fully classified recorder can be parked on first sight. Wake on window
	// creation when the target supports it; the ticker also covers delayed AX data.
	var notices <-chan ApplicationNotice
	if !prepared && (stableInterval == 0 || prepaintEligible != nil) {
		if watcher, ok := b.probe.(ApplicationVisibilityProbe); ok {
			appEvents, err = watcher.WatchApplication(b.pid)
			if err == nil && appEvents != nil {
				defer appEvents.Close()
			} else if appEvents != nil {
				appEvents.Close()
				appEvents = nil
			}
		}
	}
	if appEvents != nil {
		notices = appEvents.Events()
	}
	sampling := true
	tickerC := ticker.C
	deadlineC := deadline.C
	var candidateID uint32
	var stableSince time.Time
	splitProbe, splitPoll := b.probe.(splitWindowPollProbe)
	pollCtx, stopPoll := context.WithCancel(ctx)
	defer stopPoll()
	timing := timingFromContext(ctx)
	var inflight <-chan windowPollResult
	var completed windowPollResult
	defer func() { releaseWindows(b.probe, completed.windows) }()
	var notice ApplicationNotice
	defer func() {
		if notice.Element != 0 {
			b.probe.Release(notice.Element)
		}
	}()
	var noticeOpen, haveNotice, havePoll, discardPoll bool
	queued, _ := appEvents.(interface{ queuedNoticeProgress() <-chan struct{} })
	takeNotice := func() bool {
		for {
			select {
			case notice, noticeOpen = <-notices:
				return true
			default:
			}
			if queued == nil || notices == nil {
				return false
			}
			progress := queued.queuedNoticeProgress()
			if progress == nil {
				// The delivery pump may have transferred the head since the
				// first channel check.
				select {
				case notice, noticeOpen = <-notices:
					return true
				default:
					return false
				}
			}
			select {
			case notice, noticeOpen = <-notices:
				return true
			case <-progress:
			case <-ctx.Done():
				return false
			}
		}
	}
	pollDue := true
	for {
		if err := ctx.Err(); err != nil {
			return nil, OutcomeCancelled, err
		}
		if sampling {
			now := time.Now()
			if !now.Before(pollUntil) {
				if notices == nil || ctx.Done() == nil {
					return nil, OutcomeUnchanged, nil
				}
				ticker.Stop()
				deadline.Stop()
				sampling = false
				tickerC, deadlineC = nil, nil
			} else if fast && !now.Before(fastUntil) {
				ticker.Reset(schedule.Interval)
				fast = false
			}
		}
		// Take an already delivered notice before starting classification or
		// using a poll result. Only this loop can acquire and write a lease.
		if !haveNotice && prepaintEligible != nil {
			haveNotice = takeNotice()
		}
		if haveNotice {
			haveNotice = false
			if !noticeOpen {
				notices = nil
				if !sampling {
					return nil, OutcomeUnchanged, nil
				}
			} else if notice.Event == ApplicationEventWindowCreated && notice.Element != 0 && prepaintEligible != nil {
				discardPoll = inflight != nil
				havePoll = false
				releaseWindows(b.probe, completed.windows)
				completed = windowPollResult{}
				lease, outcome, done, err := b.suppressPrepaintCandidate(ctx, eligible, prepaintEligible, retryable, notice, watchWindowEvents, stableInterval == 0, schedule)
				b.probe.Release(notice.Element)
				notice.Element = 0
				if lease != nil || err != nil || done {
					return lease, outcome, err
				}
			} else if notice.Element != 0 {
				b.probe.Release(notice.Element)
				notice.Element = 0
			}
			if !sampling {
				// A later application notice can start another bounded burst.
				started := time.Now()
				pollUntil = started.Add(schedule.Limit)
				fastUntil = started.Add(schedule.FastFor)
				fast = schedule.FastFor > 0
				sampling = true
				ticker.Reset(initialInterval)
				deadline.Reset(time.Until(pollUntil))
				tickerC, deadlineC = ticker.C, deadline.C
			}
			pollDue = true
			continue
		}
		if sampling && pollDue && inflight == nil && !havePoll {
			pollDue = false
			if err := b.checkIdentity(); err != nil {
				return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
			}
			excluded := excludeActiveWindowLeases(b.pid, b.existing)
			if splitPoll && notices != nil && prepaintEligible != nil {
				windows, err := splitProbe.VisibleCandidates(b.pid, excluded)
				detectedAt := time.Now()
				if len(windows) == 1 && err == nil {
					if haveNotice = takeNotice(); haveNotice {
						continue
					}
					results := make(chan windowPollResult)
					inflight = results
					go func() {
						windows, err := splitProbe.ClassifyVisibleCandidate(b.pid, windows)
						select {
						case results <- windowPollResult{windows: windows, err: err, detectedAt: detectedAt}:
						case <-pollCtx.Done():
							releaseWindows(b.probe, windows)
						}
					}()
				} else {
					completed = windowPollResult{windows: windows, err: err, detectedAt: detectedAt}
					havePoll = true
				}
			} else {
				var classifyAt time.Time
				if timing != nil {
					classifyAt = time.Now()
				}
				windows, err := b.probe.Windows(b.pid, excluded)
				completed = windowPollResult{windows: windows, err: err, detectedAt: time.Now(), classifyAt: classifyAt}
				havePoll = true
			}
			if havePoll && prepaintEligible != nil {
				continue // Recheck notices before consuming this result.
			}
		}
		if havePoll {
			windows, err, detectedAt := completed.windows, completed.err, completed.detectedAt
			if timing != nil && len(windows) == 1 {
				begin := completed.classifyAt
				if begin.IsZero() {
					begin = detectedAt
				}
				timing.classify(begin, time.Time{})
			}
			completed, havePoll = windowPollResult{}, false
			if err != nil {
				releaseWindows(b.probe, windows)
				return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrUnavailable, err)
			}
			excluded := excludeActiveWindowLeases(b.pid, b.existing)
			newWindows := make([]Window, 0, 2)
			for _, window := range windows {
				_, old := excluded[window.ID]
				if window.OwnerPID != b.pid || window.ID == 0 || old {
					if window.Element != 0 {
						b.probe.Release(window.Element)
					}
					continue
				}
				newWindows = append(newWindows, window)
			}
			if len(newWindows) > 1 {
				for _, window := range newWindows {
					observeWindowCandidate(ctx, window.ID)
				}
				timing.reject(CandidateRejectAmbiguous)
				releaseWindows(b.probe, newWindows)
				return nil, OutcomeAmbiguous, ErrAmbiguous
			}
			if len(newWindows) == 1 {
				window := newWindows[0]
				observeWindowCandidate(ctx, window.ID)
				if !window.OnScreen {
					timing.reject(CandidateRejectVisibility)
					releaseWindows(b.probe, newWindows)
					candidateID, stableSince = 0, time.Time{}
				} else if !eligible(window) {
					rejectWindowCandidate(ctx, window, CandidateRejectOther)
					releaseWindows(b.probe, newWindows)
					candidateID, stableSince = 0, time.Time{}
				} else if stableInterval > 0 && candidateID != window.ID {
					releaseWindows(b.probe, newWindows)
					candidateID, stableSince = window.ID, time.Now()
				} else if stableInterval == 0 || time.Since(stableSince) >= stableInterval {
					lease, outcome, err := b.moveWindow(ctx, window, watchWindowEvents, false, detectedAt)
					if lease == nil && errors.Is(err, ErrVisibilityConflict) {
						retry, focusErr := b.visibilityMayRecover(window.Element)
						if retry {
							err = nil
						} else if focusErr != nil {
							releaseWindows(b.probe, newWindows)
							return nil, outcome, focusErr
						}
					}
					releaseWindows(b.probe, newWindows)
					if lease != nil || err != nil {
						return lease, outcome, err
					}
					candidateID, stableSince = 0, time.Time{}
				} else {
					releaseWindows(b.probe, newWindows)
				}
			} else {
				candidateID, stableSince = 0, time.Time{}
			}
		}
		if sampling && pollDue && inflight == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil, OutcomeCancelled, ctx.Err()
		case <-deadlineC:
		case <-tickerC:
			pollDue = true
		case notice, noticeOpen = <-notices:
			haveNotice = true
		case completed = <-inflight:
			inflight = nil
			if discardPoll || !sampling || !time.Now().Before(pollUntil) {
				releaseWindows(b.probe, completed.windows)
				completed = windowPollResult{}
				discardPoll = false
			} else {
				havePoll = true
			}
		}
	}
}

func (b *Baseline) suppressPrepaintCandidate(ctx context.Context, eligible, prepaintEligible, retryable func(Window) bool, notice ApplicationNotice, watchWindowEvents, allowVisible bool, schedule PollSchedule) (*Lease, Outcome, bool, error) {
	prepaintProbe, ok := b.probe.(prepaintWindowProbe)
	if !ok {
		return nil, OutcomeUnchanged, false, nil
	}
	element := notice.Element
	if timing := timingFromContext(ctx); timing != nil {
		timing.classify(time.Now(), notice.receivedAt)
	}
	detectedAt := notice.receivedAt
	if detectedAt.IsZero() {
		detectedAt = time.Now()
	}
	var target Window
	var retryUntil time.Time
	var window Window
	for {
		if err := ctx.Err(); err != nil {
			return nil, OutcomeCancelled, true, err
		}
		if target.ID != 0 && !time.Now().Before(retryUntil) {
			return nil, OutcomeUnchanged, false, nil
		}
		if err := b.checkIdentity(); err != nil {
			return nil, OutcomeUnavailable, true, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
		}
		current, visibleCount, found, err := prepaintProbe.WindowForPrepaint(b.pid, element)
		window = current
		if err := ctx.Err(); err != nil {
			return nil, OutcomeCancelled, true, err
		}
		if target.ID != 0 && !time.Now().Before(retryUntil) {
			return nil, OutcomeUnchanged, false, nil
		}
		if err != nil {
			if errors.Is(err, ErrAmbiguous) {
				timingFromContext(ctx).reject(CandidateRejectAmbiguous)
				return nil, OutcomeAmbiguous, true, err
			}
			return nil, OutcomeUnavailable, true, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if !found || window.ID == 0 || window.OwnerPID != b.pid || window.Element != element {
			return nil, OutcomeUnchanged, false, nil
		}
		observeWindowCandidate(ctx, window.ID)
		if target.ID != 0 {
			if window.ID != target.ID {
				rejectWindowCandidate(ctx, window, CandidateRejectIdentity)
				return nil, OutcomeUnchanged, false, nil
			}
			if window.Layer != target.Layer {
				rejectWindowCandidate(ctx, window, CandidateRejectLayer)
				return nil, OutcomeUnchanged, false, nil
			}
			if !sameRect(window.Frame, target.Frame) {
				rejectWindowCandidate(ctx, window, CandidateRejectGeometry)
				return nil, OutcomeUnchanged, false, nil
			}
		}
		_, existed := b.prepaintExisting[window.ID]
		_, excluded := b.existing[window.ID]
		if existed || excluded || hasActiveWindowLease(b.pid, window.ID) {
			return nil, OutcomeUnchanged, false, nil
		}
		if window.OnScreen && (!allowVisible || visibleCount != 1) {
			if visibleCount != 1 {
				timingFromContext(ctx).reject(CandidateRejectAmbiguous)
			} else {
				timingFromContext(ctx).reject(CandidateRejectVisibility)
			}
			return nil, OutcomeUnchanged, false, nil
		}
		visibleWindow := window
		visibleWindow.OnScreen = true
		prepaintAccepted := window.OnScreen || prepaintEligible(window)
		if prepaintAccepted && eligible(visibleWindow) {
			break
		}
		rejectWindowCandidate(ctx, window, CandidateRejectOther)
		if retryable == nil || !retryable(window) {
			return nil, OutcomeUnchanged, false, nil
		}
		if target.ID == 0 {
			target = window
			retryUntil = time.Now().Add(schedule.Limit)
		}
		timer := time.NewTimer(min(schedule.Interval, time.Until(retryUntil)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, OutcomeCancelled, true, ctx.Err()
		case <-timer.C:
		}
	}
	lease, outcome, err := b.moveWindow(ctx, window, watchWindowEvents, allowVisible && retryable != nil, detectedAt)
	if lease == nil && errors.Is(err, ErrVisibilityConflict) {
		retry, focusErr := b.visibilityMayRecover(element)
		if retry {
			return nil, OutcomeUnchanged, false, nil
		}
		if focusErr != nil {
			return nil, outcome, true, focusErr
		}
	}
	return lease, outcome, lease != nil || err != nil, err
}

func (b *Baseline) visibilityMayRecover(element uintptr) (bool, error) {
	if b == nil || b.focusProbe == nil {
		return false, nil
	}
	if err := b.checkIdentity(); err != nil {
		return false, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	state, err := b.focusProbe.ApplicationVisibility(b.pid, element)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	if state.FocusedPID <= 0 || state.FocusedPID == b.pid {
		return false, ErrVisibilityConflict
	}
	return state.Hidden || !state.ContainsElement, nil
}

func (b *Baseline) moveWindow(ctx context.Context, window Window, watchWindowEvents, useExactNotice bool, detectedAt time.Time) (*Lease, Outcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, err
	}
	observeWindowCandidate(ctx, window.ID)
	timing := timingFromContext(ctx)
	timing.classified("position")
	lease := &Lease{
		pid: b.pid, windowID: window.ID, checkIdentity: b.checkIdentity,
		probe: b.probe, reconcileWindowEvents: b.focusProbe != nil,
	}
	if !claimWindow(b.pid, window.ID) {
		return nil, OutcomeUnchanged, nil
	}
	parkConfirmed := false
	defer func() {
		if !parkConfirmed {
			_ = lease.release()
		}
	}()
	if err := b.checkIdentity(); err != nil {
		return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	if timing != nil && timing.SetBeginUS == -1 {
		if timing.notice.IsZero() {
			timing.DetectUS = detectedAt.Sub(timing.start).Microseconds()
		}
		timing.GuardUS = time.Since(timing.start).Microseconds()
		timing.VerifiedAfterShow = false
	}
	current, found, err := b.probe.WindowByID(b.pid, window.ID)
	if err != nil || !found || current.OwnerPID != b.pid || current.ID != window.ID {
		if err == nil {
			err = ErrWindowChanged
		}
		rejectWindowCandidate(ctx, window, CandidateRejectIdentity)
		return nil, OutcomeUnchanged, fmt.Errorf("%w: %v", ErrWindowChanged, err)
	}
	if current.Layer != window.Layer {
		rejectWindowCandidate(ctx, window, CandidateRejectLayer)
		return nil, OutcomeUnchanged, ErrWindowChanged
	}
	if !sameRect(current.Frame, window.Frame) {
		rejectWindowCandidate(ctx, window, CandidateRejectGeometry)
		return nil, OutcomeUnchanged, ErrWindowChanged
	}
	if current.OnScreen != window.OnScreen {
		probe, ok := b.probe.(splitWindowPollProbe)
		if !current.OnScreen || !useExactNotice || !ok {
			return nil, OutcomeUnchanged, nil
		}
		// The notice already classified this AX element. Recheck CG uniqueness
		// after order-front so it does not need another AX classification.
		visible, err := probe.VisibleCandidates(b.pid, b.existing)
		if err != nil || len(visible) == 0 {
			timing.reject(CandidateRejectVisibility)
			return nil, OutcomeUnchanged, nil
		}
		if len(visible) != 1 {
			timing.reject(CandidateRejectAmbiguous)
			return nil, OutcomeAmbiguous, ErrAmbiguous
		}
		row := visible[0]
		if !row.OnScreen || row.OwnerPID != current.OwnerPID || row.ID != current.ID ||
			row.Layer != current.Layer || !sameRect(row.Frame, current.Frame) {
			if row.Layer != current.Layer {
				timing.reject(CandidateRejectLayer)
			} else if !sameRect(row.Frame, current.Frame) {
				timing.reject(CandidateRejectGeometry)
			} else {
				timing.reject(CandidateRejectIdentity)
			}
			return nil, OutcomeUnchanged, nil
		}
		if timing != nil {
			timing.VerifiedAfterShow = true
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, err
	}
	position := window.Position
	// A fresh AX geometry batch paired with the exact CG row proves the
	// rollback anchor. Slow or incomplete snapshots still need a position read.
	const geometryFreshness = 20 * time.Millisecond
	if window.geometryReadAt.IsZero() || time.Since(window.geometryReadAt) > geometryFreshness ||
		window.AXMatchCount != 1 || !sameRect(Rect{Origin: position, Size: window.Size}, current.Frame) {
		position, err = b.probe.Position(window.Element)
		if err != nil || !samePoint(position, window.Position) {
			if err == nil {
				err = ErrWindowChanged
			}
			return nil, OutcomeUnchanged, fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
	}
	pid, err := b.probe.ElementPID(window.Element)
	if err != nil || pid != b.pid {
		if err == nil {
			err = ErrWindowChanged
		}
		return nil, OutcomeUnchanged, fmt.Errorf("%w: %v", ErrWindowChanged, err)
	}
	if !finitePoint(position) {
		return nil, OutcomeUnchanged, ErrWindowChanged
	}
	parked := Point{X: -1000000, Y: -1000000}
	if samePoint(position, parked) {
		return nil, OutcomeUnchanged, ErrWindowChanged
	}
	retained := b.probe.Retain(window.Element)
	if retained == 0 {
		return nil, OutcomeUnavailable, ErrUnavailable
	}
	lease.element, lease.original, lease.parked = retained, position, parked
	lease.layer, lease.frameSize, lease.positionSettable = window.Layer, window.Frame.Size, window.PositionSettable
	if watchWindowEvents && !lease.reconcileWindowEvents {
		if err := lease.startWindowEvents(); err != nil {
			return nil, OutcomeUnavailable, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, err
	}
	if b.focusProbe != nil {
		timing.beginFocus()
		err := b.validateFocus(window.Element, useExactNotice && !window.OnScreen && !current.OnScreen)
		timing.endFocus()
		if err != nil {
			return nil, OutcomeUnchanged, err
		}
	}
	if err := b.checkIdentity(); err != nil {
		return nil, OutcomeUnavailable, fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, OutcomeCancelled, err
	}
	timing.beginSet()
	writeErr := b.probe.SetPosition(window.Element, parked)
	timing.endSet()
	if writeErr != nil {
		rollbackErr := lease.rollbackUnconfirmedInitialPark()
		return nil, OutcomeUnchanged, errors.Join(fmt.Errorf("recording window: AXPosition set failed: %w", writeErr), rollbackErr)
	}
	confirmed, err := b.probe.Position(window.Element)
	timing.readback()
	if err != nil || !samePoint(confirmed, parked) {
		rollbackErr := lease.rollbackUnconfirmedInitialPark()
		return nil, OutcomeUnchanged, errors.Join(errors.New("recording window: AXPosition write was not confirmed"), err, rollbackErr)
	}
	if watchWindowEvents && lease.reconcileWindowEvents {
		// A subscription failure leaves the confirmed park owned by the
		// lease. Maintenance can still use its exact-window fallback.
		_ = lease.startWindowEvents()
	}
	parkConfirmed = true
	return lease, OutcomeSuppressed, nil
}

type prepaintApplicationVisibilityProbe interface {
	PrepaintApplicationVisibility(pid int32) (ApplicationVisibility, error)
}

func (b *Baseline) validateFocus(element uintptr, exactOffscreenNotice bool) error {
	if b == nil || b.focusProbe == nil {
		return nil
	}
	var (
		state ApplicationVisibility
		err   error
	)
	earlyProbe, supportsPrepaint := b.focusProbe.(prepaintApplicationVisibilityProbe)
	checkMembership := !exactOffscreenNotice || !supportsPrepaint
	if checkMembership {
		state, err = b.focusProbe.ApplicationVisibility(b.pid, element)
	} else {
		// A classified creation notice and the current same-PID CG row
		// already prove the window. AXWindows can lag those two observations.
		state, err = earlyProbe.PrepaintApplicationVisibility(b.pid)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrVisibilityUnavailable, err)
	}
	// Switching between external editors does not change window ownership.
	if state.Hidden || state.FocusedPID <= 0 || state.FocusedPID == b.pid || (checkMembership && !state.ContainsElement) {
		return ErrVisibilityConflict
	}
	return nil
}

// rollbackUnconfirmedInitialPark restores only a partial initial move of the
// same element while the captured geometry is still intact.
func (s *Lease) rollbackUnconfirmedInitialPark() (result error) {
	if s == nil {
		return ErrUnavailable
	}
	s.mu.Lock()
	defer func() {
		probe, element, source := s.detachLocked()
		s.mu.Unlock()
		if source != nil {
			source.Close()
		}
		if probe != nil && element != 0 {
			probe.Release(element)
		}
	}()
	if s.element == 0 || s.probe == nil || s.checkIdentity == nil {
		return ErrUnavailable
	}
	if err := s.checkIdentity(); err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	window, found, err := s.probe.WindowByID(s.pid, s.windowID)
	if err != nil || !found || window.OwnerPID != s.pid || window.ID != s.windowID ||
		window.Layer != s.layer || !sameSize(window.Frame.Size, s.frameSize) ||
		(!samePoint(window.Frame.Origin, s.original) && !samePoint(window.Frame.Origin, s.parked)) {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrWindowChanged
	}
	pid, err := s.probe.ElementPID(s.element)
	if err != nil || pid != s.pid {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrWindowChanged
	}
	position, err := s.probe.Position(s.element)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrWindowChanged, err)
	}
	size, err := s.probe.Size(s.element)
	if err != nil || !sameSize(size, s.frameSize) {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrWindowChanged
	}
	if samePoint(position, s.original) {
		return nil
	}
	if !samePoint(position, s.parked) {
		return ErrMovedByUser
	}
	if err := s.checkIdentity(); err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	if err := s.probe.SetPosition(s.element, s.original); err != nil {
		return fmt.Errorf("recording window: initial move rollback failed: %w", err)
	}
	confirmed, err := s.probe.Position(s.element)
	if err != nil || !samePoint(confirmed, s.original) {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return errors.New("recording window: initial move rollback was not confirmed")
	}
	s.restored = true
	return nil
}

func releaseWindows(probe Probe, windows []Window) {
	for _, window := range windows {
		if window.Element != 0 {
			probe.Release(window.Element)
		}
	}
}

type Lease struct {
	mu                    sync.Mutex
	pid                   int32
	windowID              uint32
	checkIdentity         func() error
	probe                 Probe
	element               uintptr
	original              Point
	parked                Point
	layer                 int32
	frameSize             Size
	positionSettable      bool
	reconcileWindowEvents bool
	reparkDisabled        bool
	eventSource           WindowEventSource
	released              bool
	restored              bool
}

type windowLeaseKey struct {
	pid int32
	id  uint32
}

// Both types of lease claim the same window key. An overlapping session
// must not hide a recorder while its position is still owned, or vice versa.
var activeWindowLeases = struct {
	sync.Mutex
	owners map[windowLeaseKey]struct{}
}{owners: make(map[windowLeaseKey]struct{})}

func excludeActiveWindowLeases(pid int32, existing map[uint32]struct{}) map[uint32]struct{} {
	activeWindowLeases.Lock()
	defer activeWindowLeases.Unlock()
	excluded := existing
	copied := false
	for key := range activeWindowLeases.owners {
		if key.pid != pid {
			continue
		}
		if _, alreadyExcluded := existing[key.id]; alreadyExcluded {
			continue
		}
		if !copied {
			excluded = make(map[uint32]struct{}, len(existing)+1)
			maps.Copy(excluded, existing)
			copied = true
		}
		excluded[key.id] = struct{}{}
	}
	return excluded
}

func hasActiveWindowLease(pid int32, id uint32) bool {
	activeWindowLeases.Lock()
	defer activeWindowLeases.Unlock()
	_, ok := activeWindowLeases.owners[windowLeaseKey{pid: pid, id: id}]
	return ok
}

func claimWindow(pid int32, id uint32) bool {
	activeWindowLeases.Lock()
	defer activeWindowLeases.Unlock()
	key := windowLeaseKey{pid: pid, id: id}
	if _, exists := activeWindowLeases.owners[key]; exists {
		return false
	}
	activeWindowLeases.owners[key] = struct{}{}
	return true
}

func releaseWindow(pid int32, id uint32) {
	activeWindowLeases.Lock()
	defer activeWindowLeases.Unlock()
	delete(activeWindowLeases.owners, windowLeaseKey{pid: pid, id: id})
}

// LeaseWindowObservation contains only the exact CG window's identity and
// geometry for the low-frequency re-entry and order-out checks.
type LeaseWindowObservation struct {
	Window   Window
	Found    bool
	AtParked bool
}

// ObserveWindow performs only the exact CG window lookup; it never queries AX.
func (s *Lease) ObserveWindow() (LeaseWindowObservation, error) {
	if s == nil {
		return LeaseWindowObservation{}, ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.released || s.element == 0 || s.probe == nil {
		return LeaseWindowObservation{}, ErrUnavailable
	}
	window, found, err := s.probe.WindowByID(s.pid, s.windowID)
	if err != nil {
		return LeaseWindowObservation{}, fmt.Errorf("%w: %v", ErrWindowChanged, err)
	}
	if !found {
		return LeaseWindowObservation{}, nil
	}
	if window.ID != s.windowID || window.OwnerPID != s.pid {
		return LeaseWindowObservation{}, ErrWindowChanged
	}
	return LeaseWindowObservation{
		Window:   window,
		Found:    true,
		AtParked: samePoint(window.Frame.Origin, s.parked),
	}, nil
}

// ReparkIfLayout applies one adapter-approved move/resize transition to the
// exact retained AX element. The caller decides which layouts are automatic;
// this lease supplies the PID/window fence and the captured original point.
func (s *Lease) ReparkIfLayout(policy ReparkPolicy) (bool, error) {
	return s.reparkIfLayout(policy, false)
}

func (s *Lease) reparkIfLayout(policy ReparkPolicy, allowParkedAXLead bool) (bool, error) {
	if s == nil {
		return false, ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.released || s.restored || s.element == 0 || s.probe == nil || policy == nil {
		return false, ErrUnavailable
	}
	if s.reparkDisabled {
		return false, nil
	}
	validator, ok := s.probe.(boundWindowProbe)
	if !ok {
		s.reparkDisabled = true
		return false, ErrUnavailable
	}
	window, found, err := validator.WindowByIDWithAX(s.pid, s.windowID, s.element)
	if err != nil {
		s.reparkDisabled = true
		return false, fmt.Errorf("%w: %v", ErrWindowChanged, err)
	}
	if !found {
		// An ordered-out window or an incomplete AX snapshot can be absent
		// briefly while the same retained window is still alive.
		return false, nil
	}
	if window.OwnerPID != s.pid || window.ID != s.windowID || window.Element != s.element {
		s.reparkDisabled = true
		return false, ErrWindowChanged
	}
	// A move or resize notification can expose the next AX position while
	// the compositor still reports the retained window at its parked point.
	if !window.OnScreen && (!allowParkedAXLead || !samePoint(window.Frame.Origin, s.parked) || samePoint(window.Position, s.parked)) {
		return false, nil
	}
	if window.Layer != s.layer {
		s.reparkDisabled = true
		return false, ErrWindowChanged
	}
	// The bound lookup checks the retained element's PID and samples its AX
	// geometry alongside the exact CG record.
	window.PositionSettable = s.positionSettable
	position := window.Position
	switch policy(window, s.original, s.parked, s.frameSize) {
	case ReparkWait:
		return false, nil
	case ReparkDisable:
		s.reparkDisabled = true
		return false, nil
	case ReparkNow:
		if samePoint(position, s.parked) {
			return false, nil
		}
	default:
		s.reparkDisabled = true
		return false, ErrUnavailable
	}
	if !s.positionSettable {
		s.reparkDisabled = true
		return false, ErrUnavailable
	}
	if err := s.probe.SetPosition(s.element, s.parked); err != nil {
		s.reparkDisabled = true
		return false, fmt.Errorf("recording window: AXPosition repark failed: %w", err)
	}
	confirmed, err := s.probe.Position(s.element)
	if err != nil || !samePoint(confirmed, s.parked) {
		s.reparkDisabled = true
		if err != nil {
			return false, fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return false, errors.New("recording window: AXPosition repark was not confirmed")
	}
	return true, nil
}

func (s *Lease) RestoreAfterDismissal(ctx context.Context) error {
	if s == nil {
		return nil
	}
	return s.WaitForOrderOut(ctx)
}

// startWindowEvents subscribes to the exact retained AX element. The prompt
// path calls it after the first confirmed write.
func (s *Lease) startWindowEvents() error {
	if s == nil {
		return ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.released || s.element == 0 || s.probe == nil || s.checkIdentity == nil {
		return ErrUnavailable
	}
	if s.eventSource != nil {
		return nil
	}
	provider, ok := s.probe.(windowEventProbe)
	if !ok {
		return ErrUnavailable
	}
	if err := s.checkIdentity(); err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	pid, err := s.probe.ElementPID(s.element)
	if err != nil || pid != s.pid {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrWindowChanged
	}
	source, err := provider.WatchWindow(s.pid, s.element)
	if err != nil {
		return err
	}
	if source == nil {
		return ErrUnavailable
	}
	if err := s.checkIdentity(); err != nil {
		source.Close()
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	s.eventSource = source
	return nil
}

func (s *Lease) WindowEvents() <-chan WindowEvent {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eventSource == nil {
		return nil
	}
	return s.eventSource.Events()
}

func (s *Lease) IsReleased() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.released
}

// ReleaseWithoutRestore retires a lease after its observed AX element is
// destroyed. It does not touch a later window that may reuse the CG number.
func (s *Lease) ReleaseWithoutRestore() error { return s.release() }

// WaitForOrderOut is the shared low-frequency CG fallback used after a normal
// end. It restores only after consecutive off-screen observations and while
// the captured window still owns the parked point.
func (s *Lease) WaitForOrderOut(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	interval := orderOutConfirmationInterval
	var offscreenSince time.Time
	for {
		if err := s.checkIdentity(); err != nil {
			return s.release()
		}
		w, found, err := s.probe.WindowByID(s.pid, s.windowID)
		if err != nil {
			_ = s.release()
			return err
		}
		if !found {
			return s.release()
		}
		if w.OnScreen {
			offscreenSince = time.Time{}
		} else {
			now := time.Now()
			if offscreenSince.IsZero() {
				offscreenSince = now
			} else if now.Sub(offscreenSince) >= orderOutConfirmationInterval {
				err := s.restore(true)
				if err != errStillOnScreen {
					return err
				}
				offscreenSince = time.Time{}
			}
		}
		delay := interval
		if !offscreenSince.IsZero() {
			delay = orderOutConfirmationInterval
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return s.Restore(context.Background())
		case <-timer.C:
		}
		interval = min(interval*2, 500*time.Millisecond)
	}
}

func (s *Lease) Restore(context.Context) error { return s.restore(false) }

func (s *Lease) restore(requireOrderOut bool) (result error) {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.restored {
		s.mu.Unlock()
		return nil
	}
	defer func() {
		if result == errStillOnScreen {
			s.mu.Unlock()
			return
		}
		probe, element, source := s.detachLocked()
		s.mu.Unlock()
		if source != nil {
			source.Close()
		}
		if probe != nil && element != 0 {
			probe.Release(element)
		}
	}()
	if s.probe == nil || s.checkIdentity == nil || s.element == 0 {
		return ErrUnavailable
	}
	if err := s.checkIdentity(); err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	window, found, err := s.probe.WindowByID(s.pid, s.windowID)
	if err != nil || !found || window.OwnerPID != s.pid || window.ID != s.windowID || window.Layer != s.layer {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrWindowChanged
	}
	if requireOrderOut && window.OnScreen {
		return errStillOnScreen
	}
	if !samePoint(window.Frame.Origin, s.parked) {
		return ErrMovedByUser
	}
	pid, err := s.probe.ElementPID(s.element)
	if err != nil || pid != s.pid {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrWindowChanged
	}
	position, err := s.probe.Position(s.element)
	if err != nil || !samePoint(position, s.parked) {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrWindowChanged, err)
		}
		return ErrMovedByUser
	}
	if err := s.checkIdentity(); err != nil {
		return fmt.Errorf("%w: %v", ErrIdentityChanged, err)
	}
	if requireOrderOut {
		// AX geometry reads can cross another order-front. Refresh CG at the
		// write boundary and keep the lease if the recorder became visible.
		window, found, err := s.probe.WindowByID(s.pid, s.windowID)
		if err != nil || !found || window.OwnerPID != s.pid || window.ID != s.windowID || window.Layer != s.layer {
			if err != nil {
				return fmt.Errorf("%w: %v", ErrWindowChanged, err)
			}
			return ErrWindowChanged
		}
		if window.OnScreen {
			return errStillOnScreen
		}
		if !samePoint(window.Frame.Origin, s.parked) {
			return ErrMovedByUser
		}
	}
	if err := s.probe.SetPosition(s.element, s.original); err != nil {
		return fmt.Errorf("recording window: AXPosition restore failed: %w", err)
	}
	restored, err := s.probe.Position(s.element)
	if err != nil || !samePoint(restored, s.original) {
		return errors.New("recording window: AXPosition restore was not confirmed")
	}
	s.restored = true
	return nil
}

func (s *Lease) release() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	probe, element, source := s.detachLocked()
	s.mu.Unlock()
	if source != nil {
		source.Close()
	}
	if probe != nil && element != 0 {
		probe.Release(element)
	}
	return nil
}

// detachLocked drops all lease ownership before native Close joins its runloop
// source. Event handlers may re-enter the lease and must never wait behind a
// mutex held by that join.
func (s *Lease) detachLocked() (Probe, uintptr, WindowEventSource) {
	if s.released {
		return nil, 0, nil
	}
	probe, element, source := s.probe, s.element, s.eventSource
	s.eventSource = nil
	s.element = 0
	s.released = true
	releaseWindow(s.pid, s.windowID)
	return probe, element, source
}

func samePoint(a, b Point) bool { return a.X == b.X && a.Y == b.Y }
func sameSize(a, b Size) bool   { return a.Width == b.Width && a.Height == b.Height }
func sameRect(a, b Rect) bool   { return samePoint(a.Origin, b.Origin) && sameSize(a.Size, b.Size) }
func finitePoint(value Point) bool {
	return !math.IsNaN(value.X) && !math.IsNaN(value.Y) && !math.IsInf(value.X, 0) && !math.IsInf(value.Y, 0)
}
func finiteSize(value Size) bool {
	return !math.IsNaN(value.Width) && !math.IsNaN(value.Height) && !math.IsInf(value.Width, 0) && !math.IsInf(value.Height, 0)
}
