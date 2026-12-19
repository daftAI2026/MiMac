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

// Scope the fault to one capture's private AX table. The refetched focus,
// all safety reads and the eventual write still go through the native APIs.
type matrixCapturePlan struct {
	depth      int
	transition func() bool
	fired      atomic.Bool
}

var matrixNextCapture atomic.Pointer[matrixCapturePlan]

func ArmMatrixCaptureFault(depth int, transition func() bool) func() bool {
	plan := &matrixCapturePlan{depth: depth, transition: transition}
	matrixNextCapture.Store(plan)
	return func() bool {
		matrixNextCapture.CompareAndSwap(plan, nil)
		return plan.fired.Load()
	}
}

func matrixCaptureFault(api *nativeAPI) {
	if matrixSelection.Load() != nil {
		setter, single := api.isAttributeSettable, api.copyAttributeValue
		api.isAttributeSettable = func(e, name uintptr, out *uint8) int32 {
			if api.stringEquals(name, "AXSelectedText") {
				return axErrorAttrUnsupported
			}
			return setter(e, name, out)
		}
		api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
			if api.stringEquals(name, "AXSelectedTextMarkerRange") {
				return axErrorAttrUnsupported
			}
			return single(e, name, out)
		}
	}
	plan := matrixNextCapture.Swap(nil)
	if plan == nil {
		return
	}
	single, batch := api.copyAttributeValue, api.copyMultiple
	api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
		if api.stringEquals(name, "AXEditableAncestor") {
			return axErrorAttrUnsupported
		}
		return single(e, name, out)
	}
	// The first protection walk reads one metadata batch per node.
	depth := 0
	api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
		depth++
		if depth == plan.depth && api.directCaptureCheck == nil {
			api.copyMultiple = batch
			if plan.transition != nil && !plan.transition() {
				return axErrorAPIDisabled
			}
			plan.fired.Store(true)
			return axErrorInvalidUIElement
		}
		return batch(e, names, options, out)
	}
}

// Model a concrete editor without a writable setter or marker operation.
// The selection, focus and all safety attributes stay native until the
// specified paste gate. The opposite gate always reads the real range.
type matrixSelectionPlan struct {
	afterBorrow bool
	reads       atomic.Int32
}

var matrixSelection atomic.Pointer[matrixSelectionPlan]

func ArmMatrixSelectionGap(afterBorrow bool) func() int32 {
	plan := &matrixSelectionPlan{afterBorrow: afterBorrow}
	matrixSelection.Store(plan)
	return func() int32 {
		matrixSelection.CompareAndSwap(plan, nil)
		return plan.reads.Load()
	}
}

func matrixPasteFault(api *nativeAPI) {
	plan := matrixSelection.Load()
	if plan == nil {
		return
	}
	single := api.copyAttributeValue
	api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
		if api.stringEquals(name, "AXSelectedTextRange") && (finalPasteTransaction.pending != nil) == plan.afterBorrow {
			plan.reads.Add(1)
			return axErrorNoValue
		}
		return single(e, name, out)
	}
}
