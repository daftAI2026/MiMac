package audiooutput

import (
	"errors"
	"slices"
	"testing"
)

// The model asserts the historical AudioQueue recovery invariant from
// b9a7f58: a submitted timeline can reset only after every accepted
// native buffer has returned and the native clock reports it exhausted.
// Each trace also checks that backpressure never admits a PCM prefix.
func FuzzSinkTimelineResetRequiresReturnedBuffers(f *testing.F) {
	f.Add([]byte{2, 2, 2, 2, 0, 2, 9, 1, 2, 3, 4, 0, 2})
	f.Add([]byte{0, 7, 2, 8, 2, 9, 1, 10, 2, 3, 11, 2, 12, 1, 2})
	f.Fuzz(func(t *testing.T, trace []byte) {
		if len(trace) > 128 {
			trace = trace[:128]
		}
		sink, queue := testSink(t)
		var outstanding [bufferCount]bool
		var nextSample int
		var accepted []int16
		for step, op := range trace {
			switch op % 5 {
			case 0: // The synthetic native clock now reports exhaustion.
				queue.timelineExhausted = true
				queue.timelineResetStops = op&0x80 != 0
			case 1: // Deliver one outstanding native return callback.
				slot := int(op>>3) % bufferCount
				if outstanding[slot] {
					queue.returned(slot)
					outstanding[slot] = false
				}
			default: // Write one, two or four complete 20 ms buffers.
				bufferFrames := 1
				if op%5 == 3 {
					bufferFrames = 2
				} else if op%5 == 4 {
					bufferFrames = bufferCount
				}
				pcm := make([]int16, sink.frames*bufferFrames)
				for i := range pcm {
					pcm[i] = int16(nextSample)
					nextSample++
				}
				busyCount := 0
				for _, busy := range outstanding {
					if busy {
						busyCount++
					}
				}
				shouldReset := sink.wrotePCM && busyCount == 0 && queue.timelineExhausted
				resetsBefore := queue.timelineResets
				queuePCMBefore, slotsBefore := len(queue.pcm), len(queue.slots)
				err := sink.TryWrite(pcm)
				if shouldReset && queue.timelineResets != resetsBefore+1 {
					t.Fatalf("step %d exhausted idle timeline reset count %d -> %d", step, resetsBefore, queue.timelineResets)
				}
				if !shouldReset && queue.timelineResets != resetsBefore {
					t.Fatalf("step %d reset with outstanding buffers=%d or live timeline", step, busyCount)
				}
				if err == nil {
					accepted = append(accepted, pcm...)
					for _, slot := range queue.slots[slotsBefore:] {
						if outstanding[slot] {
							t.Fatalf("step %d reused still-busy native slot %d", step, slot)
						}
						outstanding[slot] = true
					}
					for _, block := range queue.pcm[queuePCMBefore:] {
						if len(block) > sink.frames {
							t.Fatalf("step %d enqueued oversized buffer: %d frames", step, len(block))
						}
					}
				} else if !errors.Is(err, ErrBackpressure) {
					t.Fatalf("step %d write error = %v", step, err)
				} else if len(queue.pcm) != queuePCMBefore || len(queue.slots) != slotsBefore {
					t.Fatalf("step %d backpressure partially enqueued a block", step)
				}
			}
			if len(sink.free) != bufferCount-countOutstanding(outstanding) {
				t.Fatalf("step %d free slots=%d outstanding=%v", step, len(sink.free), outstanding)
			}
			for slot := range outstanding {
				if sink.busy[slot].Load() != outstanding[slot] {
					t.Fatalf("step %d slot %d busy=%t model=%t", step, slot, sink.busy[slot].Load(), outstanding[slot])
				}
			}
			var enqueued []int16
			// q.pcm records the accepted buffer copies in native enqueue order.
			for _, block := range queue.pcm {
				enqueued = append(enqueued, block...)
			}
			if !slices.Equal(enqueued, accepted) {
				t.Fatalf("step %d accepted PCM=%v, native queue PCM=%v", step, accepted, enqueued)
			}
		}
	})
}

func countOutstanding(slots [bufferCount]bool) int {
	count := 0
	for _, busy := range slots {
		if busy {
			count++
		}
	}
	return count
}
