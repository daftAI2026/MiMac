package audiosession

import (
	"errors"
	"slices"
	"testing"
)

// This bounded state-space check exhausts every 8-operation trace over a
// three-sample ring. It checks FIFO contents, count/head bounds, and that a
// rejected append leaves the prior state intact. The tiny ring forces wrap
// and full/empty transitions frequently.
func TestPCMStageBoundedFIFOModel(t *testing.T) {
	const capacity, depth = 3, 8
	var explore func(*pcmStage, []int16, int)
	explore = func(stage *pcmStage, model []int16, step int) {
		checkPCMStageModel(t, stage, model)
		if step == depth {
			return
		}
		for action := 0; action < 4; action++ {
			next := clonePCMStage(stage)
			nextModel := append([]int16(nil), model...)
			switch action {
			case 0, 1:
				samples := []int16{int16(step*3 + 1)}
				if action == 1 {
					samples = append(samples, int16(step*3+2))
				}
				err := next.append(samples)
				if len(nextModel)+len(samples) > capacity {
					if !errors.Is(err, errPCMStageFull) {
						t.Fatalf("step %d append %v error=%v, want full", step, samples, err)
					}
				} else {
					if err != nil {
						t.Fatalf("step %d append %v: %v", step, samples, err)
					}
					nextModel = append(nextModel, samples...)
				}
			case 2, 3:
				dst := make([]int16, action-1)
				next.mu.Lock()
				n := next.popLocked(dst)
				next.mu.Unlock()
				wantN := min(len(dst), len(nextModel))
				if n != wantN || !slices.Equal(dst[:n], nextModel[:wantN]) {
					t.Fatalf("step %d pop got=%v n=%d want=%v", step, dst[:n], n, nextModel[:wantN])
				}
				nextModel = append([]int16(nil), nextModel[wantN:]...)
			}
			explore(next, nextModel, step+1)
		}
	}
	initial := &pcmStage{capacity: capacity, initialCapacity: 1, dataReady: make(chan struct{}, 1), spaceAvailable: make(chan struct{}, 1)}
	explore(initial, nil, 0)
}

func clonePCMStage(source *pcmStage) *pcmStage {
	return &pcmStage{
		capacity:        source.capacity,
		initialCapacity: source.initialCapacity,
		samples:         append([]int16(nil), source.samples...),
		head:            source.head,
		count:           source.count,
		dataReady:       make(chan struct{}, 1),
		spaceAvailable:  make(chan struct{}, 1),
	}
}

func checkPCMStageModel(t *testing.T, stage *pcmStage, model []int16) {
	t.Helper()
	if stage.capacity <= 0 || stage.count < 0 || stage.count > stage.capacity || stage.head < 0 ||
		len(stage.samples) > stage.capacity || stage.count > len(stage.samples) ||
		(len(stage.samples) == 0 && stage.head != 0) || (len(stage.samples) > 0 && stage.head >= len(stage.samples)) {
		t.Fatalf("invalid ring bounds: head=%d count=%d backing=%d capacity=%d", stage.head, stage.count, len(stage.samples), stage.capacity)
	}
	var logical []int16
	if stage.count > 0 {
		logical = make([]int16, stage.count)
		first := min(stage.count, len(stage.samples)-stage.head)
		copy(logical, stage.samples[stage.head:stage.head+first])
		copy(logical[first:], stage.samples[:stage.count-first])
	}
	if !slices.Equal(logical, model) {
		t.Fatalf("ring head=%d count=%d holds %v; model=%v", stage.head, stage.count, logical, model)
	}
}
