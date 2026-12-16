package windowlease

import (
	"context"
	"time"
)

type timingKey struct{}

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
}

func WithTiming(ctx context.Context, start time.Time) (context.Context, *Timing) {
	timing := &Timing{start: start}
	timing.reset()
	return context.WithValue(ctx, timingKey{}, timing), timing
}

func (t *Timing) reset() {
	*t = Timing{start: t.start, DetectUS: -1, GuardUS: -1, NoticeUS: -1, NoticeToSetUS: -1,
		ClassifyBeginUS: -1, ClassifyDoneUS: -1, FocusBeginUS: -1, FocusDoneUS: -1,
		SetBeginUS: -1, SetDoneUS: -1, ReadbackUS: -1, CleanupUS: -1, Action: "none"}
}

// A rejected notice must not be attributed to a later polling win. Keep
// the first write even if the application immediately shows itself again.
func (t *Timing) classify(begin, notice time.Time) {
	if t == nil || t.SetBeginUS != -1 {
		return
	}
	t.reset()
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
