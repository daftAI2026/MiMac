package wetype

import (
	"context"
	"errors"
	"time"

	"mimac.local/mimac/internal/adapters/windowlease"
)

const (
	visibilityObserveLimit = 800 * time.Millisecond
	visibilityPollInterval = 20 * time.Millisecond
)

// RecordingBarVisibilityBaseline is the existing app-wide AXHidden path.
// The prompt adapter selects it only from a verified empty, visible baseline.
type RecordingBarVisibilityBaseline struct{ inner *windowlease.HiddenBaseline }

type RecordingBarVisibilitySuppression struct{ *windowlease.HiddenLease }

// RecordingBarPromptBaseline prefers the established app-wide lease from an
// empty visible baseline. If an older recorder window is still present, it
// may instead hold a focus-protected per-window baseline for a distinct new
// recorder window.
type RecordingBarPromptBaseline struct {
	visibility *RecordingBarVisibilityBaseline
	window     *RecordingBarBaseline
}

type RecordingBarPromptSuppression interface {
	Maintain(context.Context, <-chan struct{}) error
	RestoreAfterDismissal(context.Context) error
	Restore(context.Context) error
}

// CaptureRecordingBarPromptBaseline keeps the normal empty-app AXHidden path
// and enables per-window observation only for a visibility conflict. The
// fallback never changes AXHidden and requires exact process/window identity.
func CaptureRecordingBarPromptBaseline(pid int32, expectedExecutable string) *RecordingBarPromptBaseline {
	return captureRecordingBarPromptBaselineNative(pid, expectedExecutable)
}

func captureRecordingBarPromptBaselineWithProbe(pid int32, checkIdentity func() error, probe windowlease.Probe) (*RecordingBarPromptBaseline, error) {
	baseline, err := windowlease.CaptureHiddenBaseline(pid, checkIdentity, probe)
	if err == nil {
		return &RecordingBarPromptBaseline{visibility: &RecordingBarVisibilityBaseline{inner: baseline}}, nil
	}
	if !errors.Is(err, windowlease.ErrVisibilityConflict) {
		return nil, err
	}
	windowBaseline, err := windowlease.CaptureFocusProtectedBaseline(pid, checkIdentity, probe)
	if err != nil {
		return nil, err
	}
	return &RecordingBarPromptBaseline{window: &RecordingBarBaseline{inner: windowBaseline}}, nil
}

func (b *RecordingBarPromptBaseline) PrepareObservation() error {
	if b == nil {
		return windowlease.ErrVisibilityUnavailable
	}
	if b.visibility != nil {
		return b.visibility.PrepareObservation()
	}
	if b.window != nil {
		return b.window.PrepareObservation()
	}
	return windowlease.ErrVisibilityUnavailable
}

func (b *RecordingBarPromptBaseline) CloseObservation() {
	if b == nil {
		return
	}
	if b.visibility != nil {
		b.visibility.CloseObservation()
	}
	if b.window != nil {
		b.window.CloseObservation()
	}
}

func (b *RecordingBarPromptBaseline) Suppress(ctx context.Context) (RecordingBarPromptSuppression, PresentationOutcome, error) {
	if b == nil {
		return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
	}
	if b.visibility != nil {
		return b.visibility.Suppress(ctx)
	}
	if b.window != nil {
		return b.window.suppressWithPrepaint(ctx)
	}
	return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
}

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
