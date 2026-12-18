//go:build darwin

package textoutput

import (
	"fmt"
	"time"
)

// Private bridge result, never emitted as a macOS AX error or retried.
const (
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
			if api.directReserveRetry {
				remaining /= 2
				if remaining <= 0 {
					return axBudgetExpired
				}
			}
			seconds = min(seconds, float32(remaining.Seconds()))
		}
		return base.setMessagingTimeout(element, seconds)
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
		return base.getPID(element, pid)
	}
	api.copyAttributeValue = func(element, attr uintptr, value *uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return base.copyAttributeValue(element, attr, value)
	}
	if base.copyMultiple != nil {
		// Readback uses fresh batches too, even after markWrite ends
		// the send deadline. Never enable caching on the shared API.
		api.directMetadataEnabled = true
		api.copyMultiple = func(element, names uintptr, options uint32, values *uintptr) int32 {
			if code := prepare(element); code != axErrorSuccess {
				return code
			}
			return base.copyMultiple(element, names, options, values)
		}
	}
	api.isAttributeSettable = func(element, attr uintptr, writable *uint8) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return base.isAttributeSettable(element, attr, writable)
	}
	api.copyParameterizedNames = func(element uintptr, names *uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		return base.copyParameterizedNames(element, names)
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
		return base.copyParameterizedValue(element, attr, arg, value)
	}
	api.setAttributeValue = func(element, attr, value uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		if code := directPreflightCode(&api); code != axErrorSuccess {
			return code
		}
		markWrite()
		return base.setAttributeValue(element, attr, value)
	}
	api.eventPostToPID = func(pid int32, event uintptr) {
		markWrite()
		base.eventPostToPID(pid, event)
	}
	return &api
}

func (s *snapshot) recordDirectWrite(api *nativeAPI, transport string) {
	if api != nil && !s.directFinalDeadline.IsZero() && api.directDeadline.IsZero() {
		s.directFinalSent = true
		s.directFinalRemaining = api.directWriteRemaining
	}
	if live := s.directFinalLive; live != nil {
		live.directFinalRoute = transport
		live.directFinalRemaining = s.directFinalRemaining
		live.directFinalSent = s.directFinalSent
	}
}
