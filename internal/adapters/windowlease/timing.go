// [INPUT] Window discovery timing and adapter-owned fixed rejection categories.
// [OUTPUT] Candidate counts, bounded rejection enums, and monotonic durations.
// [POS] Shared diagnostics for window and application visibility leases.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package windowlease

import (
	"context"
	"time"
)

type timingKey struct{}
type candidateClassifierKey struct{}

// CandidateRejection is a bounded diagnostic category for an inspected
// window. Values are safe to persist because they never contain AX data.
type CandidateRejection string

const (
	CandidateRejectNone       CandidateRejection = "none"
	CandidateRejectGeometry   CandidateRejection = "geometry"
	CandidateRejectLayer      CandidateRejection = "layer"
	CandidateRejectChildren   CandidateRejection = "children"
	CandidateRejectIdentity   CandidateRejection = "identity"
	CandidateRejectCapability CandidateRejection = "capability"
	CandidateRejectVisibility CandidateRejection = "visibility"
	CandidateRejectAmbiguous  CandidateRejection = "ambiguous"
	CandidateRejectOther      CandidateRejection = "other"
)

type CandidateClassifier func(Window) CandidateRejection

// Timing describes the winning discovery sample and first write. Offsets
// are microseconds from the worker's monotonic start. A queued AX callback
// may predate start. NoticeToSetUS is -1 when no timestamped notice won.
// Read these fields on the session worker after discovery and maintenance.
type Timing struct {
	start                             time.Time
	notice                            time.Time
	DetectUS, GuardUS                 int64
	NoticeUS, NoticeToSetUS           int64
	ClassifyBeginUS, ClassifyDoneUS   int64
	FocusBeginUS, FocusDoneUS         int64
	SetBeginUS, SetDoneUS, ReadbackUS int64
	CleanupUS                         int64
	VerifiedAfterShow                 bool
	Action                            string
	CandidateCount                    int
	candidateIDs                      map[uint32]struct{}
	rejections                        map[CandidateRejection]struct{}
}

func WithTiming(ctx context.Context, start time.Time) (context.Context, *Timing) {
	timing := &Timing{start: start}
	timing.reset()
	return context.WithValue(ctx, timingKey{}, timing), timing
}

// WithCandidateClassifier adds an adapter-owned fixed rejection category to
// discovery timing. It is called only for candidates rejected by the adapter
// predicate. Missing classifiers and unknown results are reported as other.
func WithCandidateClassifier(ctx context.Context, classifier CandidateClassifier) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if classifier == nil {
		return ctx
	}
	return context.WithValue(ctx, candidateClassifierKey{}, classifier)
}

func (t *Timing) reset() {
	*t = Timing{start: t.start}
	t.resetStage()
	t.candidateIDs = make(map[uint32]struct{})
	t.rejections = make(map[CandidateRejection]struct{})
}

func (t *Timing) resetStage() {
	if t == nil {
		return
	}
	start := t.start
	*t = Timing{start: start, CandidateCount: t.CandidateCount, candidateIDs: t.candidateIDs, rejections: t.rejections,
		DetectUS: -1, GuardUS: -1, NoticeUS: -1, NoticeToSetUS: -1,
		ClassifyBeginUS: -1, ClassifyDoneUS: -1, FocusBeginUS: -1, FocusDoneUS: -1,
		SetBeginUS: -1, SetDoneUS: -1, ReadbackUS: -1, CleanupUS: -1, Action: "none"}
}

func (t *Timing) observeCandidate(id uint32) {
	if t == nil || id == 0 {
		return
	}
	if t.candidateIDs == nil {
		t.candidateIDs = make(map[uint32]struct{})
	}
	if _, exists := t.candidateIDs[id]; exists {
		return
	}
	t.candidateIDs[id] = struct{}{}
	t.CandidateCount = len(t.candidateIDs)
}

func (t *Timing) reject(reason CandidateRejection) {
	if t == nil {
		return
	}
	switch reason {
	case CandidateRejectGeometry, CandidateRejectLayer, CandidateRejectChildren, CandidateRejectIdentity,
		CandidateRejectCapability, CandidateRejectVisibility, CandidateRejectAmbiguous:
	case CandidateRejectNone, CandidateRejectOther:
		reason = CandidateRejectOther
	default:
		reason = CandidateRejectOther
	}
	if t.rejections == nil {
		t.rejections = make(map[CandidateRejection]struct{})
	}
	t.rejections[reason] = struct{}{}
}

// Rejected reports whether a fixed rejection category occurred during this
// discovery. The category set may contain more than one value across retries.
func (t *Timing) Rejected(reason CandidateRejection) bool {
	if t == nil {
		return false
	}
	_, ok := t.rejections[reason]
	return ok
}

// A rejected notice must not be attributed to a later polling win. Keep
// the first write even if the application immediately shows itself again.
func (t *Timing) classify(begin, notice time.Time) {
	if t == nil || t.SetBeginUS != -1 {
		return
	}
	t.resetStage()
	t.ClassifyBeginUS = begin.Sub(t.start).Microseconds()
	if !notice.IsZero() {
		t.notice = notice
		t.NoticeUS = notice.Sub(t.start).Microseconds()
	}
}

func (t *Timing) classified(action string) {
	if t == nil || t.SetBeginUS != -1 {
		return
	}
	t.Action = action
	t.ClassifyDoneUS = time.Since(t.start).Microseconds()
	if t.notice.IsZero() {
		t.DetectUS = t.ClassifyDoneUS
	} else {
		t.DetectUS = t.NoticeUS
	}
	t.GuardUS = t.ClassifyDoneUS
}

func (t *Timing) beginFocus() {
	if t != nil && t.SetBeginUS == -1 {
		t.FocusBeginUS = time.Since(t.start).Microseconds()
	}
}

func (t *Timing) endFocus() {
	if t != nil && t.SetBeginUS == -1 {
		t.FocusDoneUS = time.Since(t.start).Microseconds()
	}
}

func (t *Timing) beginSet() {
	if t == nil || t.SetBeginUS != -1 {
		return
	}
	now := time.Now()
	t.SetBeginUS = now.Sub(t.start).Microseconds()
	if !t.notice.IsZero() {
		t.NoticeToSetUS = now.Sub(t.notice).Microseconds()
	}
}

func (t *Timing) endSet() {
	if t != nil && t.SetDoneUS == -1 {
		t.SetDoneUS = time.Since(t.start).Microseconds()
	}
}

func (t *Timing) readback() {
	if t != nil && t.ReadbackUS == -1 {
		t.ReadbackUS = time.Since(t.start).Microseconds()
	}
}

func (t *Timing) Finish() {
	t.CleanupUS = time.Since(t.start).Microseconds()
}

func timingFromContext(ctx context.Context) *Timing {
	timing, _ := ctx.Value(timingKey{}).(*Timing)
	return timing
}

func candidateClassifierFromContext(ctx context.Context) CandidateClassifier {
	if ctx == nil {
		return nil
	}
	classifier, _ := ctx.Value(candidateClassifierKey{}).(CandidateClassifier)
	return classifier
}

func observeWindowCandidate(ctx context.Context, id uint32) {
	timingFromContext(ctx).observeCandidate(id)
}

func rejectWindowCandidate(ctx context.Context, window Window, reason CandidateRejection) {
	if reason == CandidateRejectOther {
		if classifier := candidateClassifierFromContext(ctx); classifier != nil {
			reason = classifier(window)
		}
	}
	timingFromContext(ctx).reject(reason)
}
