//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestDirectCaptureFailureReportsAXReadSubstage(t *testing.T) {
	m := newMarkedMockAX("synthetic editor")
	element := m.alloc(markedMockObject{kind: "element", pid: m.pid, key: "editor"})
	m.attributeErrors["AXEditableAncestor"] = axErrorInvalidUIElement
	api := budgetDirectFinalAX(m.api, 250*time.Millisecond)
	state := snapshot{
		processID: m.pid, element: element, directFinal: true, verifyAX: true,
		directFinalStep: "capability", axTimeout: 250 * time.Millisecond,
		directFinalDeadline: api.directDeadline,
	}

	err := readDirectCapability(api, &state)
	if !IsTransientFocusError(err) {
		t.Fatalf("capability read = %v, want transient AX failure", err)
	}
	diagnostic := DeliveryDiagnostics(annotateDirectFinalError(err, state, "capture", "capture_focus", ""))
	if diagnostic.FirstAXStep != "editable_root" {
		t.Fatalf("capture AX read stage = %q, want fixed editable_root substage", diagnostic.FirstAXStep)
	}
	unsafe := (DeliveryDiagnostic{FirstAXStep: "AXValue"}).Sanitized()
	if unsafe.FirstAXStep != "" {
		t.Fatalf("non-fixed AX read stage survived sanitization: %q", unsafe.FirstAXStep)
	}
}

func TestDirectFinalAXDeadlineCoversEveryReferenceAndDoesNotResetOnRetry(t *testing.T) {
	var timeouts []float32
	var targets []uintptr
	var calls int
	api := &nativeAPI{
		setMessagingTimeout: func(e uintptr, seconds float32) int32 {
			targets = append(targets, e)
			timeouts = append(timeouts, seconds)
			return 0
		},
		copyMultiple:           func(uintptr, uintptr, uint32, *uintptr) int32 { calls++; return 0 },
		copyAttributeValue:     func(uintptr, uintptr, *uintptr) int32 { calls++; return axErrorCannotComplete },
		isAttributeSettable:    func(uintptr, uintptr, *uint8) int32 { calls++; return 0 },
		getPID:                 func(uintptr, *int32) int32 { calls++; return 0 },
		setAttributeValue:      func(uintptr, uintptr, uintptr) int32 { calls++; return 0 },
		copyParameterizedNames: func(uintptr, *uintptr) int32 { calls++; return 0 },
		copyParameterizedValue: func(uintptr, uintptr, uintptr, *uintptr) int32 { calls++; return 0 },
	}
	limited := budgetDirectFinalAX(api, 250*time.Millisecond)
	if limited == api || !api.directDeadline.IsZero() {
		t.Fatal("changed shared AX API")
	}
	if code := limited.copyAttributeValue(1, 2, nil); code != axErrorCannotComplete {
		t.Fatal("lost original AX code")
	}
	limited.directDeadline = time.Now().Add(100 * time.Millisecond)
	limited.getPID(4, nil)
	limited.copyParameterizedNames(5, nil)
	limited.isAttributeSettable(6, 1, nil)
	if calls != 4 || len(targets) != 4 || targets[1] != 4 || targets[2] != 5 || targets[3] != 6 || timeouts[0] > 0.25 || timeouts[1] > 0.1 || timeouts[1] >= timeouts[0] {
		t.Fatal(targets, timeouts)
	}
	limited.directDeadline = time.Now().Add(-time.Second)
	if !errors.Is(checkDirectFinalBudget(limited), context.DeadlineExceeded) {
		t.Fatal("allowed expired key preflight")
	}
	for _, code := range []int32{limited.setMessagingTimeout(3, 1), limited.copyAttributeValue(4, 2, nil), limited.copyMultiple(4, 2, 0, nil), limited.getPID(5, nil), limited.isAttributeSettable(6, 1, nil), limited.copyParameterizedNames(7, nil), limited.copyParameterizedValue(8, 1, 2, nil), limited.setAttributeValue(9, 1, 2)} {
		if code != axBudgetExpired || !errors.Is(nativeAXError("test", code), context.DeadlineExceeded) {
			t.Fatalf("deadline code %d", code)
		}
	}
	if calls != 4 {
		t.Fatal("expired AX dispatch")
	}
	api.getPID(1, nil)
	if calls != 5 {
		t.Fatal("non-direct API unexpectedly limited")
	}
}

func TestDirectFinalPostDoesNotExpireDelayedReadback(t *testing.T) {
	var keys int
	base := &nativeAPI{eventPostToPID: func(int32, uintptr) { keys++ }, setMessagingTimeout: func(uintptr, float32) int32 { return 0 }, getPID: func(uintptr, *int32) int32 { return 0 }}
	limited := budgetDirectFinalAX(base, 250*time.Millisecond)
	limited.eventPostToPID(1, 2)
	limited.eventPostToPID(1, 3)
	if keys != 2 || !limited.directDeadline.IsZero() || limited.getPID(1, nil) != 0 {
		t.Fatal("post suppressed key-up or delayed readback")
	}
}

func TestDirectFinalInputChangePersistsAcrossPreflights(t *testing.T) {
	for _, event := range []uint32{1, 3, 25, 10, 11} {
		var count uint32
		api := &nativeAPI{eventCounter: func(_ int32, typ uint32) uint32 {
			if typ == event {
				return count
			}
			return 0
		}}
		capture := budgetDirectFinalAX(api, 250*time.Millisecond)
		state := snapshot{directFinal: true, axTimeout: 250 * time.Millisecond, directFinalDeadline: capture.directDeadline, directInput: capture.directInput}
		count++
		post := resumeDirectFinalAX(api, state)
		if post.directDeadline != capture.directDeadline || !errors.Is(checkDirectFinalBudget(post), ErrTargetChanged) {
			t.Fatalf("event %d was ignored", event)
		}
	}
}

func TestDirectFinalRefetchTraceRetainsTriggerWhenNoLaterAXError(t *testing.T) {
	for _, err := range []error{
		&directFinalFocusReadError{cause: ErrTargetChanged, refetches: 1, axCode: -25202},
		annotateDirectFinalError(ErrSentUnverified, snapshot{directFinal: true, directFinalAXCode: -25202, directFinalReads: 1}, "post", "pid_paste", "pid_paste"),
	} {
		d := DeliveryDiagnostics(err)
		if d.AXCode != -25202 || d.FocusRefetches != 1 {
			t.Errorf("lost refetch cause: %+v", d)
		}
	}
}

func TestDirectFinalPreflightNeverRebindsAfterFocusLossOrAnotherRetry(t *testing.T) {
	for _, tc := range []struct {
		state snapshot
		cause error
	}{
		{snapshot{directFinal: true}, ErrFocusedElementChanged},
		{snapshot{directFinal: true}, ErrFocusedWindowChanged},
		{snapshot{directFinal: true}, context.Canceled},
		{snapshot{directFinal: true, directFinalReads: 1}, nativeAXError("dead leaf", -25202)},
		{snapshot{ownedText: true}, nativeAXError("slow editor", -25204)},
	} {
		if got := directFinalRecoverBeforeSend(nil, &tc.state, "synthetic", tc.cause); got != tc.cause {
			t.Errorf("unexpected rebind: %v", got)
		}
	}
}

func TestDirectFinalSentUnverifiedIsNotARejection(t *testing.T) {
	err := annotateDirectFinalError(errors.Join(ErrSentUnverified, ErrInsertionUnconfirmed), snapshot{directFinal: true, directFinalAXCode: -25204, directFinalReads: 1}, "post", "pid_paste", "pid_paste")
	d := DeliveryDiagnostics(err)
	if d.HasRejection || d.Reason == "lookup_failed" || d.FocusRefetches != 1 || d.AXCode != -25204 || d.FinalTransport != "pid_paste" {
		t.Fatal(d)
	}
}

func TestDirectFinalReceiptTracksFailedAndAdoptedRetries(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		s := snapshot{directFinal: true, directFinalStep: "focus", directFinalDeadline: time.Now().Add(250 * time.Millisecond)}
		err := error(&directFinalFocusReadError{cause: nativeAXError("retry", -25204), refetches: 1, axCode: -25202})
		if adopted {
			s.directFinalReads, s.directFinalAXCode = 1, -25202
			err = nativeAXError("later capture failure", -25204)
		}
		d := DeliveryDiagnostics(annotateDirectFinalError(err, s, "capture", "capture_focus", ""))
		if !d.HasRejection || d.Sent || d.FocusRefetches != 1 || d.RefetchAdopted != adopted || d.FirstAXCode != -25202 || d.LastAXCode != -25204 || d.RemainingMS <= 0 || d.RemainingMS > 250 || d.Step != "focus" {
			t.Fatal(d)
		}
	}
}

func TestDirectFinalFirstFocusReadReservesRetryBudget(t *testing.T) {
	var limits []float32
	calls := 0
	api := budgetDirectFinalAX(&nativeAPI{
		createApplication: func(int32) uintptr { return 1 }, cfRelease: func(uintptr) {},
		setMessagingTimeout:   func(_ uintptr, s float32) int32 { limits = append(limits, s); return 0 },
		cfStringCreateCString: func(uintptr, *byte, uint32) uintptr { return 2 },
		copyAttributeValue:    func(uintptr, uintptr, *uintptr) int32 { calls++; return axErrorCannotComplete },
	}, 250*time.Millisecond)
	deadline := api.directDeadline
	_, _, reads, _, err := focusedDirectFinalElement(api, 42, 250*time.Millisecond)
	if err == nil || calls != 2 || reads != 1 || len(limits) != 4 || limits[1] > .125 || limits[3] <= limits[1] || limits[3] > .25 || api.directDeadline != deadline || api.directReserveRetry {
		t.Fatal(err, limits)
	}
}

func TestDirectRetryReservesTimeAtSlowAncestor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var limits []float32
		api := budgetDirectFinalAX(&nativeAPI{
			setMessagingTimeout: func(_ uintptr, seconds float32) int32 { limits = append(limits, seconds); return 0 },
			copyMultiple:        func(uintptr, uintptr, uint32, *uintptr) int32 { return axErrorCannotComplete },
		}, 250*time.Millisecond)
		deadline := api.directDeadline
		time.Sleep(150 * time.Millisecond)
		state := snapshot{directFinal: true}
		read := func() error { return nativeAXError("ancestor", api.copyMultiple(1, 2, 0, nil)) }
		err := firstDirectRead(api, &state, func() error {
			_ = read()
			time.Sleep(40 * time.Millisecond)
			return read()
		})
		if !IsTransientFocusError(err) || api.directReserveRetry {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
		_ = read()
		state.directFinalReads = 1
		_ = firstDirectRead(api, &state, read)
		if !slices.Equal(limits, []float32{.05, .03, .03, .03}) || api.directDeadline != deadline {
			t.Fatalf("timeouts %v", limits)
		}
		time.Sleep(30 * time.Millisecond)
		if !errors.Is(firstDirectRead(api, &state, read), context.DeadlineExceeded) || len(limits) != 4 {
			t.Fatal("expired call reached AX")
		}
	})
}

func TestDirectRetryReserveDoesNotStarveTailIPC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var limits []float32
		api := budgetDirectFinalAX(&nativeAPI{
			setMessagingTimeout: func(_ uintptr, seconds float32) int32 { limits = append(limits, seconds); return 0 },
			copyMultiple:        func(uintptr, uintptr, uint32, *uintptr) int32 { return axErrorSuccess },
		}, 250*time.Millisecond)
		state := snapshot{directFinal: true}
		read := func() error { _ = api.copyMultiple(1, 2, 0, nil); return nil }
		// At 40ms remaining, half (20ms) is below 25ms -> cap at 25ms.
		time.Sleep(210 * time.Millisecond)
		_ = firstDirectRead(api, &state, read)
		// At 24ms remaining, keep full 24ms instead of halving to 12ms.
		time.Sleep(16 * time.Millisecond)
		_ = firstDirectRead(api, &state, read)
		if !slices.Equal(limits, []float32{.025, .024}) {
			t.Fatalf("tail reserve timeouts = %v, want [0.025 0.024]", limits)
		}
	})
}

func TestDirectCapabilityRetryRejectsDifferentElement(t *testing.T) {
	m := newMarkedMockAX("")
	field := m.newField(t, 0)
	m.focusedKey = "another-editor"
	api := budgetDirectFinalAX(m.api, 250*time.Millisecond)
	state := snapshot{directFinal: true, directFinalDeadline: api.directDeadline, axTimeout: 250 * time.Millisecond, processID: m.pid,
		processStart: 1, window: 2, element: field.element, directFinalStep: "capability"}
	element := field.element
	err := retryDirectFinalCaptureOperation(api, &state, &element, nativeAXError("metadata", axErrorInvalidUIElement), func() error {
		t.Fatal("adopted another field")
		return nil
	})
	d := DeliveryDiagnostics(annotateDirectFinalError(err, state, "capture", "capture_focus", ""))
	if !errors.Is(err, ErrFocusedElementChanged) || state.element != field.element || d.Sent || d.RefetchAdopted || d.FocusRefetches != 1 || d.FirstAXCode != axErrorInvalidUIElement || d.Step != "capability" {
		t.Fatalf("err=%v trace=%+v", err, d)
	}
}

func TestDirectCaptureCheckS9DiagnosticIsFixedAndBounded(t *testing.T) {
	input := DeliveryDiagnostic{
		CaptureCheckStep: "selection", CaptureCheckReject: "second_field",
		CaptureCheckAXCalls: 17, CaptureCheckSlowestMS: 12,
		CaptureCheckStartRemainingMS: 231,
	}
	got := input.Sanitized()
	if got.CaptureCheckStep != "selection" || got.CaptureCheckReject != "second_field" ||
		got.CaptureCheckAXCalls != 17 || got.CaptureCheckSlowestMS != 12 ||
		got.CaptureCheckStartRemainingMS != 231 {
		t.Fatalf("lost S9 capture-check fields: %+v", got)
	}
	unsafe := (DeliveryDiagnostic{
		CaptureCheckStep: "AXValue", CaptureCheckReject: "private text",
		CaptureCheckAXCalls: -1, CaptureCheckSlowestMS: 9999,
		CaptureCheckStartRemainingMS: 9999,
	}).Sanitized()
	if unsafe.CaptureCheckStep != "" || unsafe.CaptureCheckReject != "" ||
		unsafe.CaptureCheckAXCalls != 0 || unsafe.CaptureCheckSlowestMS > directFinalBudgetMS ||
		unsafe.CaptureCheckStartRemainingMS > directFinalBudgetMS {
		t.Fatalf("unsafe capture-check diagnostic survived sanitization: %+v", unsafe)
	}
}

func TestDirectFinalAXDepthIsSanitizedAndAttachedToFailure(t *testing.T) {
	for _, tc := range []struct {
		depth int
		want  int
	}{{-1, 0}, {0, 0}, {37, 37}, {513, 512}} {
		if got := (DeliveryDiagnostic{AXDepth: tc.depth}).Sanitized().AXDepth; got != tc.want {
			t.Errorf("Sanitized AXDepth(%d) = %d, want %d", tc.depth, got, tc.want)
		}
	}
	for _, reason := range []string{"secure_event", "secure_field", "protected_content", "protection_missing",
		"protection_invalid", "path_cycle", "path_invalid", "path_limit", "secure_input"} {
		if got := (DeliveryDiagnostic{Reason: reason}).Sanitized().Reason; got != reason {
			t.Errorf("Sanitized reason %q = %q", reason, got)
		}
	}
	state := snapshot{directFinal: true, directFinalAXDepth: 43}
	diagnostic := DeliveryDiagnostics(annotateDirectFinalError(ErrProtectionUnknown, state, "capture", "capture_focus", ""))
	if diagnostic.AXDepth != 43 {
		t.Fatalf("failure receipt lost observed AX depth: %+v", diagnostic)
	}
}

func TestDirectCaptureCheckRetryReceiptCountsInjectedCannotComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		base := &nativeAPI{
			setMessagingTimeout: func(uintptr, float32) int32 { return axErrorSuccess },
			copyAttributeValue: func(uintptr, uintptr, *uintptr) int32 {
				calls++
				time.Sleep(2 * time.Millisecond)
				return axErrorCannotComplete
			},
		}
		api := budgetDirectFinalAX(base, 250*time.Millisecond)
		state := snapshot{directFinal: true, directFinalStep: "capture_check", axTimeout: 250 * time.Millisecond,
			directFinalDeadline: api.directDeadline}
		finish := beginDirectCaptureCheck(api, &state)
		directCaptureCheckStep(api, "focus")
		initial := nativeAXError("synthetic initial read", axErrorCannotComplete)
		time.Sleep(40 * time.Millisecond)
		err := retryPasteResponderRead(api, &state, initial, func() error {
			return nativeAXError("synthetic refetch read", api.copyAttributeValue(1, 2, nil))
		})
		err = finish(err)
		receipt := DeliveryDiagnostics(annotateDirectFinalError(err, state, "capture", "capture_focus", "pid_paste"))
		if calls != 1 || !receipt.HasRejection || receipt.Step != "capture_check" || receipt.FocusRefetches != 1 ||
			receipt.FirstAXCode != axErrorCannotComplete || receipt.LastAXCode != axErrorCannotComplete ||
			receipt.CaptureCheckStep != "focus" || receipt.CaptureCheckReject != "lookup_failed" ||
			receipt.CaptureCheckAXCalls != 2 || receipt.CaptureCheckSlowestMS < 1 ||
			receipt.CaptureCheckStartRemainingMS != 210 {
			t.Fatalf("injected -25204 receipt: calls=%d %+v err=%v", calls, receipt, err)
		}
	})
}

func TestDirectWritePhasesKeepBothKeysAndOneSetter(t *testing.T) {
	for _, kind := range []string{"blocked", "pair", "setter"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := nativeAPI{
					eventPostToPID:      func(int32, uintptr) { time.Sleep(13 * time.Microsecond) },
					setAttributeValue:   func(uintptr, uintptr, uintptr) int32 { time.Sleep(11 * time.Microsecond); return axErrorSuccess },
					setMessagingTimeout: func(uintptr, float32) int32 { return axErrorSuccess },
				}
				s := snapshot{directFinal: true, directFinalDeadline: time.Now().Add(500 * time.Millisecond), directFinalLive: &snapshot{}}
				api := resumeDirectFinalAX(&base, s)
				time.Sleep(20 * time.Millisecond)
				want := WriteTiming{Measured: true, PrepareUS: 20000}
				switch kind {
				case "pair":
					api.eventPostToPID(10, 1)
					api.eventPostToPID(10, 2)
					time.Sleep(250 * time.Millisecond)
					want.CallUS, want.FinishUS = 26, 250000
				case "setter":
					api.setAttributeValue(1, 1, 1)
					time.Sleep(time.Millisecond)
					api.setAttributeValue(1, 2, 3)
					want.CallUS, want.FinishUS = 11, 1011
				}
				s.recordDirectWrite(api, "")
				if s.directTiming != want || s.directFinalLive.directTiming != want || s.directFinalSent != (kind != "blocked") {
					t.Fatalf("timing=%+v live=%+v sent=%t", s.directTiming, s.directFinalLive.directTiming, s.directFinalSent)
				}
			})
		})
	}
}

func TestDirectCompletedClickIsDistinctFromPointerActivity(t *testing.T) {
	start := pointerCounts{8, 8, 1}
	base := [2]uint32{20, 12}
	for _, tc := range []struct {
		name  string
		now   pointerCounts
		input [2]uint32
		want  bool
	}{
		{"wheel_or_motion", start, base, false},
		{"left_down_only", pointerCounts{9, 8, 1}, [2]uint32{20, 13}, false},
		{"click", pointerCounts{9, 9, 1}, [2]uint32{20, 13}, true},
		{"last_of_two", pointerCounts{10, 10, 1}, [2]uint32{20, 14}, true},
		{"drag", pointerCounts{9, 9, 2}, [2]uint32{20, 13}, false},
		{"right_click", start, [2]uint32{20, 13}, false},
		{"mixed_buttons", pointerCounts{9, 9, 1}, [2]uint32{20, 14}, false},
		{"typing", pointerCounts{9, 9, 1}, [2]uint32{22, 13}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.now.completedSince(start, tc.input, base) != tc.want {
				t.Fatalf("expected completed=%v", tc.want)
			}
		})
	}
}

func TestDirectClickReceiptSurvivesSanitizing(t *testing.T) {
	d := DeliveryDiagnostic{HasRejection: true, FollowedClick: true, ObservedClick: true, ObservedScroll: true}
	if got := d.Sanitized().Sanitized(); !got.FollowedClick || !got.ObservedClick || !got.ObservedScroll {
		t.Fatal("pointer evidence was discarded")
	}
	d.Sent = true
	if got := d.Sanitized(); got.ObservedScroll || got.ObservedClick || !got.FollowedClick {
		t.Fatal("post-send pointer change in receipt")
	}
}
