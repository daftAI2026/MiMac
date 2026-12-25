//go:build darwin

// [INPUT] Direct-final 250ms deadline, hardware input counters and retry reserve flag.
// [OUTPUT] Per-call AX timeout capping (with 25ms tail floor) and capture-check diagnostics.
// [POS] Direct-final budget gate; never extends the 250ms total deadline.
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

func resumeDirectFinalAX(base *nativeAPI, state snapshot) *nativeAPI {
	api := budgetDirectFinalAX(base, state.axTimeout)
	api.directDeadline, api.directInput = state.directFinalDeadline, state.directInput
	api.directGuard = state.directGuard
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
			api.directWriteRemaining = time.Until(api.directDeadline).Milliseconds()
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
		return recordDirectCaptureAXCall(&api, func() int32 { return base.copyParameterizedValue(element, attr, arg, value) })
	}
	api.setAttributeValue = func(element, attr, value uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		if code := directPreflightCode(&api); code != axErrorSuccess {
			return code
		}
		markWrite()
		return recordDirectCaptureAXCall(&api, func() int32 { return base.setAttributeValue(element, attr, value) })
	}
	api.eventPostToPID = func(pid int32, event uintptr) {
		markWrite()
		base.eventPostToPID(pid, event)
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
	}
}
