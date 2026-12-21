// [INPUT] Empty visibility baseline and fixed candidate classification.
// [OUTPUT] App-hidden or parked lease with per-discovery diagnostics.
// [POS] Adapter selection between app visibility and exact-window handling.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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

// RecordingBarVisibilityBaseline starts from a verified empty, visible app.
// The first recorder layout determines whether to hide or park it.
type RecordingBarVisibilityBaseline struct{ inner *windowlease.HiddenBaseline }

type RecordingBarVisibilitySuppression struct{ *windowlease.HiddenLease }

// RecordingBarPromptBaseline holds a focus-protected, per-window baseline
// for the distinct recorder window shown by the voice prompt.
type RecordingBarPromptBaseline struct {
	window *RecordingBarBaseline
}

type RecordingBarPromptSuppression interface {
	Maintain(context.Context, <-chan struct{}) error
	RestoreAfterDismissal(context.Context) error
	Restore(context.Context) error
}

// CaptureRecordingBarPromptBaseline binds prompt suppression to an exactly
// classified recorder window created or shown for this session. It leaves
// app-wide AXHidden state alone.
func CaptureRecordingBarPromptBaseline(pid int32, expectedExecutable string) *RecordingBarPromptBaseline {
	return captureRecordingBarPromptBaselineNative(pid, expectedExecutable)
}

func captureRecordingBarPromptBaselineWithProbe(pid int32, checkIdentity func() error, probe windowlease.Probe) (*RecordingBarPromptBaseline, error) {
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
	if b.window != nil {
		return b.window.PrepareObservation()
	}
	return windowlease.ErrVisibilityUnavailable
}

func (b *RecordingBarPromptBaseline) CloseObservation() {
	if b == nil {
		return
	}
	if b.window != nil {
		b.window.CloseObservation()
	}
}

func (b *RecordingBarPromptBaseline) Suppress(ctx context.Context) (RecordingBarPromptSuppression, PresentationOutcome, error) {
	if b == nil || b.window == nil {
		return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
	}
	lease, outcome, err := b.window.suppressWithPrepaint(ctx)
	if lease == nil {
		return nil, outcome, err
	}
	return lease, outcome, err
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

func (b *RecordingBarVisibilityBaseline) Suppress(ctx context.Context) (RecordingBarPromptSuppression, PresentationOutcome, error) {
	if b == nil || b.inner == nil {
		return nil, windowlease.OutcomeUnavailable, ErrPresentationUnavailable
	}
	ctx = windowlease.WithCandidateClassifier(ctx, promptWindowRejection)
	hidden, parked, outcome, err := b.inner.SuppressWithWindowCreatedPrepaintOrPark(ctx, wechatRecordingWindow, wechatPrepaintRecordingWindow, func(window windowlease.Window) bool {
		return window.Frame.Size != compactRecordingSize && wechatPromptLayout(window)
	}, visibilityObserveLimit, visibilityPollInterval)
	if parked != nil {
		return &RecordingBarSuppression{Lease: parked}, outcome, err
	}
	if hidden != nil {
		return &RecordingBarVisibilitySuppression{HiddenLease: hidden}, outcome, err
	}
	return nil, outcome, err
}

// WeType expands its recording panel in place when the editor receives a
// click. The normal candidate panel has a separate identity and layout.
func (s *RecordingBarVisibilitySuppression) Maintain(ctx context.Context, end <-chan struct{}) error {
	return s.HiddenLease.MaintainRecorder(ctx, end, sameRecordingPanelLayout)
}

func sameRecordingPanelLayout(original windowlease.Rect, current windowlease.Window) bool {
	if !wechatRecordingWindowIdentity(current) || original.Size != compactRecordingSize ||
		(!knownRecordingSize(current.Size) && current.Size != completionRecordingSize) ||
		current.Frame.Size != current.Size || current.Position != current.Frame.Origin {
		return false
	}
	if current.Position.Y+current.Size.Height != original.Origin.Y+original.Size.Height {
		return false
	}
	center, previous := current.Position.X+current.Size.Width/2, original.Origin.X+original.Size.Width/2
	return center == previous || (current.Size == completionRecordingSize && recordingCenterMatches(center, previous))
}
