// [INPUT] Explicit language evidence, absolute caller budget and optional warm adapter.
// [OUTPUT] One reviewed candidate or a byte-exact rollback.
// [POS] English-only bounded invocation, without loading or delivery.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"context"
	"errors"
	"regexp"
	"time"
)

// Deletion marks one filler word in the supplied text, in half-open byte offsets.
// The renderer alone decides which separator to remove.
type Deletion struct{ Start, End int }

// TaggerPlugin is a trusted local adapter. IsWarm must be a nonblocking snapshot.
// Tag must respect cancellation, return owned labels and never queue or publish.
// An empty label list means KEEP. The adapter owns resource leases and teardown.
type TaggerPlugin interface {
	IsWarm() bool
	Tag(ctx context.Context, text string) ([]Deletion, error)
}

// Forward deadlines and cancellation without exposing caller-owned values.
type budgetContext struct{ context.Context }

func (budgetContext) Value(any) any { return nil }

var (
	english = regexp.MustCompile(`^[eE][nN](?:-[a-zA-Z]{2})?$`)
	cjk     = regexp.MustCompile(`[\p{Han}\p{Hangul}\p{Hiragana}\p{Katakana}\p{Bopomofo}\x{3000}-\x{303F}\x{FF00}-\x{FFEF}]`)
)

const taggerBudget = 25 * time.Millisecond

// ProcessWithPlugin uses one deadline for rules and the optional English tagger.
// Failure of a requested, applicable plugin rolls the entire utterance back.
func ProcessWithPlugin(ctx context.Context, r Request, p TaggerPlugin) (out Result) {
	if !r.Policy.EnglishTagger || !r.eligible() || !english.MatchString(r.Language) || cjk.MatchString(r.RawText) {
		return Process(r)
	}
	ctx, cancel := context.WithTimeout(ctx, taggerBudget)
	defer cancel()
	defer func() {
		if recover() != nil {
			out = r.raw(StatusErrorFallback, "plugin_panic")
		}
		deadline, _ := ctx.Deadline()
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			out = r.raw(StatusTimeoutFallback, "budget")
		}
	}()
	if ctx.Err() != nil {
		return r.raw(StatusTimeoutFallback, "budget")
	}
	if p == nil || !p.IsWarm() {
		return r.raw(StatusBypassed, "not_ready")
	}
	out = Process(r)
	if out.Status == StatusVetoFallback || cjk.MatchString(out.Text) {
		return out
	}
	if ctx.Err() != nil {
		return r.raw(StatusTimeoutFallback, "budget")
	}

	// A late or noncooperative adapter cannot block the caller or touch its result.
	type reply struct {
		labels []Deletion
		err    error
	}
	done := make(chan reply, 1)
	go func(text string) {
		var result reply
		defer func() {
			if recover() != nil {
				result.err = errors.New("plugin panic")
			}
			done <- result
		}()
		if ctx.Err() == nil {
			result.labels, result.err = p.Tag(budgetContext{ctx}, text)
		}
	}(out.Text)

	select {
	case <-ctx.Done():
		return r.raw(StatusTimeoutFallback, "budget")
	case res := <-done:
		if errors.Is(res.err, context.DeadlineExceeded) || errors.Is(res.err, context.Canceled) {
			return r.raw(StatusTimeoutFallback, "budget")
		}
		if res.err != nil {
			return r.raw(StatusErrorFallback, "plugin_error")
		}
		if len(res.labels) == 0 {
			if !out.Changed {
				out.Status = StatusUnchanged
			}
			return out
		}
		candidate, ok := render(out.Text, res.labels)
		if !ok || !safeDeletion(r, out, candidate) {
			return r.raw(StatusVetoFallback, "unsafe_deletion")
		}
		out.Text = candidate
		out.Changed = true
		out.Status = StatusCleaned
		out.AppliedSteps = append(out.AppliedSteps, "tagger")
		return out
	}
}
