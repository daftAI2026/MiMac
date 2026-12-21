// [INPUT] Bound process baseline, exact window metadata, and prompt outcome.
// [OUTPUT] Existing position or visibility lease with fixed rejection classes.
// [POS] Adapter-owned recording-window and prompt eligibility.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	recordingWindowLayer       = int32(2147483629)
)

var (
	compactRecordingSize    = windowlease.Size{Width: 200, Height: 130}
	expandedRecordingSize   = windowlease.Size{Width: 350, Height: 180}
	completionRecordingSize = windowlease.Size{Width: 243, Height: 130}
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
	ctx = windowlease.WithCandidateClassifier(ctx, recordingBarWindowRejection)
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
	ctx = windowlease.WithCandidateClassifier(ctx, promptWindowRejection)
	lease, outcome, err := b.inner.SuppressWithWindowCreatedPrepaint(ctx, wechatVisiblePromptWindow, wechatPrepaintPromptWindow,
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

func recordingCenterMatches(current, original float64) bool {
	// WeType rounds the origin of odd-width completion frames to whole points.
	// That can shift the center of an already-bound recorder by half a point.
	const centerRounding = 0.5
	return math.Abs(current-original) <= centerRounding
}

func centeredRecordingLayout(pos windowlease.Point, size windowlease.Size, original windowlease.Point, originalSize windowlease.Size) bool {
	return size.Width >= compactRecordingSize.Width && size.Width <= expandedRecordingSize.Width &&
		size.Height >= compactRecordingSize.Height && size.Height <= expandedRecordingSize.Height &&
		recordingCenterMatches(pos.X+size.Width/2, original.X+originalSize.Width/2) &&
		math.Abs(pos.Y+size.Height-(original.Y+originalSize.Height)) <= 0.01
}

// The expanded recorder shrinks as it moves from the parked point toward
// the display origin. AX and CG may report different frames on this path.
func shrinkingCompletion(pos windowlease.Point, size windowlease.Size, parked windowlease.Point) bool {
	return size.Height == completionRecordingSize.Height &&
		size.Width >= completionRecordingSize.Width && size.Width <= expandedRecordingSize.Width &&
		pos.X > parked.X && pos.Y > parked.Y && pos.Y < 0 && pos.X <= pos.Y && pos.Y-pos.X < completionRecordingSize.Width
}

func weTypeLayoutDecision(window windowlease.Window, original, parked windowlease.Point, originalSize windowlease.Size, active bool) windowlease.ReparkDecision {
	if !wechatBoundRecordingWindow(window) || !finiteWindowGeometry(window) {
		return windowlease.ReparkDisable
	}
	if window.Position == parked {
		return windowlease.ReparkWait
	}
	size := window.Size
	centered := centeredRecordingLayout(window.Position, size, original, originalSize)
	// The expanded recorder can finish with its narrower status panel
	// straddling the top-left display origin instead of its old center.
	// Only a retained recorder can take this path, never a new window.
	atOrigin := originalSize == expandedRecordingSize && size == completionRecordingSize &&
		window.Position.Y == 0 && window.Position.X < 0 && window.Position.X+size.Width > 0
	if !window.OnScreen {
		// The recorder can resize to 243 points to show its processing status.
		if window.Frame.Origin == parked && (centered || atOrigin) && (knownRecordingSize(size) || size == completionRecordingSize) {
			return windowlease.ReparkNow
		}
		return windowlease.ReparkWait
	}
	if originalSize == expandedRecordingSize && shrinkingCompletion(window.Position, size, parked) {
		return windowlease.ReparkWait
	}
	// AX already has the final position, but CG can still show the same
	// status panel centered at the bottom or finishing its animation.
	if atOrigin && (shrinkingCompletion(window.Frame.Origin, window.Frame.Size, parked) ||
		(window.Frame.Size == completionRecordingSize && centeredRecordingLayout(window.Frame.Origin, window.Frame.Size, original, originalSize))) {
		return windowlease.ReparkNow
	}
	// A panel already parked outside every display cannot receive a mouse
	// down there. During capture its known layouts may reopen at a new caret
	// or on another display. The same panel can reanchor its completion
	// layout during dismissal, including after the session has ended.
	reanchored := knownRecordingSize(size) || atOrigin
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
	return recordingWindowRejection(window) == windowlease.CandidateRejectNone
}

func recordingWindowRejection(window windowlease.Window) windowlease.CandidateRejection {
	if window.Layer != recordingWindowLayer {
		return windowlease.CandidateRejectLayer
	}
	if !finiteWindowGeometry(window) {
		return windowlease.CandidateRejectGeometry
	}
	if window.ID == 0 || window.OwnerPID <= 0 || window.Role != "AXWindow" || window.Subrole != "AXSystemDialog" ||
		!window.IdentifierKnown || !window.IdentifierEmpty || !window.DescriptionKnown || !window.DescriptionEmpty ||
		window.AXMatchCount != 1 || window.Element == 0 {
		return windowlease.CandidateRejectIdentity
	}
	if !window.PositionSettable {
		return windowlease.CandidateRejectCapability
	}
	if !window.ChildrenKnown || len(window.ChildRoles) != 0 {
		return windowlease.CandidateRejectChildren
	}
	return windowlease.CandidateRejectNone
}

func recordingBarWindowRejection(window windowlease.Window) windowlease.CandidateRejection {
	if reason := recordingWindowRejection(window); reason != windowlease.CandidateRejectNone {
		return reason
	}
	if window.Frame.Size != compactRecordingSize || window.Position != window.Frame.Origin || window.Size != window.Frame.Size {
		return windowlease.CandidateRejectGeometry
	}
	return windowlease.CandidateRejectNone
}

func promptWindowRejection(window windowlease.Window) windowlease.CandidateRejection {
	if reason := recordingWindowRejection(window); reason != windowlease.CandidateRejectNone {
		return reason
	}
	if !knownRecordingSize(window.Frame.Size) || window.Position != window.Frame.Origin || window.Size != window.Frame.Size {
		return windowlease.CandidateRejectGeometry
	}
	return windowlease.CandidateRejectNone
}

// The full role/children/string classifier runs once when the new window is
// claimed. During its lease, the exact retained AX element, owner PID, CG ID,
// layer, and captured writable-position capability are the identity fence.
func wechatBoundRecordingWindow(window windowlease.Window) bool {
	return window.OwnerPID > 0 && window.Layer == recordingWindowLayer &&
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

// A newly created prompt can already use the expanded or voice-text layout.
// Match the visible classifier before first paint without broadening the
// separate app-wide visibility policy or claiming an existing window.
func wechatPrepaintPromptWindow(window windowlease.Window) bool {
	return !window.OnScreen && wechatPromptLayout(window)
}

func wechatVisiblePromptWindow(window windowlease.Window) bool {
	return window.OnScreen && wechatPromptLayout(window)
}

func wechatPromptLayout(window windowlease.Window) bool {
	return promptWindowRejection(window) == windowlease.CandidateRejectNone
}

func wechatRecordingWindow(window windowlease.Window) bool {
	return window.OnScreen && recordingBarWindowRejection(window) == windowlease.CandidateRejectNone
}
