package wetype

import (
	"context"
	"math"
	"time"

	"mimac.local/mimac/internal/adapters/windowlease"
)

type PresentationOutcome = windowlease.Outcome

var (
	ErrPresentationUnavailable = windowlease.ErrUnavailable
	ErrPresentationAmbiguous   = windowlease.ErrAmbiguous
)

const (
	recordingObserveLimit      = 800 * time.Millisecond
	recordingPollInterval      = 20 * time.Millisecond
	recordingStableInterval    = 60 * time.Millisecond
	promptFastObserveLimit     = 600 * time.Millisecond
	promptFastPollInterval     = 4 * time.Millisecond
	promptDismissalQuietPeriod = 650 * time.Millisecond
	wechatRecordingLayer       = int32(2147483629)
)

var (
	compactRecordingSize  = windowlease.Size{Width: 200, Height: 130}
	expandedRecordingSize = windowlease.Size{Width: 350, Height: 180}
)

type RecordingBarBaseline struct{ inner *windowlease.Baseline }

// RecordingBarSuppression is the WeType-specific lease policy. The host's
// existing per-session worker calls Maintain for the full session lifetime;
// no second watcher goroutine or session clock is created here.
type RecordingBarSuppression struct{ *windowlease.Lease }

// CaptureRecordingBarBaseline binds a one-shot window baseline to the exact,
// already-running WeType process selected by the host. Failure leaves its UI
// unchanged. The host scopes the returned baseline to its active voice session.
func CaptureRecordingBarBaseline(pid int32, expectedExecutable string) *RecordingBarBaseline {
	return captureRecordingBarBaselineNative(pid, expectedExecutable)
}

func (b *RecordingBarBaseline) PrepareObservation() error {
	if b == nil || b.inner == nil {
		return ErrPresentationUnavailable
	}
	return b.inner.PrepareObservation()
}

func (b *RecordingBarBaseline) CloseObservation() {
	if b != nil && b.inner != nil {
		b.inner.CloseObservation()
	}
}

func (b *RecordingBarBaseline) Suppress(ctx context.Context) (*RecordingBarSuppression, PresentationOutcome, error) {
	if b == nil || b.inner == nil {
		return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
	}
	lease, outcome, err := b.inner.SuppressWithWindowEvents(ctx, wechatRecordingWindow,
		recordingObserveLimit, recordingPollInterval, recordingStableInterval)
	if lease == nil {
		return nil, outcome, err
	}
	return &RecordingBarSuppression{Lease: lease}, outcome, err
}

func (b *RecordingBarBaseline) suppressWithPrepaint(ctx context.Context) (*RecordingBarSuppression, PresentationOutcome, error) {
	if b == nil || b.inner == nil {
		return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
	}
	lease, outcome, err := b.inner.SuppressWithWindowCreatedPrepaint(ctx, wechatVisiblePromptWindow, wechatPrepaintRecordingWindow,
		windowlease.PollSchedule{
			Limit:        recordingObserveLimit,
			Interval:     recordingPollInterval,
			FastFor:      promptFastObserveLimit,
			FastInterval: promptFastPollInterval,
		}, 0)
	if lease == nil {
		return nil, outcome, err
	}
	return &RecordingBarSuppression{Lease: lease}, outcome, err
}

// Maintain runs on the existing session worker until this window is dismissed.
func (s *RecordingBarSuppression) Maintain(ctx context.Context, sessionEnd <-chan struct{}) error {
	if s == nil {
		return nil
	}
	// The window owner lays out each new presentation. A coordinate
	// write during cleanup could bring a fading panel back onto a display.
	return s.MaintainLayoutThroughDismissal(ctx, sessionEnd, weTypeLayoutDecision, promptDismissalQuietPeriod)
}

func weTypeLayoutDecision(window windowlease.Window, original, parked windowlease.Point, originalSize windowlease.Size, active bool) windowlease.ReparkDecision {
	if !wechatBoundRecordingWindow(window) || !finiteWindowGeometry(window) {
		return windowlease.ReparkDisable
	}
	if window.Position == parked {
		return windowlease.ReparkWait
	}
	size := window.Size
	centered := size.Width >= compactRecordingSize.Width && size.Width <= expandedRecordingSize.Width &&
		size.Height >= compactRecordingSize.Height && size.Height <= expandedRecordingSize.Height &&
		math.Abs(window.Position.X+size.Width/2-(original.X+originalSize.Width/2)) <= 0.01 &&
		math.Abs(window.Position.Y+size.Height-(original.Y+originalSize.Height)) <= 0.01
	// A panel already parked outside every display cannot receive a mouse
	// down there. During capture its known layouts may reopen at a new caret
	// or on another display. The same panel can reanchor its completion
	// layout during dismissal, including after the session has ended.
	reanchored := knownRecordingSize(size)
	if window.Frame.Origin == parked || (window.Frame.Origin == window.Position && window.Frame.Size == size) {
		if centered || reanchored {
			return windowlease.ReparkNow
		}
	}
	if !active || window.Frame.Origin != window.Position || window.Frame.Size != size {
		// AX and CG can publish a single frame change on adjacent turns.
		return windowlease.ReparkWait
	}
	return windowlease.ReparkDisable
}

func wechatRecordingWindowIdentity(window windowlease.Window) bool {
	return window.OnScreen && wechatRecordingWindowClassified(window)
}

// wechatPrepaintRecordingWindow accepts only the same exact recording bar
// while it is still off-screen. It is used solely for AXWindowCreated events.
func wechatPrepaintRecordingWindow(window windowlease.Window) bool {
	return !window.OnScreen && wechatRecordingWindowClassified(window) &&
		window.Frame.Size == compactRecordingSize &&
		window.Position == window.Frame.Origin && window.Size == window.Frame.Size
}

func wechatRecordingWindowClassified(window windowlease.Window) bool {
	return window.OwnerPID > 0 && window.Layer == wechatRecordingLayer &&
		window.Role == "AXWindow" && window.Subrole == "AXSystemDialog" &&
		window.IdentifierKnown && window.IdentifierEmpty && window.DescriptionKnown && window.DescriptionEmpty &&
		window.ChildrenKnown && len(window.ChildRoles) == 0 && window.AXMatchCount == 1 &&
		window.Element != 0 && window.PositionSettable
}

// The full role/children/string classifier runs once when the new window is
// claimed. During its lease, the exact retained AX element, owner PID, CG ID,
// layer, and captured writable-position capability are the identity fence.
func wechatBoundRecordingWindow(window windowlease.Window) bool {
	return window.OnScreen && window.OwnerPID > 0 && window.Layer == wechatRecordingLayer &&
		window.AXMatchCount == 1 && window.Element != 0 && window.PositionSettable
}

func finiteWindowGeometry(window windowlease.Window) bool {
	values := []float64{
		window.Frame.Origin.X, window.Frame.Origin.Y, window.Frame.Size.Width, window.Frame.Size.Height,
		window.Position.X, window.Position.Y, window.Size.Width, window.Size.Height,
	}
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return false
		}
	}
	return window.Frame.Size.Width > 0 && window.Frame.Size.Height > 0 && window.Size.Width > 0 && window.Size.Height > 0
}

func knownRecordingSize(size windowlease.Size) bool {
	return size == compactRecordingSize || size == expandedRecordingSize ||
		size == (windowlease.Size{Width: 254, Height: 130})
}

func wechatVisiblePromptWindow(window windowlease.Window) bool {
	return wechatRecordingWindowIdentity(window) && knownRecordingSize(window.Frame.Size) &&
		window.Position == window.Frame.Origin && window.Size == window.Frame.Size
}

func wechatRecordingWindow(window windowlease.Window) bool {
	return wechatRecordingWindowIdentity(window) &&
		window.Frame.Size == compactRecordingSize &&
		window.Position == window.Frame.Origin && window.Size == window.Frame.Size
}
