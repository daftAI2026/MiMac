//go:build darwin

// [INPUT] Direct-final deadline, hardware input counters, fresh proof boundary and retry reserve.
// [OUTPUT] Per-call AX timeout capping (with 25ms tail floor), capture-check diagnostics and post-write phase timing.
// [POS] Direct-final budget gate; only a verified board snapshot is accounted separately.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	axObservedDepth = iota
	axBatchRead
	axSingleRead
	axPIDRead
	axTimeoutSet
	axTailHit
)

// Private bridge result, never emitted as a macOS AX error or retried.
const (
	axPressRevoked         int32 = -4
	axBudgetExpired        int32 = -1
	axInputChanged         int32 = -2
	axMissingOperationName int32 = -3
)

func directInputCounts(api *nativeAPI) [2]uint32 {
	if api.eventCounter == nil {
		return [2]uint32{}
	}
	keys, buttons := (&axRelayEditor{api: api}).inputCounters()
	return [2]uint32{keys, buttons}
}

// This clock lives only on the per-delivery API copy. No observer runs
// between key-down and key-up. A caret repair cannot restart a write.
type directWriteClock struct{ start, issue, completed time.Time }

func (c directWriteClock) elapsed(end time.Time) WriteTiming {
	if c.start.IsZero() {
		return WriteTiming{}
	}
	if c.issue.IsZero() {
		return WriteTiming{Measured: true, PrepareUS: end.Sub(c.start).Microseconds()}
	}
	return WriteTiming{Measured: true, PrepareUS: c.issue.Sub(c.start).Microseconds(),
		CallUS: c.completed.Sub(c.issue).Microseconds(), FinishUS: end.Sub(c.completed).Microseconds()}
}

func resumeDirectFinalAX(base *nativeAPI, state snapshot) *nativeAPI {
	start := time.Now()
	api := budgetDirectFinalAX(base, state.axTimeout)
	api.directDeadline, api.directInput = state.directFinalDeadline, state.directInput
	api.directGuard = state.directGuard
	api.directClock = directWriteClock{start: start}
	return api
}

var errDirectInputChanged = fmt.Errorf("%w: intervening input", ErrTargetChanged)

func directPreflightCode(api *nativeAPI) int32 {
	if api.directDeadline.IsZero() {
		return axErrorSuccess
	}
	if !time.Now().Before(api.directDeadline) {
		return axBudgetExpired
	}
	if api.directGuard != nil && !api.directGuard.allowedNow() {
		return axPressRevoked
	}
	if api.directInput != directInputCounts(api) {
		return axInputChanged
	}
	if !time.Now().Before(api.directDeadline) {
		return axBudgetExpired
	}
	return axErrorSuccess
}

// Only a fresh proof may succeed after input. Never relax the counter
// comparisons inside a proof, during capture or at the native write.
func canRecheckInput(api *nativeAPI, s *snapshot) bool {
	return s.directFinal && s.verifyAX && !s.directFinalSent && !s.directInputRecheck &&
		!s.requireEmptyField && !s.directPasteOnly && !s.directRequiresRoot && !s.directSelectionGap &&
		s.processID > 0 && s.processStart != 0 && s.window != 0 && s.element != 0 && s.editableRoot == 0 &&
		(s.selection != 0 || s.marker != 0) && (!s.pasteText || s.directFinalRole == "editor") &&
		(s.directGuard == nil || !s.directGuard.strict) && api.eventCounter != nil &&
		s.directFinalDeadline == api.directDeadline && s.directInput == api.directInput
}

// Called only at the start of an independent, full focus and range check.
// Reuse the scheduled AX walk and its existing deadline and retry allowance.
func beginDirectWriteProof(api *nativeAPI, s *snapshot) error {
	err := checkDirectFinalBudget(api)
	if !errors.Is(err, errDirectInputChanged) || !canRecheckInput(api, s) {
		return err
	}
	api.directInput = directInputCounts(api)
	s.directInput, s.directInputRecheck = api.directInput, true
	return checkDirectFinalBudget(api)
}

func checkDirectFinalBudget(api *nativeAPI) error {
	if code := directPreflightCode(api); code != axErrorSuccess {
		return nativeAXError("direct preflight", code)
	}
	return nil
}

type directCaptureCheckTrace struct {
	step             string
	reject           string
	axCalls          int
	slowest          time.Duration
	startRemainingMS int64
	startRecorded    bool
}

func beginDirectCaptureCheck(api *nativeAPI, state *snapshot) func(error) error {
	if api == nil || state == nil || state.directFinalStep != "capture_check" || api.directCaptureCheck != nil {
		return nil
	}
	trace := &directCaptureCheckTrace{}
	previous := api.directCaptureCheck
	api.directCaptureCheck = trace
	return func(err error) error {
		api.directCaptureCheck = previous
		if trace.reject == "" && err != nil {
			trace.reject = directCaptureCheckRejectFor(err)
		}
		d := trace.diagnostic()
		state.captureCheck = d
		if state.directFinalLive != nil {
			state.directFinalLive.captureCheck = d
		}
		return err
	}
}

func startDirectRefetch(api *nativeAPI) {
	if trace := api.directCaptureCheck; trace != nil && !trace.startRecorded {
		remaining := time.Until(api.directDeadline)
		if remaining < 0 {
			remaining = 0
		}
		trace.startRemainingMS = min(remaining.Milliseconds(), int64(directFinalBudgetMS))
		trace.startRecorded = true
		trace.reject = ""
	}
	directCaptureCheckStep(api, "focus")
}

func directCaptureCheckStep(api *nativeAPI, step string) {
	if api != nil && api.directCaptureCheck != nil {
		api.directCaptureCheck.step = step
	}
}

func directCaptureCheckReject(api *nativeAPI, reject string) {
	if api != nil && api.directCaptureCheck != nil {
		api.directCaptureCheck.reject = reject
	}
}

func recordDirectFinalAXStep(state *snapshot, step string, err error) {
	if state == nil || state.directFinalFirstAXStep != "" || err == nil || DeliveryDiagnostics(err).AXCode == 0 {
		return
	}
	state.directFinalFirstAXStep = step
}

func recordDirectCaptureAXCall(api *nativeAPI, call func() int32) int32 {
	if call == nil {
		return axErrorCannotComplete
	}
	if api == nil || api.directCaptureCheck == nil {
		return call()
	}
	started := time.Now()
	code := call()
	trace := api.directCaptureCheck
	trace.axCalls++
	if elapsed := time.Since(started); elapsed > trace.slowest {
		trace.slowest = elapsed
	}
	return code
}

func (trace *directCaptureCheckTrace) diagnostic() DeliveryDiagnostic {
	if trace == nil {
		return DeliveryDiagnostic{}
	}
	slowestMS := int64(0)
	if trace.slowest > 0 {
		slowestMS = max(1, int64((trace.slowest+time.Millisecond-1)/time.Millisecond))
	}
	return (DeliveryDiagnostic{
		CaptureCheckStep: trace.step, CaptureCheckReject: trace.reject,
		CaptureCheckAXCalls: trace.axCalls, CaptureCheckSlowestMS: slowestMS,
		CaptureCheckStartRemainingMS: trace.startRemainingMS,
	}).Sanitized()
}

func directCaptureCheckRejectFor(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errDirectInputChanged):
		return "input_changed"
	case errors.Is(err, ErrSecureInput), errors.Is(err, ErrProtectionUnknown):
		return "protected"
	case errors.Is(err, ErrPermissionDenied), errors.Is(err, ErrPostEventPermissionDenied):
		return "permission"
	case errors.Is(err, ErrFocusedWindowChanged):
		return "cross_window"
	case errors.Is(err, ErrFocusedElementChanged):
		return "second_field"
	case errors.Is(err, ErrSelectionChanged):
		return "selection_changed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrNotEditable):
		return "role_denied"
	case errors.Is(err, ErrTargetChanged), errors.Is(err, ErrInvalidTarget), errors.Is(err, ErrNoFocusedElement):
		return "identity_unknown"
	default:
		return "lookup_failed"
	}
}

// Only the first, retryable validation reserves time. The retry itself and
// the write can use the remaining original deadline.
func firstDirectRead(api *nativeAPI, state *snapshot, read func() error) error {
	api.directReserveRetry = state.directFinalReads == 0
	defer func() { api.directReserveRetry = false }()
	return read()
}

// Scope the timeout to this direct-final preflight. AX messaging timeouts are
// per reference. A new application root or an ancestor must not start a fresh
// waiting period. The shared API and other delivery policies stay untouched.
func budgetDirectFinalAX(base *nativeAPI, limit time.Duration) *nativeAPI {
	api := *base
	api.directInput = directInputCounts(base)
	api.directDeadline = time.Now().Add(limit)
	api.setMessagingTimeout = func(element uintptr, seconds float32) int32 {
		if !api.directDeadline.IsZero() {
			remaining := time.Until(api.directDeadline)
			if remaining <= 0 {
				return axBudgetExpired
			}
			// Recompute the reserve for every node. A slow ancestor can
			// otherwise consume the entire lease before the sole refetch.
			// Keep a 25ms call floor (capped by remaining) once remaining
			// drops below 50ms so a healthy 18-19ms IPC is not aborted into
			// a dead refetch with <10ms left.
			if api.directReserveRetry {
				const minReserveTimeout = 25 * time.Millisecond
				if half := remaining / 2; half < minReserveTimeout {
					remaining = min(remaining, minReserveTimeout)
				} else {
					remaining = half
				}
				if remaining <= 0 {
					return axBudgetExpired
				}
			}
			seconds = min(seconds, float32(remaining.Seconds()))
		}
		return recordDirectCaptureAXCall(&api, func() int32 { matrixAXEvent(axTimeoutSet, 1); return base.setMessagingTimeout(element, seconds) })
	}
	prepare := func(element uintptr) int32 {
		if api.directDeadline.IsZero() {
			return axErrorSuccess
		}
		code := api.setMessagingTimeout(element, float32(limit.Seconds()))
		if code == axErrorSuccess && !api.directDeadline.IsZero() && !time.Now().Before(api.directDeadline) {
			return axBudgetExpired
		}
		return code
	}
	api.getPID = func(element uintptr, pid *int32) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return recordDirectCaptureAXCall(&api, func() int32 { matrixAXEvent(axPIDRead, 1); return base.getPID(element, pid) })
	}
	api.copyAttributeValue = func(element, attr uintptr, value *uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return recordDirectCaptureAXCall(&api, func() int32 { matrixAXEvent(axSingleRead, 1); return base.copyAttributeValue(element, attr, value) })
	}
	if base.copyMultiple != nil {
		// Readback uses fresh batches too, even after markWrite ends
		// the send deadline. Never enable caching on the shared API.
		api.directMetadataEnabled = true
		api.copyMultiple = func(element, names uintptr, options uint32, values *uintptr) int32 {
			if code := prepare(element); code != axErrorSuccess {
				return code
			}
			return recordDirectCaptureAXCall(&api, func() int32 { matrixAXEvent(axBatchRead, 1); return base.copyMultiple(element, names, options, values) })
		}
	}
	api.isAttributeSettable = func(element, attr uintptr, writable *uint8) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return recordDirectCaptureAXCall(&api, func() int32 { return base.isAttributeSettable(element, attr, writable) })
	}
	api.copyParameterizedNames = func(element uintptr, names *uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return recordDirectCaptureAXCall(&api, func() int32 { return base.copyParameterizedNames(element, names) })
	}
	markWrite := func() {
		if !api.directDeadline.IsZero() {
			api.directClock.issue = time.Now()
			api.directWriteRemaining = api.directDeadline.Sub(api.directClock.issue).Milliseconds()
			api.directDeadline = time.Time{}
		}
	}
	// Once the first write is requested the only work left is completion and
	// readback, which have separate bounds. In particular never suppress key-up.
	api.copyParameterizedValue = func(element, attr, arg uintptr, value *uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		write := false
		if !api.directDeadline.IsZero() {
			name, err := base.makeString("AXTextOperation")
			if err != nil {
				return axMissingOperationName
			}
			write = base.cfEqual(attr, name) != 0
			base.cfRelease(name)
		}
		// Timeout setup and attribute lookup can cross an input edge. Take
		// the final sample after both, before marking any request as sent.
		if code := directPreflightCode(&api); code != axErrorSuccess {
			return code
		}
		if write {
			markWrite()
		}
		code := recordDirectCaptureAXCall(&api, func() int32 { return base.copyParameterizedValue(element, attr, arg, value) })
		if write {
			api.directClock.completed = time.Now()
		}
		return code
	}
	api.setAttributeValue = func(element, attr, value uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		if code := directPreflightCode(&api); code != axErrorSuccess {
			return code
		}
		markWrite()
		code := recordDirectCaptureAXCall(&api, func() int32 { return base.setAttributeValue(element, attr, value) })
		if !api.directClock.issue.IsZero() && api.directClock.completed.IsZero() {
			api.directClock.completed = time.Now()
		}
		return code
	}
	api.eventPostToPID = func(pid int32, event uintptr) {
		markWrite()
		base.eventPostToPID(pid, event)
		api.directClock.completed = time.Now()
	}
	return &api
}

func (api *nativeAPI) observeAXDepth(depth int) {
	if api.directMetadataEnabled || !api.directDeadline.IsZero() {
		matrixAXEvent(axObservedDepth, depth)
		api.directAXDepth = min(512, max(api.directAXDepth, depth))
	}
}

func (s *snapshot) recordDirectWrite(api *nativeAPI, transport string) {
	if api != nil {
		s.directTiming = api.directClock.elapsed(time.Now())
		s.directFinalAXDepth = max(s.directFinalAXDepth, api.directAXDepth)
	}
	if api != nil && !s.directFinalDeadline.IsZero() && api.directDeadline.IsZero() {
		s.directFinalSent = true
		s.directFinalRemaining = api.directWriteRemaining
	}
	if live := s.directFinalLive; live != nil {
		live.directFinalAXDepth = s.directFinalAXDepth
		live.directFinalRoute = transport
		live.directFinalRemaining = s.directFinalRemaining
		live.directFinalSent = s.directFinalSent
		live.directTiming = s.directTiming
	}
}

// HID mouse movement and scrolling never select a destination.
func primaryPointerCounts(api *nativeAPI) pointerCounts {
	if api.eventCounter == nil {
		return pointerCounts{}
	}
	const hid, leftDown, leftUp, leftDrag = 1, 1, 2, 6
	return pointerCounts{api.eventCounter(hid, leftDown), api.eventCounter(hid, leftUp), api.eventCounter(hid, leftDrag)}
}

func (p pointerCounts) completedSince(prev pointerCounts, inputs, prior [2]uint32) bool {
	n := p.down - prev.down
	return n != 0 && n == p.up-prev.up && p.drag == prev.drag && inputs[0] == prior[0] && n == inputs[1]-prior[1]
}

// A deliberate click between finalization and the host's first write can
// move the caret. Without that signal the original identity proof stands.
// No polling, new lease or retry after a write, even if AX changes again.
func (n systemNative) followFinalClick(old *snapshot) error {
	if !old.ownedText || !old.verifyAX || old.requireEmptyField || old.directFinalSent ||
		old.directInputRecheck || old.directGuard != nil && old.directGuard.strict {
		return nil
	}
	api, err := loadNativeAPI()
	if err != nil {
		return err
	}
	pointer := primaryPointerCounts(api)
	if pointer.down == old.directPointer.down {
		return nil
	}
	input := directInputCounts(api)
	if !pointer.completedSince(old.directPointer, input, old.directInput) {
		return nil
	}
	budget := time.Until(old.directFinalDeadline)
	if budget <= 0 {
		return context.DeadlineExceeded
	}
	next, err := n.capture(context.Background(), captureRequest{directFinal: true, ownedText: true,
		finalDelivery: true, axTimeout: budget, clickOrigin: old})
	if err != nil {
		return err
	}
	if next.directInput != input || next.directPointer != pointer {
		return errors.Join(errDirectInputChanged, n.close(next))
	}
	// Normal dictation may follow an insertion point, never overwrite an
	// unrelated selection or fall back to an unidentified container.
	span, ok := readNativeRange(api, next.selection)
	if !ok || span.location < 0 || span.length != 0 || next.directPasteOnly || next.directRequiresRoot || next.pasteText && next.directFinalRole != "editor" {
		return errors.Join(ErrSelectionChanged, n.close(next))
	}
	next.directGuard, next.directFinalLive = old.directGuard, old.directFinalLive
	next.directInputRecheck = true
	next.directClicked, next.directWheel = true, old.directWheel
	if err := n.close(*old); err != nil {
		return errors.Join(err, n.close(next))
	}
	*old = next
	return nil
}
