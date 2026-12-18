//go:build mimac_direct_matrix

package textoutput

import "sync/atomic"

var matrixCounters [6]atomic.Int64

func matrixAXEvent(i, value int) {
	c := &matrixCounters[i]
	if i == axObservedDepth {
		for old := c.Load(); old < int64(value); old = c.Load() {
			if c.CompareAndSwap(old, int64(value)) {
				break
			}
		}
	} else {
		c.Add(int64(value))
	}
}

func ResetMatrixAXStats() {
	for i := range matrixCounters {
		matrixCounters[i].Store(0)
	}
}
func MatrixAXStats() (depth, batch, single, pid, timeout, hits int) {
	var v [6]int
	for i := range matrixCounters {
		v[i] = int(matrixCounters[i].Load())
	}
	return v[0], v[1], v[2], v[3], v[4], v[5]
}
