//go:build mimac_direct_matrix

// [INPUT] Tagged host matrix fault plans.
// [OUTPUT] Bounded AX counters and isolated capture and paste faults.
// [POS] Test-only direct delivery instrumentation.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"sync/atomic"
	"unsafe"
)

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

func maskMatrixBatchSlots(api *nativeAPI, names uintptr, out *uintptr, mask func(name uintptr) (int32, bool)) {
	if out == nil || *out == 0 || api.cfGetTypeID(*out) != api.cfArrayGetTypeID() {
		return
	}
	count := api.cfArrayGetCount(names)
	if api.cfArrayGetCount(*out) != count {
		return
	}
	var replaced uintptr
	for i := int64(0); i < count; i++ {
		errCode, ok := mask(api.cfArrayGetValueAtIndex(names, i))
		if !ok {
			if replaced != 0 {
				api.cfArrayAppendValue(replaced, api.cfArrayGetValueAtIndex(*out, i))
			}
			continue
		}
		if replaced == 0 {
			replaced = api.cfArrayCreateMutable(0, count, api.arrayCallbacks)
			if replaced == 0 {
				return
			}
			for j := int64(0); j < i; j++ {
				api.cfArrayAppendValue(replaced, api.cfArrayGetValueAtIndex(*out, j))
			}
		}
		v := api.axValueCreate(5, unsafe.Pointer(&errCode))
		api.cfArrayAppendValue(replaced, v)
		api.cfRelease(v)
	}
	if replaced != 0 {
		api.cfRelease(*out)
		*out = replaced
	}
}

func matrixCaptureFault(api *nativeAPI) {
	if gap := matrixSelection.Load(); gap != nil {
		setter, single, batch := api.isAttributeSettable, api.copyAttributeValue, api.copyMultiple
		api.isAttributeSettable = func(e, name uintptr, out *uint8) int32 {
			if api.stringEquals(name, "AXSelectedText") {
				return axErrorAttrUnsupported
			}
			return setter(e, name, out)
		}
		api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
			if gap.adopt && api.stringEquals(name, "AXSelectedTextRange") && gap.captureReads.Add(1) == 1 {
				return axErrorNoValue
			}
			if api.stringEquals(name, "AXSelectedTextMarkerRange") {
				return axErrorAttrUnsupported
			}
			return single(e, name, out)
		}
		if batch != nil {
			api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
				code := batch(e, names, options, out)
				if code == axErrorSuccess {
					maskMatrixBatchSlots(api, names, out, func(name uintptr) (int32, bool) {
						if gap.adopt && api.stringEquals(name, "AXSelectedTextRange") && gap.captureReads.Add(1) == 1 {
							return axErrorNoValue, true
						}
						if api.stringEquals(name, "AXSelectedTextMarkerRange") {
							return axErrorAttrUnsupported, true
						}
						return 0, false
					})
				}
				return code
			}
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
		code := batch(e, names, options, out)
		if code == axErrorSuccess {
			maskMatrixBatchSlots(api, names, out, func(name uintptr) (int32, bool) {
				if api.stringEquals(name, "AXEditableAncestor") {
					return axErrorAttrUnsupported, true
				}
				return 0, false
			})
		}
		return code
	}
}

// Model a concrete editor without a writable setter or marker operation.
// Optionally omit the initial range, so capture_check adopts the real one.
// The opposite paste gate and all focus and safety reads remain native.
type matrixSelectionPlan struct {
	afterBorrow      bool
	adopt, transient bool
	captureReads     atomic.Int32
	reads            atomic.Int32
}

var matrixSelection atomic.Pointer[matrixSelectionPlan]

func ArmMatrixSelectionGap(afterBorrow, adopt, transient bool) func() int32 {
	plan := &matrixSelectionPlan{afterBorrow: afterBorrow, adopt: adopt, transient: transient}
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
	single, batch := api.copyAttributeValue, api.copyMultiple
	api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
		if api.stringEquals(name, "AXSelectedTextRange") && (finalPasteTransaction.pending != nil) == plan.afterBorrow {
			if plan.reads.Add(1) == 1 || !plan.transient {
				return axErrorNoValue
			}
		}
		return single(e, name, out)
	}
	if batch != nil {
		api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
			code := batch(e, names, options, out)
			if code == axErrorSuccess && (finalPasteTransaction.pending != nil) == plan.afterBorrow {
				maskMatrixBatchSlots(api, names, out, func(name uintptr) (int32, bool) {
					if api.stringEquals(name, "AXSelectedTextRange") && (plan.reads.Add(1) == 1 || !plan.transient) {
						return axErrorNoValue, true
					}
					return 0, false
				})
			}
			return code
		}
	}
}
