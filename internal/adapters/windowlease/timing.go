package windowlease

import (
	"context"
	"time"
)

type timingKey struct{}

// Timing records the initial park on the session worker's monotonic clock.
// Missing phases use -1. The caller reads it after discovery and maintenance.
type Timing struct {
	start                             time.Time
	DetectUS, GuardUS                 int64
	SetBeginUS, SetDoneUS, ReadbackUS int64
	CleanupUS                         int64
}

func WithTiming(ctx context.Context, start time.Time) (context.Context, *Timing) {
	timing := &Timing{
		start: start, DetectUS: -1, GuardUS: -1, SetBeginUS: -1,
		SetDoneUS: -1, ReadbackUS: -1, CleanupUS: -1,
	}
	return context.WithValue(ctx, timingKey{}, timing), timing
}

func (t *Timing) Finish() {
	t.CleanupUS = time.Since(t.start).Microseconds()
}

func timingFromContext(ctx context.Context) *Timing {
	timing, _ := ctx.Value(timingKey{}).(*Timing)
	return timing
}
