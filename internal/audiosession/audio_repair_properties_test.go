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
