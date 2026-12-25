//go:build darwin

package textoutput

import (
	"errors"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"

	"mimac.local/mimac/internal/testutil"
)

// Only the synthetic opaque editor has unstable AX wrappers. The app, focused
// window, protection, pasteboard, key pair and DOM oracle are real.
func runResponderMatrix(t *testing.T, pid int32, command func(*testing.T, string, string) matrixResult, text string) {
	for _, mode := range []string{"dom_rewrap", "strict_unicode", "no_root", "wrapper_root", "expired", "readonly", "protected_read_failed", "copy", "focus_twice", "focus_then_deny", "background", "no_window", "input_changed", "after_borrow", "anchor_failed", "window_failed_once", "unicode_fallback"} {
		t.Run("direct_responder_"+mode, func(t *testing.T) {
			board, initial := seedMatrixPasteboard(t)
			command(t, "reset", "opaque")
			waitForMatrixDOMFocus(t, pid, "opaque")
			base, err := loadNativeAPI()
			testutil.NoError(t, err)
			leaf, owner, err := focusedElement(base, pid)
			if err != nil || owner != pid {
				t.Fatal(err)
			}
			defer base.cfRelease(leaf)
			api := *base
			nativeRuntime.api = &api
			defer func() { nativeRuntime.api = base }()
			reads, posts, windows := 0, 0, 0
			var requested, replaced [2]bool
			beforeRewrap := board.changeCount()
			var copyGeneration int
			newCopy := []pasteboardItem{{{kind: pasteTextType, data: []byte("fixture concurrent copy")}}}
			defer func() {
				if copyGeneration != 0 && board.changeCount() == copyGeneration {
					if _, err := board.replace(copyGeneration, initial); err != nil {
						t.Error(err)
					}
				}
			}()
			api.eventPostToPID = func(p int32, event uintptr) { posts++; base.eventPostToPID(p, event) }
			api.cfEqual = func(a, b uintptr) uint8 {
				if (mode == "no_root" || mode == "wrapper_root" || mode == "unicode_fallback") && base.cfEqual(a, leaf) != 0 && base.cfEqual(b, leaf) != 0 {
					return 0
				}
				return base.cfEqual(a, b)
			}
			var priorFocus *snapshot
			var absentParent uintptr
			if mode == "no_window" {
				missing := axErrorAttrUnsupported
				absentParent = base.axValueCreate(5, unsafe.Pointer(&missing))
				if absentParent == 0 {
					t.Fatal("missing AX error fixture")
				}
				defer base.cfRelease(absentParent)
			}
			api.copyMultiple = func(e, attrs uintptr, opts uint32, out *uintptr) int32 {
				if base.cfEqual(e, leaf) == 0 {
					return base.copyMultiple(e, attrs, opts, out)
				}
				if reads >= 3 && mode == "protected_read_failed" {
					return axErrorCannotComplete
				}
				code := base.copyMultiple(e, attrs, opts, out)
				hideParent := mode == "no_window" && priorFocus != nil
				if code == 0 && (hideParent || (reads >= 3 && mode == "readonly") || mode == "focus_then_deny") {
					values := *out
					defer base.cfRelease(values)
					n := base.cfArrayGetCount(values)
					*out = base.cfArrayCreateMutable(0, n, base.arrayCallbacks)
					for i := int64(0); i < n; i++ {
						value := base.cfArrayGetValueAtIndex(values, i)
						attr := base.cfArrayGetValueAtIndex(attrs, i)
						if hideParent && base.stringEquals(attr, "AXParent") {
							value = absentParent
						} else if !hideParent && base.stringEquals(attr, "AXReadOnly") {
							value = base.cfBooleanTrue
						}
						base.cfArrayAppendValue(*out, value)
					}
				}
				return code
			}
			api.copyAttributeValue = func(e, a uintptr, v *uintptr) int32 {
				if base.stringEquals(a, "AXFocusedUIElement") {
					reads++
					if mode == "dom_rewrap" && priorFocus != nil {
						// A real AX retry is still part of the same clipboard phase.
						// Never inject another replacement or an AX error on that read.
						phase := 0
						if board.changeCount() != beforeRewrap {
							phase = 1
						}
						if !requested[phase] {
							requested[phase] = true
							start := time.Now()
							if command(t, "rewrap", "opaque").Web["focused"] != "opaque" {
								t.Error("DOM lost focus")
							}
							t.Logf("DOM replacement %d acknowledged after %s, remaining %s", phase+1, time.Since(start), time.Until(priorFocus.directFinalDeadline))
						}
						code := base.copyAttributeValue(e, a, v)
						if code == 0 && *v != 0 {
							replaced[phase] = base.cfEqual(*v, priorFocus.element) == 0
						}
						return code
					}
					if mode == "focus_twice" {
						if reads == 1 {
							return axErrorInvalidUIElement
						}
						return axErrorCannotComplete
					}
					if mode == "focus_then_deny" && reads == 1 {
						return axErrorCannotComplete
					}
					if mode == "after_borrow" && reads == 4 {
						return axErrorInvalidUIElement
					}
					if mode == "copy" && reads == 4 {
						pending := finalPasteTransaction.pending
						if pending == nil || !board.owns(pending.count, pending.lease) {
							t.Fatal("missing borrowed lease")
						}
						copyGeneration, err = board.replace(pending.count, newCopy)
						testutil.NoError(t, err)
					}
				}
				if mode == "dom_rewrap" {
					return base.copyAttributeValue(e, a, v)
				}
				if mode == "background" && reads >= 3 && base.stringEquals(a, "AXFrontmost") {
					*v = base.cfBooleanFalse
					return 0
				}
				if base.stringEquals(a, "AXFocusedWindow") {
					windows++
					if mode == "anchor_failed" || mode == "window_failed_once" && windows == 2 {
						return axErrorCannotComplete
					}
				}
				if mode == "strict_unicode" && base.stringEquals(a, "AXSelectedTextMarkerRange") {
					return axErrorAttrUnsupported
				}
				if base.cfEqual(e, leaf) != 0 {
					if mode == "strict_unicode" && base.stringEquals(a, "AXSelectedTextRange") {
						return axErrorAttrUnsupported
					}
					if base.stringEquals(a, "AXEditableAncestor") {
						if mode == "wrapper_root" {
							root, _, err := focusedElement(base, pid)
							if err != nil {
								return axErrorCannotComplete
							}
							*v = root
							return 0
						}
						return axErrorAttrUnsupported
					}
					if reads >= 3 && mode == "protected_read_failed" && base.stringEquals(a, "AXContainsProtectedContent") {
						return axErrorCannotComplete
					}
					if (reads >= 3 && mode == "readonly" || mode == "focus_then_deny") && base.stringEquals(a, "AXReadOnly") {
						*v = base.cfBooleanTrue
						return 0
					}
				}
				return base.copyAttributeValue(e, a, v)
			}
			d, err := CaptureDirectFinalDeliveryTarget()
			if mode == "focus_twice" || mode == "focus_then_deny" || mode == "anchor_failed" {
				if d != nil {
					d.Close()
					t.Fatal("accepted unsafe capture")
				}
				dg := DeliveryDiagnostics(err)
				if err == nil || !dg.HasRejection || posts != 0 || dg.Sent {
					t.Fatal(err, dg)
				}
				switch mode {
				case "focus_twice":
					if reads != 2 || dg.FocusRefetches != 1 || dg.RefetchAdopted || dg.FirstAXCode != -25202 || dg.LastAXCode != -25204 {
						t.Fatal(dg)
					}
				case "focus_then_deny":
					if reads != 2 || dg.FocusRefetches != 1 || !dg.RefetchAdopted || dg.FirstAXCode != -25204 || dg.Reason != "readonly_true" {
						t.Fatal(dg)
					}
				case "anchor_failed":
					if reads != 0 || windows != 1 || dg.RefetchSkip != "no_anchor" || dg.FocusRefetches != 0 {
						t.Fatal(dg)
					}
				}
				assertMatrixClipboard(t, board, initial)
				t.Logf("capture blocked, reads=%d posts=%d diagnostic=%+v", reads, posts, dg)
				return
			}
			if err != nil {
				t.Fatal("capture", err)
			}
			defer d.Close()
			priorFocus = &d.target.snapshot
			if mode == "strict_unicode" {
				// An unsnapshotable pasteboard must not turn a newly adopted
				// responder into a target for the stricter Unicode transport.
				api.isAttributeSettable = func(uintptr, uintptr, *uint8) int32 { return axErrorAttrUnsupported }
				api.eventPostToPID = func(int32, uintptr) { posts++ }
				types := objc.ID(objc.GetClass("NSFilePromiseReceiver")).Send(objc.RegisterName("readableDraggedTypes"))
				promise := cstrings.NSStringToString(types.Send(objc.RegisterName("firstObject")))
				gen, err := board.replace(board.changeCount(), []pasteboardItem{{{kind: promise, data: []byte("synthetic")}}})
				testutil.NoError(t, err)
				defer func() {
					if _, err := board.replace(gen, initial); err != nil {
						t.Error(err)
					}
				}()
				command(t, "same_range", "input")
				waitForMatrixDOMFocus(t, pid, "input")
				_, err = d.InsertFinal(text, false)
				if !errors.Is(err, ErrClipboardSnapshotUnavailable) || posts != 0 || board.changeCount() != gen {
					t.Fatal("unexpected Unicode fallback", posts, err)
				}
				t.Log("changed responder + file promise: no fallback event")
				return
			}
			if mode == "expired" {
				d.target.snapshot.directFinalDeadline = d.target.snapshot.directFinalDeadline.Add(-time.Second)
			}
			if mode == "input_changed" {
				d.target.snapshot.directInput[0]++
			}
			if mode == "no_window" {
				api.copyAttributeValue = func(e, a uintptr, v *uintptr) int32 {
					if base.cfEqual(e, leaf) != 0 && (base.stringEquals(a, "AXWindow") || base.stringEquals(a, "AXParent")) {
						return axErrorAttrUnsupported
					}
					return base.copyAttributeValue(e, a, v)
				}
			}
			if mode == "unicode_fallback" {
				d.target.snapshot.unicodeText = true
				d.target.snapshot.directFinalRoute = "unicode_event"
				api.eventGetUnicode = func(_ uintptr, _ uint64, count *uint64, _ *uint16) { *count = 0 }
			}
			before := board.changeCount()
			_, err = d.InsertFinal(text, false)
			after := command(t, "snapshot", "opaque")
			dg := DeliveryDiagnostics(err)
			if mode == "copy" {
				if copyGeneration == 0 || !errors.Is(err, ErrClipboardChanged) || posts != 0 || after.Web["keyCount"] != "0" || after.Web["pasteCount"] != "0" || after.Web["opaque"] != matrixValue("opaque", "old") {
					t.Fatal("copy not respected", err)
				}
				assertMatrixClipboard(t, board, newCopy)
				t.Log("concurrent copy preserved; 0 keys and 0 pastes")
				return
			}
			wantReads := 4
			if mode == "after_borrow" || mode == "window_failed_once" {
				wantReads++
				if dg.FocusRefetches != 1 || !dg.RefetchAdopted {
					t.Fatal(dg)
				}
			}
			if mode == "dom_rewrap" {
				if replaced != [2]bool{true, true} {
					t.Fatal("changed AX identities", replaced, err, dg)
				}
				if dg.FocusRefetches != 0 {
					if !dg.RefetchAdopted || dg.FirstAXCode != -25202 && dg.FirstAXCode != -25204 {
						t.Fatal(dg)
					}
					wantReads++
					t.Logf("transient focus recovery %+v", dg)
				}
			}
			ok := mode == "dom_rewrap" || mode == "no_root" || mode == "wrapper_root" || mode == "after_borrow" || mode == "window_failed_once" || mode == "unicode_fallback"
			if ok {
				if !errors.Is(err, ErrSentUnverified) || !dg.Sent || dg.HasRejection || dg.FinalTransport != "pid_paste" || posts != 2 || reads != wantReads || after.Web["opaque"] != matrixValue("opaque", text) || after.Web["pasteCount"] != "1" || after.Web["keyCount"] != "1" || after.Other != "untouched" {
					t.Fatalf("reads=%d posts=%d err=%v web=%v", reads, posts, err, after.Web)
				}
			} else if err == nil || posts != 0 || after.Web["keyCount"] != "0" || after.Web["pasteCount"] != "0" || after.Web["opaque"] != matrixValue("opaque", "old") || board.changeCount() != before {
				t.Fatalf("negative: reads=%d posts=%d err=%v", reads, posts, err)
			}
			assertMatrixClipboard(t, board, initial)
			if mode == "no_window" && !errors.Is(err, ErrFocusedWindowChanged) {
				t.Fatal("missing window evidence", err)
			}
			if mode == "background" && !errors.Is(err, ErrTargetChanged) {
				t.Fatal("background app not rejected", err)
			}
			if mode == "protected_read_failed" && (reads != 4 || dg.RefetchAdopted || dg.FocusRefetches != 1) {
				t.Fatal(dg)
			}
			if mode == "expired" && (dg.RefetchSkip != "expired" || dg.FocusRefetches != 0) {
				t.Fatal(dg)
			}
			t.Logf("focus reads=%d posted events=%d keys=%s pastes=%s result=%s remaining_ms=%d", reads, posts, after.Web["keyCount"], after.Web["pasteCount"], DictationDeliveryStatus(err), dg.RemainingMS)
		})
	}
}

// Force the synthetic input to advertise no selected-text setter. The second
// real input uses the identical range so only field identity can stop paste.
func runSameRangeMatrix(t *testing.T, pid int32, command func(*testing.T, string, string) matrixResult, text string) {
	board, initial := seedMatrixPasteboard(t)
	command(t, "reset", "input")
	waitForMatrixDOMFocus(t, pid, "input")
	base, err := loadNativeAPI()
	testutil.NoError(t, err)
	api := *base
	api.isAttributeSettable = func(e, a uintptr, v *uint8) int32 {
		if base.stringEquals(a, "AXSelectedText") {
			return axErrorAttrUnsupported
		}
		return base.isAttributeSettable(e, a, v)
	}
	posts := 0
	api.eventPostToPID = func(int32, uintptr) { posts++ }
	nativeRuntime.api = &api
	defer func() { nativeRuntime.api = base }()
	d, err := CaptureDirectFinalDeliveryTarget()
	testutil.NoError(t, err)
	defer d.Close()
	state := d.target.snapshot
	if state.directFinalRoute != "pid_paste" || state.selection == 0 {
		t.Fatal("missing paste range")
	}
	command(t, "same_range", "other")
	waitForMatrixDOMFocus(t, pid, "other")
	other, owner, err := focusedElement(base, pid)
	if err != nil || owner != pid {
		t.Fatal(err)
	}
	defer base.cfRelease(other)
	r, err := selectedRangeIfAvailable(base, other, false)
	testutil.NoError(t, err)
	defer base.cfRelease(r)
	if base.cfEqual(r, state.selection) == 0 || base.cfEqual(other, state.element) != 0 {
		t.Fatal("need different field with same range")
	}
	count := board.changeCount()
	_, err = d.InsertFinal(text, false)
	after := command(t, "snapshot", "other")
	if !errors.Is(err, ErrFocusedElementChanged) || posts != 0 || after.Other != "untouched" || after.Web["input"] != matrixValue("input", "old") || after.Web["pasteCount"] != "0" || after.Web["keyCount"] != "0" || board.changeCount() != count {
		t.Fatal("same-range switch", posts, err)
	}
	assertMatrixClipboard(t, board, initial)
	t.Log("different live field with equal range, zero events and unchanged clipboard")
}

func runNativeResponderGuards(t *testing.T, command func(*testing.T, string, string) matrixResult) {
	for _, mode := range []string{"cross_window", "terminal_control", "selection_changed"} {
		t.Run(mode, func(t *testing.T) {
			board, original := seedMatrixPasteboard(t)
			fixture := "textview"
			if mode == "cross_window" {
				fixture = "window"
			}
			command(t, "reset", fixture)
			base, err := loadNativeAPI()
			testutil.NoError(t, err)
			api := *base
			if mode == "terminal_control" {
				// Exercise a real multiline responder without ever targeting a shell.
				api.bundleID = func(int32) (string, bool) { return "com.apple.Terminal", true }
			}
			api.isAttributeSettable = func(e, a uintptr, v *uint8) int32 {
				if base.stringEquals(a, "AXSelectedText") {
					return axErrorAttrUnsupported
				}
				return base.isAttributeSettable(e, a, v)
			}
			posts := 0
			api.eventPostToPID = func(int32, uintptr) { posts++ }
			nativeRuntime.api = &api
			defer func() { nativeRuntime.api = base }()
			d, err := CaptureDirectFinalDeliveryTarget()
			testutil.NoError(t, err)
			defer d.Close()
			if d.target.snapshot.directFinalRoute != "pid_paste" {
				t.Fatalf("route %s", d.target.snapshot.directFinalRoute)
			}
			count := board.changeCount()
			text := "fixture"
			want := ErrFocusedWindowChanged
			switch mode {
			case "cross_window":
				command(t, "focus", "textview")
			case "terminal_control":
				text += "\n"
				want = ErrUnsupportedText
			case "selection_changed":
				command(t, "selection", "textview")
				want = ErrSelectionChanged
			}
			_, err = d.InsertFinal(text, false)
			after := command(t, "snapshot", "textview")
			if !errors.Is(err, want) || posts != 0 || after.WindowEditor != (windowEditorResult{}) || after.value("textview") != "L|old|R" || board.changeCount() != count {
				t.Fatalf("guard %s posts=%d err=%v", mode, posts, err)
			}
			assertMatrixClipboard(t, board, original)
			t.Logf("%s: unchanged text and clipboard, zero events", mode)
		})
	}
}

// Exercise the first real input and consecutive PID pastes in the fresh
// browser. Delays model AX latency and a queued owner, never retry a write.
func runDirectBudgetMatrix(t *testing.T, pid int32, command func(*testing.T, string, string) matrixResult, text string) {
	for _, mode := range []string{"input", "opaque", "consecutive", "slow"} {
		if !t.Run("direct_budget_"+mode, func(t *testing.T) {
			kind := "opaque"
			if mode == "input" {
				kind = "input"
			}
			command(t, "reset", kind)
			board, initial := seedMatrixPasteboard(t)
			base, err := loadNativeAPI()
			testutil.NoError(t, err)
			api := *base
			nativeRuntime.api = &api
			defer func() { nativeRuntime.api = base }()
			var calls, posts, singles, batches int
			api.copyMultiple = func(e, a uintptr, opts uint32, out *uintptr) int32 {
				batches++
				return base.copyMultiple(e, a, opts, out)
			}
			api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				singles++
				return base.copyAttributeValue(e, a, out)
			}
			started := time.Now()
			phase := "capture"
			mark := func(next string) {
				t.Logf("%s elapsed=%s AX timeout setups=%d singles=%d batches=%d events=%d", phase, time.Since(started), calls, singles, batches, posts)
				phase, started, calls, singles, batches = next, time.Now(), 0, 0, 0
			}
			api.setMessagingTimeout = func(e uintptr, s float32) int32 {
				calls++
				if mode == "slow" && calls%4 == 0 {
					time.Sleep(2 * time.Millisecond)
				}
				return base.setMessagingTimeout(e, s)
			}
			api.preflightPostEvent = func() bool {
				if kind == "opaque" && phase == "before_borrow" {
					mark("borrow_and_before_post")
				}
				return base.preflightPostEvent()
			}
			api.eventPostToPID = func(p int32, ev uintptr) {
				if p != pid {
					t.Fatal("wrong PID")
				}
				if posts == 0 {
					mark("consumption")
				}
				posts++
				base.eventPostToPID(p, ev)
			}
			d, err := CaptureDirectFinalDeliveryTarget()
			mark("owner_wait")
			if err != nil {
				t.Fatal(err, DeliveryDiagnostics(err))
			}
			defer d.Close()
			if d.CapturedProcessID() != pid {
				t.Fatal("wrong capture PID")
			}
			if mode == "slow" {
				time.Sleep(65 * time.Millisecond)
			}
			if kind == "opaque" {
				mark("before_borrow")
			} else {
				mark("unicode_check")
			}
			_, err = d.InsertFinal(text, false)
			mark("done")
			dg := DeliveryDiagnostics(err)
			if err == nil {
				dg = d.FinalDiagnostic()
			}
			t.Logf("status=%s diag=%+v", DictationDeliveryStatus(err), dg)
			after := command(t, "snapshot", kind)
			assertMatrixClipboard(t, board, initial)
			if !dg.Sent || dg.FocusRefetches != 0 || err != nil && !errors.Is(err, ErrSentUnverified) || after.Web[kind] != matrixValue(kind, text) || after.Other != "untouched" ||
				kind == "opaque" && (dg.FinalTransport != "pid_paste" || posts != 2 || after.Web["pasteCount"] != "1" || after.Web["keyCount"] != "1") {
				t.Fatalf("replacement failed err=%v keys=%s pastes=%s events=%d", err, after.Web["keyCount"], after.Web["pasteCount"], posts)
			}
			t.Logf("exact replacement; other field unchanged; board restored; keys=%s pastes=%s", after.Web["keyCount"], after.Web["pasteCount"])
		}) {
			t.FailNow()
		}
	}
}

// Reproduces the real production PID-paste budget failures (slow 12-18ms AX IPCs
// on a depth-2 container and long owner_wait before before_post) against a real
// macOS WindowEditor, while locking deterministic cross-process IPC upper bounds.
func runNativeDirectPasteBudgetRegression(t *testing.T, pid int32, command func(*testing.T, string, string) matrixResult, text string) {
	cases := []struct {
		name      string
		ipcDelay  time.Duration
		spikeCall int
		spikeAdd  time.Duration
		ownerWait time.Duration
		lockIPC   bool
	}{
		{name: "ipc_budget_invariant", lockIPC: true},
		{name: "slow_ipc_12ms_spike_18ms", ipcDelay: 12 * time.Millisecond, spikeCall: 6, spikeAdd: 6 * time.Millisecond},
		{name: "slow_ipc_37ms_electron", ipcDelay: 37 * time.Millisecond},
		{name: "owner_wait_140ms_2ms_ipc", ipcDelay: 2 * time.Millisecond, ownerWait: 140 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run("direct_paste_budget/"+tc.name, func(t *testing.T) {
			command(t, "reset", "window")
			board, initial := seedMatrixPasteboard(t)
			base, err := loadNativeAPI()
			testutil.NoError(t, err)
			api := *base
			nativeRuntime.api = &api
			defer func() { nativeRuntime.api = base }()

			var batches, singles, ipcCalls int
			delayIPC := func() {
				ipcCalls++
				if tc.ipcDelay > 0 {
					d := tc.ipcDelay
					if tc.spikeCall > 0 && ipcCalls == tc.spikeCall {
						d += tc.spikeAdd
					}
					time.Sleep(d)
				}
			}
			api.copyMultiple = func(e, a uintptr, opts uint32, out *uintptr) int32 {
				batches++
				delayIPC()
				return base.copyMultiple(e, a, opts, out)
			}
			api.copyAttributeValue = func(e, a uintptr, out *uintptr) int32 {
				singles++
				delayIPC()
				return base.copyAttributeValue(e, a, out)
			}

			d, err := CaptureDirectFinalDeliveryTarget()
			if err != nil {
				t.Fatalf("capture failed: err=%v diag=%+v batches=%d singles=%d", err, DeliveryDiagnostics(err), batches, singles)
			}
			defer d.Close()
			if d.CapturedProcessID() != pid {
				t.Fatalf("captured PID=%d want=%d", d.CapturedProcessID(), pid)
			}
			if tc.ownerWait > 0 {
				time.Sleep(tc.ownerWait)
			}
			_, err = d.InsertFinal(text, false)
			dg := DeliveryDiagnostics(err)
			if err == nil {
				dg = d.FinalDiagnostic()
			}
			after := command(t, "snapshot", "window")
			assertMatrixClipboard(t, board, initial)
			t.Logf("mode=%s batches=%d singles=%d capture_check_ax_calls=%d remaining_ms=%d status=%s err=%v",
				tc.name, batches, singles, dg.CaptureCheckAXCalls, dg.RemainingMS, DictationDeliveryStatus(err), err)
			if !dg.Sent || dg.FinalTransport != "pid_paste" || dg.FocusRefetches != 0 ||
				(err != nil && !errors.Is(err, ErrSentUnverified)) ||
				after.WindowEditor.Text != text || after.WindowEditor.Pastes != 1 || after.Other != "untouched" {
				t.Fatalf("delivery failed: err=%v diag=%+v window=%+v batches=%d singles=%d", err, dg, after.WindowEditor, batches, singles)
			}
			if tc.lockIPC {
				if singles != 0 {
					t.Fatalf("expected 0 unbatched single-attribute AX IPCs on pid_paste, got singles=%d (batches=%d)", singles, batches)
				}
				if batches > 12 {
					t.Fatalf("expected <= 12 batched AX IPCs across 4 pid_paste passes at depth 2, got batches=%d", batches)
				}
				if dg.CaptureCheckAXCalls > 16 {
					t.Fatalf("expected capture_check_ax_calls <= 16 at depth 2, got %d", dg.CaptureCheckAXCalls)
				}
			}
		})
	}
}
