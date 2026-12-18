//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDirectFinalInputDuringTimeoutSetupPreventsWrite(t *testing.T) {
	for _, event := range []uint32{0, 1, 3, 25, 10, 11} {
		for _, setter := range []bool{false, true} {
			count, writes := uint32(0), 0
			base := &nativeAPI{
				eventCounter: func(_ int32, kind uint32) uint32 {
					if kind == event {
						return count
					}
					return 0
				},
				setMessagingTimeout:   func(uintptr, float32) int32 { count++; return 0 },
				cfStringCreateCString: func(uintptr, *byte, uint32) uintptr { return 5 },
				cfRelease:             func(uintptr) {},
				cfEqual: func(a, b uintptr) uint8 {
					if a == b {
						return 1
					}
					return 0
				},
				copyParameterizedValue: func(uintptr, uintptr, uintptr, *uintptr) int32 { writes++; return 0 },
				setAttributeValue:      func(uintptr, uintptr, uintptr) int32 { writes++; return 0 },
			}
			api := budgetDirectFinalAX(base, time.Second)
			var code int32
			if setter {
				code = api.setAttributeValue(1, 5, 2)
			} else {
				code = api.copyParameterizedValue(1, 5, 2, nil)
			}
			if event == 0 {
				if writes != 1 || code != 0 || !api.directDeadline.IsZero() {
					t.Fatal("unchanged input lost the write")
				}
			} else if writes != 0 || api.directDeadline.IsZero() || !errors.Is(nativeAXError("test", code), ErrTargetChanged) {
				t.Errorf("event=%d setter=%v writes=%d code=%d", event, setter, writes, code)
			}
		}
	}
}

func TestDirectFinalUnsentWriteCannotPassReadback(t *testing.T) {
	for _, tc := range []struct {
		code  int32
		cause error
	}{
		{axBudgetExpired, context.DeadlineExceeded}, {axInputChanged, errDirectInputChanged}, {axErrorCannotComplete, ErrNativeAX},
	} {
		reads := 0
		api := budgetDirectFinalAX(&nativeAPI{setMessagingTimeout: func(uintptr, float32) int32 { return tc.code }}, time.Second)
		err := completeSelectedTextWrite(api, 1, 2, 3, func() error { reads++; return nil })
		if reads != 0 || !errors.Is(err, tc.cause) {
			t.Errorf("rejected %v became %v after %d reads", tc.cause, err, reads)
		}
	}
}

func TestDirectFinalUnidentifiedOperationNeverDispatched(t *testing.T) {
	api := budgetDirectFinalAX(&nativeAPI{
		setMessagingTimeout:   func(uintptr, float32) int32 { return 0 },
		cfStringCreateCString: func(uintptr, *byte, uint32) uintptr { return 0 },
	}, time.Second)
	code := api.copyParameterizedValue(1, 2, 3, nil)
	if !errors.Is(nativeAXError("test", code), ErrNativeUnavailable) || api.directDeadline.IsZero() {
		t.Fatal("unknown parameterized operation was accepted")
	}
}
