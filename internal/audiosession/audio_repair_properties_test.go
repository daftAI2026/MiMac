package audiosession

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A pre-gate source read is already a source PCM fact even though no input
// level was published. Every failure receipt must derive that fact from the
// same counter snapshot it exposes to the caller.
func TestFailureCompletionSourcePCMReadMatchesReceiptBoundedModel(t *testing.T) {
	for samples := uint64(0); samples < 64; samples++ {
		s := &resource{cause: errors.New("receiver preparation failed")}
		s.sourceSamples.Store(samples)
		r := &Runtime{}

		completion, claimed := r.claimFailureLocked(s)
		if !claimed {
			t.Fatalf("samples=%d: failure was not claimed", samples)
		}
		if completion.PCMReceipt.SourceSamples != samples {
			t.Fatalf("samples=%d: receipt captured %d", samples, completion.PCMReceipt.SourceSamples)
		}
		if got, want := completion.SourcePCMRead, completion.PCMReceipt.SourceSamples > 0; got != want {
			t.Fatalf("samples=%d: SourcePCMRead=%t, receipt says %t", samples, got, want)
		}
		if s.inputLevel.Samples != 0 {
			t.Fatalf("samples=%d: pre-gate model unexpectedly published input level", samples)
		}
	}
}

// Enumerate every six-step prefix over no read, pre-gate read, consumed
// block and meter reset. A terminal receipt must survive any meter history.
func TestSourcePCMReadReceiptMonotonicBoundedModel(t *testing.T) {
	for trace := 0; trace < 1<<12; trace++ {
		s := &resource{ctx: context.Background(), cause: errors.New("fixture")}
		r := &Runtime{active: s}
		var samples uint64
		meter := 0
		for step := 0; step < 6; step++ {
			switch (trace >> (2 * step)) & 3 {
			case 1:
				s.sourceSamples.Add(1)
				samples++
			case 2:
				samples += 2
				s.sourceSamples.Add(2)
				r.recordInputLevel(s, []int16{-32768, 32767}, time.Time{})
				meter = 2
			case 3:
				r.clearInputLevel(s)
				meter = 0
			}
			if s.inputLevel.Samples != meter || pcmReceiptLocked(s, true).SourceSamples != samples {
				t.Fatalf("trace=%d step=%d meter or count changed", trace, step)
			}
		}
		c, ok := r.claimFailureLocked(s)
		if !ok || c.SourcePCMRead != (samples != 0) || c.PCMReceipt.SourceSamples != samples {
			t.Fatalf("trace=%d receipt=%+v", trace, c.PCMReceipt)
		}
		if _, again := r.claimFailureLocked(s); again {
			t.Fatal("terminal receipt was claimed twice")
		}
	}
}

// Every six-step sequence of source, sink, stop, EOF and receiver loss.
// Compare both terminal paths to the cumulative independent receipt.
func TestPCMReceiptTransferAndStopFactsExhaustiveModel(t *testing.T) {
	for trace := range 15625 { // 5^6
		s := &resource{ctx: t.Context(), pcmRate: 16000}
		want := PCMReceipt{SampleRate: 16000, Cutoff: true}
		steps := trace
		for step := range 6 {
			switch steps % 5 {
			case 0:
				s.sourceSamples.Add(1)
				want.SourceSamples++
			case 1:
				if want.SinkSamples < want.SourceSamples {
					s.sinkSamples.Add(1)
					want.SinkSamples++
				}
			case 2:
				s.stopStarted, want.SourceStopRequested = true, true
			case 3:
				s.sourceEOF, want.SourceEOF = true, true
			case 4:
				s.receiverStopState.Store(receiverStoppedWhileHeld)
				want.ReceiverStoppedEarly = true
			}
			steps /= 5
			if got := pcmReceiptLocked(s, true); got != want {
				t.Fatalf("trace=%d step=%d got=%+v want=%+v", trace, step, got, want)
			}
		}
		r := &Runtime{ctx: t.Context(), completions: make(chan Completion, 1)}
		s.cause = errors.New("terminal failure")
		failed, claimed := r.claimFailureLocked(s)
		if !claimed || failed.PCMReceipt != want || failed.SourcePCMRead != (want.SourceSamples > 0) {
			t.Fatalf("failure trace=%d: %+v", trace, failed)
		}
		if _, duplicate := r.claimFailureLocked(s); duplicate {
			t.Fatalf("claimed failure twice: %d", trace)
		}
		if want.SourceStopRequested && want.SourceEOF && !want.ReceiverStoppedEarly {
			d := &resource{ctx: t.Context(), pcmRate: 16000, stopStarted: true, sourceEOF: true}
			d.sourceSamples.Store(want.SourceSamples)
			d.sinkSamples.Store(want.SinkSamples)
			want.Cutoff = false
			if !r.claimDrain(d, t.Context(), Completion{}) || !d.terminalSent || len(r.completions) != 1 {
				t.Fatalf("missing drain: %d", trace)
			}
			if got := <-r.completions; !got.SourceFinished || got.PCMReceipt != want || got.SourcePCMRead != (want.SourceSamples > 0) {
				t.Fatalf("drain trace=%d: %+v", trace, got)
			}
		}
	}
}

// A failed Close retains only that resource for the next attempt.
func TestRuntimeCleanupOwnerRetryBudgetExhaustiveModel(t *testing.T) {
	for a := range 4 {
		for b := range 4 {
			src, sink := &cleanupBudget{failures: a}, &cleanupBudget{failures: b}
			s := &resource{resources: Resources{Source: src, Sink: sink}, done: make(chan struct{})}
			r := &Runtime{ctx: t.Context(), active: s, completions: make(chan Completion, 1)}
			for attempt := 0; attempt <= max(a, b); attempt++ {
				if attempt == 0 {
					r.cleanup(s)
				} else {
					r.mu.Lock()
					r.retryCleanupLocked(s)
					done := s.done
					r.mu.Unlock()
					select {
					case <-done:
					case <-time.After(audioSessionTestTimeout):
						t.Fatalf("cleanup timeout %d/%d attempt %d", a, b, attempt)
					}
				}
				failed := attempt < max(a, b)
				if (r.active == s) != failed || (s.cleanupErr != nil) != failed ||
					(s.resources.Source != nil) != (attempt < a) || (s.resources.Sink != nil) != (attempt < b) ||
					src.calls != min(attempt, a)+1 || sink.calls != min(attempt, b)+1 {
					t.Fatalf("ownership %d/%d attempt %d counts=%d/%d err=%v", a, b, attempt, src.calls, sink.calls, s.cleanupErr)
				}
				// cleanup closes done before it publishes an error.
				if failed {
					select {
					case got := <-r.completions:
						if !got.CleanupFailed || got.Err == nil {
							t.Fatalf("cleanup receipt: %+v", got)
						}
					case <-time.After(audioSessionTestTimeout):
						t.Fatalf("missing failure %d/%d attempt %d", a, b, attempt)
					}
				} else if len(r.completions) != 0 {
					t.Fatal("stale failure after successful cleanup")
				}
			}
		}
	}
}

type cleanupBudget struct{ calls, failures int }

func (*cleanupBudget) Read(context.Context, []int16) (int, error) { panic("cleanup must not read") }
func (*cleanupBudget) Stop(context.Context) error                 { return nil }
func (*cleanupBudget) TryWrite([]int16) error                     { panic("cleanup must not write") }
func (*cleanupBudget) Drain(context.Context) error                { return nil }
func (b *cleanupBudget) Close() error {
	b.calls++
	if b.calls <= b.failures {
		return errors.New("fixture close failed")
	}
	return nil
}
