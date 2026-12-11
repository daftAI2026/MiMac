//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestRendererAXUsesRuntimeSpecificSwitchAndRechecksWindow(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		settable              bool
		drift                 bool
		wantSets, wantQueries int
		wantErr               error
	}{
		{name: "AXManualAccessibility", wantSets: 1},
		{name: "AXEnhancedUserInterface", settable: true, wantSets: 1, wantQueries: 1},
		{name: "AXEnhancedUserInterface", wantQueries: 1, wantErr: ErrNoFocusedElement},
		{name: "AXManualAccessibility", drift: true, wantErr: ErrTargetChanged},
		{wantErr: ErrNoFocusedElement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sets, queries := 0, 0
			api := &nativeAPI{
				cfBooleanTrue: 9,
				cfStringCreateCString: func(_ uintptr, value *byte, _ uint32) uintptr {
					if readMarkedMockCString(value) != tc.name {
						t.Fatal("queried a different renderer switch")
					}
					return 3
				},
				cfRelease:          func(uintptr) {},
				copyAttributeValue: func(uintptr, uintptr, *uintptr) int32 { return axErrorAttrUnsupported },
				isAttributeSettable: func(_, _ uintptr, out *uint8) int32 {
					queries++
					if tc.settable {
						*out = 1
						return axErrorSuccess
					}
					return axErrorAttrUnsupported
				},
				setAttributeValue: func(element, attribute, value uintptr) int32 {
					sets++
					if element != 8 || attribute != 3 || value != 9 {
						t.Fatal("set did not address the original root and switch")
					}
					return axErrorSuccess
				},
			}
			if err := enableRendererAX(api, 8, tc.name, func() error {
				if tc.drift {
					return ErrTargetChanged
				}
				return nil
			}); !errors.Is(err, tc.wantErr) || queries != tc.wantQueries || sets != tc.wantSets {
				t.Errorf("error=%v, queries=%d, sets=%d", err, queries, sets)
			}
		})
	}
}

func TestManualAccessibilityRequiresStableFocusedWindow(t *testing.T) {
	equal := func(left, right uintptr) uint8 { return 1 }
	if !manualAccessibilityWindowMatches(7, 7, equal) {
		t.Fatal("same focused window was rejected")
	}
	if manualAccessibilityWindowMatches(7, 8, func(left, right uintptr) uint8 { return 0 }) {
		t.Fatal("changed focused window was accepted")
	}
	if manualAccessibilityWindowMatches(0, 8, equal) {
		t.Fatal("missing initial focused window was accepted")
	}
}

func TestManualAccessibilityFocusWaitUsesOnlyReadCallbacksUntilTargetAppears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		start := time.Now()
		focusCalls, validations := 0, 0
		element, pid, err := waitForRendererAccessibilityElement(
			ctx, manualAccessibilityFocusWaitLimit,
			func() error { validations++; return nil },
			func() (uintptr, int32, error) {
				focusCalls++
				if focusCalls < 3 {
					return 0, 0, ErrNoFocusedElement
				}
				return 99, 55, nil
			},
		)
		if err != nil || element != 99 || pid != 55 {
			t.Fatalf("wait result = (%d, %d, %v), want original editable target", element, pid, err)
		}
		if focusCalls != 3 || validations != 3 {
			t.Fatalf("focus/validation calls = %d/%d, want 3/3", focusCalls, validations)
		}
		if elapsed := time.Since(start); elapsed != 2*manualAccessibilityRetryInterval {
			t.Fatalf("elapsed time = %s, want two read retries", elapsed)
		}
	})
}

func TestRendererAXCanBindAfterTwoSecondActivation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		published := time.Now().Add(2250 * time.Millisecond)
		element, pid, err := waitForRendererAccessibilityElement(
			context.Background(), manualAccessibilityFocusWaitLimit,
			func() error { return nil },
			func() (uintptr, int32, error) {
				if time.Now().Before(published) {
					return 0, 0, ErrNoFocusedElement
				}
				return 99, 55, nil
			},
		)
		if err != nil || element != 99 || pid != 55 {
			t.Fatalf("late renderer returned (%d, %d, %v)", element, pid, err)
		}
	})
}

func TestManualAccessibilityFocusWaitStopsAtThreeSecondDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		focusCalls, validations := 0, 0
		_, _, err := waitForRendererAccessibilityElement(
			context.Background(), manualAccessibilityFocusWaitLimit,
			func() error { validations++; return nil },
			func() (uintptr, int32, error) { focusCalls++; return 0, 0, ErrNoFocusedElement },
		)
		if !errors.Is(err, ErrNoFocusedElement) {
			t.Fatalf("deadline result = %v, want ErrNoFocusedElement", err)
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second || elapsed > manualAccessibilityFocusWaitLimit {
			t.Fatalf("focus wait elapsed %s, want maximum %s", elapsed, manualAccessibilityFocusWaitLimit)
		}
		if focusCalls == 0 || validations != focusCalls {
			t.Fatalf("focus/validation calls = %d/%d, want matching bounded read attempts", focusCalls, validations)
		}
	})
}

func TestManualAccessibilityFocusWaitCancellationAndSafetyGates(t *testing.T) {
	t.Run("cancel during wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { time.Sleep(75 * time.Millisecond); cancel() }()
			focusCalls := 0
			_, _, err := waitForRendererAccessibilityElement(
				ctx, manualAccessibilityFocusWaitLimit,
				func() error { return nil },
				func() (uintptr, int32, error) { focusCalls++; return 0, 0, ErrNoFocusedElement },
			)
			if !errors.Is(err, context.Canceled) || focusCalls != 2 {
				t.Fatalf("canceled wait = err %v, focus calls %d; want context.Canceled after two reads", err, focusCalls)
			}
		})
	})
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "secure input", err: ErrSecureInput},
		{name: "frontmost process or focused window changed", err: ErrTargetChanged},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				focusCalls := 0
				_, _, err := waitForRendererAccessibilityElement(
					context.Background(), manualAccessibilityFocusWaitLimit,
					func() error { return test.err },
					func() (uintptr, int32, error) { focusCalls++; return 0, 0, ErrNoFocusedElement },
				)
				if !errors.Is(err, test.err) || focusCalls != 0 {
					t.Fatalf("safety gate = err %v, focus calls %d; want %v before target read", err, focusCalls, test.err)
				}
			})
		})
	}
}

func TestChromiumEnhancedRequestCanApplyDespiteNotImplemented(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int32
		want bool
	}{
		{"AXEnhancedUserInterface", axErrorNotImplemented, true},
		{"AXEnhancedUserInterface", axErrorAttrUnsupported, false},
		{"AXManualAccessibility", axErrorNotImplemented, false},
	} {
		if got := rendererRequestMayHaveApplied(tc.name, nativeAXError("enable renderer accessibility", tc.code)); got != tc.want {
			t.Errorf("%s code=%d: received=%t, want %t", tc.name, tc.code, got, tc.want)
		}
	}
}

func TestAXRelayExpiryRequiresInvalidFieldItself(t *testing.T) {
	m := newMarkedMockAX("")
	m.role = "AXTextField"
	element := m.alloc(markedMockObject{kind: "element", pid: m.pid})
	defer m.release(element)
	e := &axRelayEditor{markedTextField: markedTextField{api: m.api, element: element}}
	if e.invalidated(ErrTargetChanged) || len(m.attributeReads) != 0 {
		t.Fatal("a focus change queried the field's lifetime")
	}
	invalid := nativeAXError("read", axErrorInvalidUIElement)
	if e.invalidated(invalid) {
		t.Fatal("invalid ancestor retired a live field")
	}
	m.attributeErrors["AXRole"] = axErrorInvalidUIElement
	if !e.invalidated(invalid) {
		t.Fatal("destroyed field stayed live")
	}
}
