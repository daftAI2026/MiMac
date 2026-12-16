package audiosession

import (
	"context"
	"testing"
	"time"
)

// Exhaust bounded source-block traces. A nonempty read permanently proves
// that the source produced PCM, even across no-sample reads or when level
// cleanup clears the latest InputLevel.
func TestSourcePCMReadReceiptMonotonicBoundedModel(t *testing.T) {
	blocks := [][]int16{[]int16{0}, []int16{-32768, 32767}}
	const depth = 6
	traceCount := 1
	for range depth {
		traceCount *= 4 // no read, silence, signal, clear level
	}
	for trace := 0; trace < traceCount; trace++ {
		runtime := &Runtime{}
		resource := &resource{ctx: context.Background()}
		runtime.active = resource
		remaining := trace
		seenPCM := false
		wantLevelSamples := 0
		for step := 0; step < depth; step++ {
			action := remaining % 4
			remaining /= 4
			switch action {
			case 1, 2:
				block := blocks[action-1]
				runtime.recordInputLevel(resource, block, time.Time{})
				seenPCM = true
				wantLevelSamples = len(block)
			case 3:
				runtime.clearInputLevel(resource)
				wantLevelSamples = 0
			}

			runtime.mu.Lock()
			got := resource.sourcePCMRead
			gotLevelSamples := resource.inputLevel.Samples
			runtime.mu.Unlock()
			if got != seenPCM {
				t.Fatalf("trace=%d step=%d sourcePCMRead=%t want=%t", trace, step, got, seenPCM)
			}
			if gotLevelSamples != wantLevelSamples {
				t.Fatalf("trace=%d step=%d latest level samples=%d want=%d", trace, step, gotLevelSamples, wantLevelSamples)
			}
		}
	}
}
