//go:build mimac_direct_matrix

// [INPUT] Tagged host matrix fault plans.
// [OUTPUT] Bounded AX counters and isolated window, marker, capability, field identity and paste faults.
// [POS] Test-only direct delivery instrumentation.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"sync/atomic"
	"time"
	"unsafe"
)

var matrixCounters [6]atomic.Int64

func matrixAXEvent(i, value int) {
	if plan := matrixSlowAX.Load(); plan != nil && (i == axBatchRead || i == axSingleRead) {
		plan.wait()
	}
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

// MatrixDirectFinalBudgetMS exposes the existing fixed budget to tagged
// integration tests so a latency regression cannot be hidden by extending it.
func MatrixDirectFinalBudgetMS() int { return directFinalBudgetMS }

// The tagged counters run inside the real per-call timer. Never swap out
// the process-wide API or change the product deadline for a fault.
type matrixAXDelayPlan struct {
	each           time.Duration
	overdeadline   bool
	firstPasteRead atomic.Bool
	calls          atomic.Int64
	total          atomic.Int64
}

var matrixSlowAX atomic.Pointer[matrixAXDelayPlan]

func ArmMatrixSlowAX(each time.Duration, overdeadline bool) func() (int64, time.Duration) {
	plan := &matrixAXDelayPlan{each: each, overdeadline: overdeadline}
	matrixSlowAX.Store(plan)
	return func() (int64, time.Duration) {
		matrixSlowAX.CompareAndSwap(plan, nil)
		return plan.calls.Load(), time.Duration(plan.total.Load())
	}
}

func (plan *matrixAXDelayPlan) wait() {
	d := plan.each
	if plan.calls.Add(1) == 1 {
		d = 52 * time.Millisecond
	}
	if plan.overdeadline && plan.firstPasteRead.Swap(false) {
		d = 650 * time.Millisecond
	}
	plan.total.Add(int64(d))
	time.Sleep(d)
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
		if hit := matrixReuseID.Load(); hit != nil && errCode == 0 && api.stringEquals(api.cfArrayGetValueAtIndex(names, i), "AXDOMIdentifier") {
			id, err := api.makeString("field2")
			if err == nil {
				api.cfArrayAppendValue(replaced, id)
				api.cfRelease(id)
				hit.Store(true)
				continue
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

// ArmMatrixPasteOnly masks only the setter and marker capabilities. The
// browser must supply its real focus, object lifetime and selected range.
func ArmMatrixPasteOnly() func() {
	matrixPasteOnly.Store(true)
	return func() { matrixPasteOnly.Store(false) }
}

var matrixPasteOnly atomic.Bool
var matrixUnnamedEditor atomic.Bool
var matrixReuseID atomic.Pointer[atomic.Bool]

// Report the neighbor's actual identifier for the original input at capture.
// Only the synthetic fixture's independent observer knows the DOM target.
func ArmMatrixReusedID() func() bool {
	hit := new(atomic.Bool)
	matrixReuseID.Store(hit)
	return func() bool { matrixReuseID.CompareAndSwap(hit, nil); return hit.Load() }
}

// Hide the field identifier only. Keep the renderer's actual selection,
// parent, frame and focus across the replacement.
func ArmMatrixUnnamedEditor() func() {
	matrixUnnamedEditor.Store(true)
	return func() { matrixUnnamedEditor.Store(false) }
}

func matrixCaptureFault(api *nativeAPI) {
	gap := matrixSelection.Load()
	if gap != nil || matrixPasteOnly.Load() || matrixSlowAX.Load() != nil || matrixSlowBoard.Load() != nil || matrixInputCounter.Load() != nil {
		setter, single, batch := api.isAttributeSettable, api.copyAttributeValue, api.copyMultiple
		api.isAttributeSettable = func(e, name uintptr, out *uint8) int32 {
			if api.stringEquals(name, "AXSelectedText") {
				return axErrorAttrUnsupported
			}
			return setter(e, name, out)
		}
		api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
			if gap != nil && api.stringEquals(name, "AXSelectedTextRange") && gap.omitCaptureRange() {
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
						if hit := matrixReuseID.Load(); hit != nil && api.stringEquals(name, "AXDOMIdentifier") {
							return 0, true // synthetic equal identifier, never an AX error
						}
						if matrixUnnamedEditor.Load() && api.stringEquals(name, "AXDOMIdentifier") {
							return axErrorNoValue, true
						}
						if gap != nil && api.stringEquals(name, "AXSelectedTextRange") && gap.omitCaptureRange() {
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
	// The parent can be the same window already observed at the anchor.
	// Force a real reread for the injected stale-parent case only.
	if plan.depth > 1 {
		api.resetDirectMetadata()
	}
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
func ArmMatrixBothRangeGaps() func() int32 {
	return armMatrixRangeGap(&matrixSelectionPlan{both: true})
}

type matrixSelectionPlan struct {
	both                            bool
	afterBorrow, closing, onlyAdopt bool
	adopt, transient                bool
	captureReads                    atomic.Int32
	reads                           atomic.Int32
}

var matrixSelection atomic.Pointer[matrixSelectionPlan]

// Preserve the real frozen value. Only suppress the subsequent capture
// confirmation, leaving both clipboard boundaries completely unmodified.
func (p *matrixSelectionPlan) omitCaptureRange() bool {
	if p.closing {
		if p.captureReads.Add(1) == 1 {
			return false
		}
		return p.reads.Add(1) == 1 || !p.transient
	}
	return p.adopt && p.captureReads.Add(1) == 1
}

func ArmMatrixCaptureRangeGap(transient bool) func() int32 {
	return armMatrixRangeGap(&matrixSelectionPlan{closing: true, transient: transient})
}

// Omit the initial numeric range only. Both paste checks use the
// renderer's complete live batches even when a replacement has focus.
func ArmMatrixAdoptRange() func() int32 {
	return armMatrixRangeGap(&matrixSelectionPlan{adopt: true, onlyAdopt: true})
}

func ArmMatrixSelectionGap(afterBorrow, adopt, transient bool) func() int32 {
	return armMatrixRangeGap(&matrixSelectionPlan{afterBorrow: afterBorrow, adopt: adopt, transient: transient})
}

func armMatrixRangeGap(plan *matrixSelectionPlan) func() int32 {
	matrixSelection.Store(plan)
	return func() int32 {
		matrixSelection.CompareAndSwap(plan, nil)
		return plan.reads.Load()
	}
}

// MatrixDOMSelection observes the browser's native acknowledgement of a
// synthetic DOM action. A DOM reply can precede its AX focus/selection update.
// Never activate the app, change the target, or extend the delivery deadline.
func MatrixDOMSelection(pid int32, field string, moved bool) bool {
	return matrixDOMSelection(pid, field, moved, 0)
}

// The replaced leaf may still have the expected ID and range when the DOM
// answers. Require a new native object before resuming this synthetic case.
func MatrixTrackReplacement(pid int32, field string, moved bool) (check func() bool, release func()) {
	api, err := loadNativeAPI()
	if err != nil {
		return nil, nil
	}
	old, owner, err := focusedElement(api, pid)
	if err != nil || old == 0 || owner != pid {
		releaseCFReferences(api, old)
		return nil, nil
	}
	return func() bool { return matrixDOMSelection(pid, field, moved, old) }, func() { api.cfRelease(old) }
}

func matrixDOMSelection(pid int32, field string, moved bool, old uintptr) bool {
	base, err := loadNativeAPI()
	if err != nil {
		return false
	}
	want := nativeRange{location: 2, length: 3}
	if moved {
		want = nativeRange{}
	}
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); {
		if front, err := frontmostProcessID(); err != nil || front != pid {
			return false
		}
		element, owner, err := focusedElement(base, pid)
		if err == nil {
			id, _ := base.optionalAttribute(element, "AXDOMIdentifier")
			selected, _ := base.optionalAttribute(element, "AXSelectedTextRange")
			ready := false
			if owner == pid && id != 0 && selected != 0 && base.stringEquals(id, field) {
				got, ok := readNativeRange(base, selected)
				ready = ok && got == want && (old == 0 || base.cfEqual(old, element) == 0)
			}
			releaseCFReferences(base, selected, id, element)
			if ready {
				return true
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// Model key and pointer input arriving after the final editor was locked.
// The event counter remains the real per-instance API plus a fixed increment;
// the saved baseline is never reset or replaced.
type matrixInputCounterPlan struct {
	transition   func() bool
	fired        atomic.Bool
	transitionOK atomic.Bool
	reads        atomic.Int64
}

var matrixInputCounter atomic.Pointer[matrixInputCounterPlan]

func ArmMatrixInputCounterChange(transition func() bool) func() (bool, int64) {
	plan := &matrixInputCounterPlan{transition: transition}
	matrixInputCounter.Store(plan)
	return func() (bool, int64) {
		matrixInputCounter.CompareAndSwap(plan, nil)
		return plan.fired.Load() && plan.transitionOK.Load(), plan.reads.Load()
	}
}

func matrixInputCounterFault(api *nativeAPI, plan *matrixInputCounterPlan) {
	if api == nil || api.eventCounter == nil || plan == nil || !plan.fired.CompareAndSwap(false, true) {
		return
	}
	counter := api.eventCounter
	api.eventCounter = func(source int32, kind uint32) uint32 {
		value := counter(source, kind)
		if kind == 10 || kind == 1 { // HID key-down and left-button-down.
			plan.reads.Add(1)
			return value + 1
		}
		return value
	}
	ok := plan.transition == nil || plan.transition()
	plan.transitionOK.Store(ok)
}

// Simulate host scheduling followed by one slow native snapshot. The fixture
// seed, ownership checks and restoration must never consume this injection.
type matrixBoardDelay struct {
	delay        time.Duration
	armed, fired atomic.Bool
}

var matrixSlowBoard atomic.Pointer[matrixBoardDelay]

func ArmMatrixSlowBoard(delay time.Duration) func() bool {
	plan := &matrixBoardDelay{delay: delay}
	matrixSlowBoard.Store(plan)
	return func() bool {
		matrixSlowBoard.CompareAndSwap(plan, nil)
		return plan.fired.Load()
	}
}

func matrixBoardRead() {
	if plan := beforeBorrowCopy.Load(); plan != nil {
		plan.read.Store(true)
	}
	if plan := matrixSlowBoard.Load(); plan != nil && plan.armed.Swap(false) {
		plan.fired.Store(true)
		time.Sleep(plan.delay)
	}
}

// Suspend only the test transaction after reading the app's focus.
// Neither the AX response nor the subsequent leaf attributes are forged.
type matrixAppTransition struct {
	run   func() bool
	fired atomic.Bool
}

var matrixTransition atomic.Pointer[matrixAppTransition]

func ArmMatrixAppTransition(run func() bool) func() bool {
	plan := &matrixAppTransition{run: run}
	matrixTransition.Store(plan)
	return func() bool {
		matrixTransition.CompareAndSwap(plan, nil)
		return plan.fired.Load()
	}
}

// Drop only the numeric selection on the final AXTextOperation check.
// The actual target, marker and native write remain under the renderer.
var markerGap atomic.Pointer[matrixSelectionPlan]

func ArmMatrixMarkerGap(transient bool) func() int32 {
	plan := &matrixSelectionPlan{transient: transient}
	markerGap.Store(plan)
	return func() int32 { markerGap.CompareAndSwap(plan, nil); return plan.reads.Load() }
}

func matrixMarkerFault(api *nativeAPI) {
	plan := markerGap.Load()
	if plan == nil {
		return
	}
	omit := func(name uintptr) bool {
		return api.stringEquals(name, "AXSelectedTextRange") && (plan.reads.Add(1) == 1 || !plan.transient)
	}
	single, batch := api.copyAttributeValue, api.copyMultiple
	api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
		if !api.directDeadline.IsZero() && omit(name) {
			return axErrorNoValue
		}
		return single(e, name, out)
	}
	if batch != nil {
		api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
			code := batch(e, names, options, out)
			if code == axErrorSuccess && !api.directDeadline.IsZero() {
				maskMatrixBatchSlots(api, names, out, func(n uintptr) (int32, bool) { return axErrorNoValue, omit(n) })
			}
			return code
		}
	}
}

func matrixPasteFault(api *nativeAPI) {
	if plan := matrixTransition.Load(); plan != nil && api.copyMultiple != nil {
		batch := api.copyMultiple
		api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
			code := batch(e, names, options, out)
			if code == axErrorSuccess && !plan.fired.Load() {
				for i := int64(0); i < api.cfArrayGetCount(names); i++ {
					if api.stringEquals(api.cfArrayGetValueAtIndex(names, i), "AXFocusedUIElement") {
						if !plan.run() {
							return axErrorCannotComplete
						}
						plan.fired.Store(true)
						break
					}
				}
			}
			return code
		}
	}
	if plan := matrixSlowBoard.Load(); plan != nil {
		time.Sleep(350 * time.Millisecond)
		plan.armed.Store(true)
	}
	if slow := matrixSlowAX.Load(); slow != nil {
		slow.firstPasteRead.Store(true)
	}
	matrixInputCounterFault(api, matrixInputCounter.Load())
	plan := matrixSelection.Load()
	if plan == nil || plan.closing || plan.onlyAdopt {
		return
	}
	single, batch := api.copyAttributeValue, api.copyMultiple
	api.copyAttributeValue = func(e, name uintptr, out *uintptr) int32 {
		if api.stringEquals(name, "AXSelectedTextRange") && (plan.both || (finalPasteTransaction.pending != nil) == plan.afterBorrow) {
			if plan.reads.Add(1) == 1 || !plan.transient {
				return axErrorNoValue
			}
		}
		return single(e, name, out)
	}
	if batch != nil {
		api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
			code := batch(e, names, options, out)
			if code == axErrorSuccess && (plan.both || (finalPasteTransaction.pending != nil) == plan.afterBorrow) {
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

// Only the HID counts are injected. Focus, selection, target and writes go
// through the real editor and the complete direct host path.
var matrixClick atomic.Bool

func ArmMatrixCompletedClick() func() {
	matrixClick.Store(true)
	return func() { matrixClick.Store(false) }
}

// Only the window's role slot is replaced, after a real window response.
// The editor, its selection, the other attributes and all later checks stay live.
type matrixWindowRead struct {
	persistent bool
	reads      atomic.Int32
	pause      func() bool
}

var matrixWindow atomic.Pointer[matrixWindowRead]

func ArmMatrixWindowRead(persistent bool, pause func() bool) func() int32 {
	plan := &matrixWindowRead{persistent: persistent, pause: pause}
	matrixWindow.Store(plan)
	return func() int32 {
		matrixWindow.CompareAndSwap(plan, nil)
		return plan.reads.Load()
	}
}

func matrixClickAPI(base *nativeAPI) *nativeAPI {
	plan := matrixWindow.Load()
	click := matrixClick.Load()
	if !click && plan == nil {
		return base
	}
	api := *base
	if plan != nil && base.copyMultiple != nil {
		api.copyMultiple = func(e, names uintptr, options uint32, out *uintptr) int32 {
			code := base.copyMultiple(e, names, options, out)
			if code == axErrorSuccess && *out != 0 && base.cfArrayGetCount(names) == int64(len(directNodeNames)) && base.cfArrayGetCount(*out) == int64(len(directNodeNames)) {
				role := base.cfArrayGetValueAtIndex(*out, 1)
				if role != 0 && base.cfGetTypeID(role) == base.cfStringGetTypeID() && base.stringEquals(role, "AXWindow") {
					n := plan.reads.Add(1)
					if n == 1 && plan.pause != nil && !plan.pause() {
						return axErrorInvalidUIElement
					}
					if n == 1 || plan.persistent {
						maskMatrixBatchSlots(base, names, out, func(name uintptr) (int32, bool) {
							return axErrorCannotComplete, base.stringEquals(name, "AXRole")
						})
					}
				}
			}
			return code
		}
	}
	if !click {
		return &api
	}
	api.eventCounter = func(src int32, kind uint32) uint32 {
		n := base.eventCounter(src, kind)
		if src == 1 && (kind == 1 || kind == 2) {
			n++
		}
		return n
	}
	return &api
}
