package wetype

import (
	"context"
	"time"

	"mimac.local/mimac/internal/adapters/windowlease"
)

const (
	visibilityObserveLimit = 800 * time.Millisecond
	visibilityPollInterval = 20 * time.Millisecond
)

// RecordingBarVisibilityBaseline is the opt-in WeType app-visibility path.
// It is separate from the existing AXPosition lease so default behavior is
// unchanged until the host explicitly selects this adapter.
type RecordingBarVisibilityBaseline struct{ inner *windowlease.HiddenBaseline }

type RecordingBarVisibilitySuppression struct{ *windowlease.HiddenLease }

// CaptureRecordingBarVisibilityBaseline binds the opt-in lease to the exact
// running WeType process and requires an initially visible, empty UI baseline.
func CaptureRecordingBarVisibilityBaseline(pid int32, expectedExecutable string) *RecordingBarVisibilityBaseline {
	return captureRecordingBarVisibilityBaselineNative(pid, expectedExecutable)
}

// PrepareObservation arms the exact WeType app observer before the caller
// posts its shortcut, so a queued AXWindowCreated event can still see prepaint.
func (b *RecordingBarVisibilityBaseline) PrepareObservation() error {
	if b == nil || b.inner == nil {
		return windowlease.ErrVisibilityUnavailable
	}
	return b.inner.PrepareObservation()
}

func (b *RecordingBarVisibilityBaseline) CloseObservation() {
	if b != nil && b.inner != nil {
		b.inner.CloseObservation()
	}
}

func (b *RecordingBarVisibilityBaseline) Suppress(ctx context.Context) (*RecordingBarVisibilitySuppression, PresentationOutcome, error) {
	if b == nil || b.inner == nil {
		return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
	}
	lease, outcome, err := b.inner.SuppressWithWindowCreatedPrepaint(ctx, wechatRecordingWindow, wechatPrepaintRecordingWindow, visibilityObserveLimit, visibilityPollInterval)
	if lease == nil {
		return nil, outcome, err
	}
	return &RecordingBarVisibilitySuppression{HiddenLease: lease}, outcome, err
}

// WeType expands its recording panel in place when the editor receives a
// click. The normal candidate panel has a separate identity and layout.
func (s *RecordingBarVisibilitySuppression) Maintain(ctx context.Context, end <-chan struct{}) error {
	return s.HiddenLease.MaintainRecorder(ctx, end, sameRecordingPanelLayout)
}

func sameRecordingPanelLayout(original windowlease.Rect, current windowlease.Window) bool {
	if !wechatRecordingWindowIdentity(current) || original.Size != (windowlease.Size{Width: 200, Height: 130}) ||
		!finiteWindowGeometry(current) || current.Size.Width < original.Size.Width || current.Size.Height < original.Size.Height || current.Frame.Size != current.Size || current.Position != current.Frame.Origin {
		return false
	}
	return current.Frame.Origin.X+current.Size.Width/2 == original.Origin.X+original.Size.Width/2 &&
		current.Frame.Origin.Y+current.Size.Height == original.Origin.Y+original.Size.Height
}
