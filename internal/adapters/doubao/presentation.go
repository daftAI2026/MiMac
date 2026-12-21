// [INPUT] Bound process baseline, exact window metadata, and prompt outcome.
// [OUTPUT] Existing prompt-window lease with fixed rejection classification.
// [POS] Adapter-owned recording-window eligibility and suppression.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package doubao

import (
	"context"
	"time"

	"mimac.local/mimac/internal/adapters/windowlease"
)

var (
	ErrPresentationUnavailable     = windowlease.ErrUnavailable
	ErrPresentationAmbiguous       = windowlease.ErrAmbiguous
	ErrPresentationIdentityChanged = windowlease.ErrIdentityChanged
	ErrPresentationWindowChanged   = windowlease.ErrWindowChanged
	ErrPresentationMovedByUser     = windowlease.ErrMovedByUser
	ErrPresentationAlreadyUsed     = windowlease.ErrAlreadyUsed
)

type Outcome = windowlease.Outcome
type Suppression struct{ *windowlease.Lease }

const (
	OutcomeUnchanged   = windowlease.OutcomeUnchanged
	OutcomeSuppressed  = windowlease.OutcomeSuppressed
	OutcomeAmbiguous   = windowlease.OutcomeAmbiguous
	OutcomeCancelled   = windowlease.OutcomeCancelled
	OutcomeUnavailable = windowlease.OutcomeUnavailable
)

type RecordingBarBaseline struct{ inner *windowlease.Baseline }

const (
	presentationObserveLimit = 600 * time.Millisecond
	presentationPollInterval = 4 * time.Millisecond
)

// CaptureRecordingBarBaseline snapshots IDs from the exact, already-running
// Doubao executable selected by the host. The caller must capture immediately
// before the existing voice shortcut. Failure leaves Doubao's display alone.
func CaptureRecordingBarBaseline(pid int32, expectedExecutable string) *RecordingBarBaseline {
	return captureRecordingBarBaselineNative(pid, expectedExecutable)
}

// PrepareObservation arms the target app's window-created observer before the
// caller posts its shortcut.
func (b *RecordingBarBaseline) PrepareObservation() error {
	if b == nil || b.inner == nil {
		return windowlease.ErrUnavailable
	}
	return b.inner.PrepareObservation()
}

func (b *RecordingBarBaseline) CloseObservation() {
	if b != nil && b.inner != nil {
		b.inner.CloseObservation()
	}
}

func captureRecordingBarBaselineWithProbe(pid int32, checkIdentity func() error, probe windowlease.Probe) (*RecordingBarBaseline, error) {
	baseline, err := windowlease.CaptureBaseline(pid, checkIdentity, probe)
	if err != nil {
		return nil, err
	}
	return &RecordingBarBaseline{inner: baseline}, nil
}

func (b *RecordingBarBaseline) Suppress(ctx context.Context) (*Suppression, Outcome, error) {
	if b == nil || b.inner == nil {
		return nil, OutcomeUnavailable, ErrPresentationUnavailable
	}
	ctx = windowlease.WithCandidateClassifier(ctx, recordingWindowRejection)
	lease, outcome, err := b.inner.SuppressOnWindowCreatedWithRetry(ctx, doubaoRecordingWindow, doubaoPrepaintRecordingWindow, doubaoRecordingWindowRetryable, presentationObserveLimit, presentationPollInterval)
	if lease == nil {
		return nil, outcome, err
	}
	return &Suppression{Lease: lease}, outcome, err
}

func (s *Suppression) Maintain(ctx context.Context, sessionEnd <-chan struct{}) error {
	if s == nil {
		return nil
	}
	return s.MaintainLayout(ctx, sessionEnd, doubaoLayoutDecision)
}

func doubaoLayoutDecision(window windowlease.Window, original, parked windowlease.Point, originalSize windowlease.Size, active bool) windowlease.ReparkDecision {
	if window.Position == parked || window.Position != window.Frame.Origin || window.Size != window.Frame.Size {
		return windowlease.ReparkWait
	}
	if window.Size == originalSize && (active || window.Position == original) {
		return windowlease.ReparkNow
	}
	return windowlease.ReparkDisable
}

func doubaoRecordingWindow(window windowlease.Window) bool {
	return window.OnScreen && doubaoRecordingWindowClassified(window)
}

func doubaoPrepaintRecordingWindow(window windowlease.Window) bool {
	return !window.OnScreen && doubaoRecordingWindowClassified(window)
}

func doubaoRecordingWindowClassified(window windowlease.Window) bool {
	return recordingWindowRejection(window) == windowlease.CandidateRejectNone
}

func doubaoRecordingWindowRetryable(window windowlease.Window) bool {
	return !window.ChildrenKnown && doubaoRecordingWindowIdentity(window)
}

func doubaoRecordingWindowIdentity(window windowlease.Window) bool {
	return recordingWindowIdentityRejection(window) == windowlease.CandidateRejectNone
}

func recordingWindowRejection(window windowlease.Window) windowlease.CandidateRejection {
	if reason := recordingWindowIdentityRejection(window); reason != windowlease.CandidateRejectNone {
		return reason
	}
	if !window.ChildrenKnown || len(window.ChildRoles) != 2 ||
		window.ChildRoles[0] != "AXStaticText" || window.ChildRoles[1] != "AXStaticText" {
		return windowlease.CandidateRejectChildren
	}
	return windowlease.CandidateRejectNone
}

func recordingWindowIdentityRejection(window windowlease.Window) windowlease.CandidateRejection {
	if window.Layer != 3 {
		return windowlease.CandidateRejectLayer
	}
	if window.Frame.Size != (windowlease.Size{Width: 118, Height: 32}) ||
		window.Position != window.Frame.Origin || window.Size != window.Frame.Size {
		return windowlease.CandidateRejectGeometry
	}
	if window.Role != "AXWindow" || window.Subrole != "AXSystemDialog" || window.AXMatchCount != 1 || window.Element == 0 {
		return windowlease.CandidateRejectIdentity
	}
	if !window.PositionSettable {
		return windowlease.CandidateRejectCapability
	}
	return windowlease.CandidateRejectNone
}
