//go:build darwin

package textoutput

import (
	"context"
	"time"
)

// Private bridge result, never emitted as a macOS AX error or retried.
const axBudgetExpired int32 = -1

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

func checkDirectFinalBudget(api *nativeAPI) error {
	if !api.directDeadline.IsZero() && !time.Now().Before(api.directDeadline) {
		return context.DeadlineExceeded
	}
	if !api.directDeadline.IsZero() && api.directInput != directInputCounts(api) {
		return ErrTargetChanged
	}
	return nil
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
	// Once the first write is requested the only work left is completion and
	// readback, which have separate bounds. In particular never suppress key-up.
	api.copyParameterizedValue = func(element, attr, arg uintptr, value *uintptr) int32 {
		if checkDirectFinalBudget(&api) != nil {
			return axBudgetExpired
		}
		write := base.stringEquals(attr, "AXTextOperation")
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		if write {
			api.directDeadline = time.Time{}
		}
		return base.copyParameterizedValue(element, attr, arg, value)
	}
	api.setAttributeValue = func(element, attr, value uintptr) int32 {
		if code := prepare(element); code != axErrorSuccess {
			return code
		}
		api.directDeadline = time.Time{}
		return base.setAttributeValue(element, attr, value)
	}
	api.eventPostToPID = func(pid int32, event uintptr) {
		api.directDeadline = time.Time{}
		base.eventPostToPID(pid, event)
	}
	return &api
}
