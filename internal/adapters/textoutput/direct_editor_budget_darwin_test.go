//go:build darwin

package textoutput

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"mimac.local/mimac/internal/testutil"
)

// A four-level responder with a real CFRange and no selected-text setter.
// Charge only cross-process reads, not local bookkeeping. No events are posted.
func TestDirectEditorPasteBudget(t *testing.T) {
	native, err := loadNativeAPI()
	testutil.NoError(t, err)
	pid, err := frontmostProcessID()
	if err != nil || !externalPasteApplication(pid) {
		t.Skip("needs a regular foreground process for process identity")
	}
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"slow", nil}, {"refetched", nil}, {"moved", ErrSelectionChanged}, {"secure", ErrSecureInput},
		{"protected_parent_before_borrow", ErrSecureInput}, {"protected_parent_before_post", ErrSecureInput},
		{"changed_window_before_post", ErrFocusedWindowChanged},
		{"changed_focus_before_borrow", ErrFocusedElementChanged},
		{"changed_focus_before_post", ErrFocusedElementChanged},
		{"changed_selection_before_post", ErrSelectionChanged},
		{"selection_during_borrow_walk", ErrSelectionChanged},
		{"selection_during_post_walk", ErrSelectionChanged},
		{"protected_during_post_walk", ErrSecureInput},
		{"invalid_parent_hint", ErrProtectionUnknown},
		{"stale_parent_hint", nil},
		{"reparented_protected", ErrSecureInput},
		{"input_same", nil}, {"input_drift", ErrSelectionChanged}, {"input_second", ErrTargetChanged},
		{"input_during_walk", ErrTargetChanged}, {"input_protected", ErrSecureInput},
		{"expired", context.DeadlineExceeded},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := *native
				nativeRuntime.api = &base
				defer func() { nativeRuntime.api = native }()
				str := func(s string) uintptr {
					v, err := base.makeString(s)
					testutil.NoError(t, err)
					t.Cleanup(func() { base.cfRelease(v) })
					return v
				}
				app, win, parent, leaf := str("app"), str("window"), str("parent"), str("editor")
				other := str("second-editor")
				roles := map[uintptr]uintptr{app: str("AXApplication"), win: str("AXWindow"), parent: str("AXGroup"), leaf: str("AXTextArea"), other: str("AXTextArea")}
				parents := map[uintptr]uintptr{win: app, parent: win, leaf: parent}
				unsupportedCode := axErrorAttrUnsupported
				missing := base.axValueCreate(5, unsafe.Pointer(&unsupportedCode))
				defer base.cfRelease(missing)
				rng := nativeRange{location: 2, length: 1}
				selection := base.axValueCreate(axValueCFRange, unsafe.Pointer(&rng))
				defer base.cfRelease(selection)
				rng.location++
				moved := base.axValueCreate(axValueCFRange, unsafe.Pointer(&rng))
				defer base.cfRelease(moved)
				base.isProcessTrusted = func() uint8 { return 1 }
				base.isSecureEventInputOn = func() uint8 { return 0 }
				base.preflightPostEvent = func() bool { return true }
				var presses uint32
				base.eventCounter = func(_ int32, typ uint32) uint32 {
					if typ == 10 {
						return presses
					}
					return 0
				}
				base.createApplication = func(int32) uintptr { return base.cfRetain(app) }
				base.getPID = func(_ uintptr, out *int32) int32 { *out = pid; return 0 }
				base.setMessagingTimeout = func(uintptr, float32) int32 { return 0 }
				base.axElementGetTypeID = base.cfStringGetTypeID
				base.isAttributeSettable = func(uintptr, uintptr, *uint8) int32 { return 0 }
				base.copyParameterizedNames = func(uintptr, *uintptr) int32 { return axErrorAttrUnsupported }
				base.copyAttributeValue = func(_, a uintptr, out *uintptr) int32 {
					switch {
					case base.stringEquals(a, "AXFocusedUIElement"):
						*out = base.cfRetain(leaf)
						return 0
					case base.stringEquals(a, "AXRole"):
						*out = base.cfRetain(roles[leaf])
						return 0
					case base.stringEquals(a, "AXWindow"):
						*out = base.cfRetain(win)
						return 0
					case base.stringEquals(a, "AXSelectedTextRange"):
						return axErrorInvalidUIElement
					}
					return axErrorAttrUnsupported
				}
				phase := "capture"
				calls, leaves := 0, 0
				movedDuringWalk, protectedDuringWalk := false, false
				base.copyMultiple = func(e, attrs uintptr, _ uint32, out *uintptr) int32 {
					calls++
					if tc.mode == "slow" {
						if calls == 6 {
							time.Sleep(52 * time.Millisecond)
						} else {
							time.Sleep(35 * time.Millisecond)
						}
					}
					if e == parent {
						if phase == "before_borrow" && tc.mode == "input_during_walk" {
							presses++
						}
						if tc.mode == "stale_parent_hint" && phase == "before_post" {
							parents[leaf] = win
							return axErrorInvalidUIElement
						}
						if tc.mode == "reparented_protected" && phase == "before_post" {
							parents[leaf] = other
							parents[other] = win
						}
						if phase == "before_borrow" && tc.mode == "selection_during_borrow_walk" || phase == "before_post" && tc.mode == "selection_during_post_walk" {
							movedDuringWalk = true
						}
						if phase == "before_post" && tc.mode == "protected_during_post_walk" {
							protectedDuringWalk = true
						}
					}
					if e == leaf {
						leaves++
						if tc.mode == "refetched" && leaves == 1 {
							return axErrorInvalidUIElement
						}
					}
					n := base.cfArrayGetCount(attrs)
					*out = base.cfArrayCreateMutable(0, n, base.arrayCallbacks)
					for i := int64(0); i < n; i++ {
						a := base.cfArrayGetValueAtIndex(attrs, i)
						v := missing
						switch {
						case base.stringEquals(a, "AXRole"):
							v = roles[e]
						case base.stringEquals(a, "AXParent") && parents[e] != 0:
							v = parents[e]
							if tc.mode == "invalid_parent_hint" && e == leaf && leaves == 2 {
								v = base.cfBooleanTrue
							}
						case base.stringEquals(a, "AXFocusedWindow"), base.stringEquals(a, "AXWindow"):
							v = win
							if tc.mode == "changed_window_"+phase && e == app {
								v = other
							}
						case base.stringEquals(a, "AXFocusedUIElement"):
							v = leaf
							if tc.mode == "changed_focus_"+phase {
								v = other
							}
						case base.stringEquals(a, "AXFocused"), base.stringEquals(a, "AXEnabled"), base.stringEquals(a, "AXFrontmost"), base.stringEquals(a, "AXIsEditable"):
							v = base.cfBooleanTrue
						case base.stringEquals(a, "AXReadOnly"):
							v = base.cfBooleanFalse
						case base.stringEquals(a, "AXContainsProtectedContent"):
							v = base.cfBooleanFalse
							if e == other && tc.mode == "reparented_protected" || e == leaf && (protectedDuringWalk || leaves == 2 && tc.mode == "secure") || e == parent && (tc.mode == "protected_parent_"+phase || phase == "before_borrow" && tc.mode == "input_protected") {
								v = base.cfBooleanTrue
							}
						case base.stringEquals(a, "AXSelectedTextRange"):
							v = selection
							if movedDuringWalk || phase == "before_borrow" && tc.mode == "input_drift" || tc.mode == "moved" && leaves == 2 || tc.mode == "changed_selection_"+phase {
								v = moved
							}
						}
						base.cfArrayAppendValue(*out, v)
					}
					return 0
				}
				run := func() error {
					s, err := (systemNative{}).capture(t.Context(), captureRequest{pid: pid, ownedText: true, directFinal: true, finalDelivery: true, axTimeout: directFinalAXBudget})
					if err != nil {
						return err
					}
					defer func() { testutil.NoError(t, (systemNative{}).close(s)) }()
					if s.directFinalRoute != "pid_paste" || s.directFinalRole != "editor" || s.selection == 0 || s.directFinalAXDepth != 4 {
						t.Fatal("wrong responder", s.directFinalRoute, s.directFinalRole, s.directFinalAXDepth)
					}
					if tc.mode == "expired" {
						time.Sleep(directFinalAXBudget)
					}
					if tc.mode == "slow" {
						// A queued completion shares the same deadline.
						time.Sleep(75 * time.Millisecond)
					}
					api := resumeDirectFinalAX(&base, s)
					for _, step := range []string{"before_borrow", "before_post"} {
						phase, s.directFinalStep = step, step
						if tc.mode == "input_second" || step == "before_borrow" && (tc.mode == "input_same" || tc.mode == "input_drift" || tc.mode == "input_protected") {
							presses++
						}
						if err := confirmPasteResponder(api, &s, "test"); err != nil {
							return err
						}
					}
					return nil
				}
				start := time.Now()
				err := run()
				t.Logf("phase=%s batches=%d elapsed=%s err=%v", phase, calls, time.Since(start), err)
				if tc.mode == "selection_during_borrow_walk" && phase != "before_borrow" {
					t.Error("movement was not detected before borrowing")
				}
				if tc.mode == "slow" && (calls > 14 || phase != "before_post" || time.Since(start) >= 600*time.Millisecond) {
					t.Errorf("slow editor exceeded its original budget or skipped the last gate")
				}
				if !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
			})
		})
	}
}

// A slow read must not turn expired AX work into a valid paste or give
// an unpinned responder a longer lifetime. No system clipboard access.
func TestDirectPasteSnapshotBudget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		want     error
		rechecks int
	}{
		{"stable", nil, 1}, {"expired_before_read", context.DeadlineExceeded, 0}, {"expired_read", context.DeadlineExceeded, 0},
		{"weak", context.DeadlineExceeded, 0}, {"missing_counter", context.DeadlineExceeded, 0}, {"missing_range", context.DeadlineExceeded, 0},
		{"revoked", ErrTargetChanged, 0}, {"input_changed", ErrTargetChanged, 0}, {"live_conflict", ErrSelectionChanged, 1},
		{"recheck_expires", context.DeadlineExceeded, 1}, {"short", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := &nativeAPI{eventCounter: func(int32, uint32) uint32 { return 0 }}
				api.directDeadline = time.Now().Add(directFinalAXBudget)
				state := snapshot{directFinalDeadline: api.directDeadline, directFinalRole: "editor", element: 4, selection: 5, directFinal: true}
				state.directFinalLive = &snapshot{}
				time.Sleep(350 * time.Millisecond)
				elapsed := 410 * time.Millisecond
				switch tc.name {
				case "short":
					elapsed = time.Millisecond
				case "expired_before_read":
					time.Sleep(250 * time.Millisecond)
				case "expired_read":
					elapsed = directFinalAXBudget
				case "weak":
					state.directPasteOnly = true
				case "missing_counter":
					api.eventCounter = nil
				case "missing_range":
					state.selection = 0
				case "revoked":
					api.directGuard = &ClipboardGuard{allowed: func() bool { return false }}
				case "input_changed":
					api.directInput[0] = 1
				}
				began := time.Now()
				time.Sleep(elapsed)
				rechecks := 0
				board := &pasteBoardFixture{}
				tx := &pasteTransaction{}
				checks := pasteChecks{
					beforeSnapshot: func() error { return nil },
					afterSnapshot:  func(time.Time, time.Duration) error { return checkPasteSnapshot(api, &state, began, elapsed) },
				}
				// Stop just before replacement to verify the gate order.
				stop := errors.New("commit gate verified")
				err := tx.runWithReadWaitGuarded(board, "text", false, func() error {
					rechecks++
					if tc.name == "live_conflict" {
						return ErrSelectionChanged
					}
					if tc.name == "recheck_expires" {
						time.Sleep(250 * time.Millisecond)
					}
					if err := checkDirectFinalBudget(api); err != nil {
						return err
					}
					return stop
				}, func() error { t.Fatal("posted"); return nil }, nil, checks)
				if errors.Is(err, stop) {
					err = nil
				}
				if board.count != 0 {
					t.Fatal("failed preflight mutated the board")
				}
				if !errors.Is(err, tc.want) || rechecks != tc.rechecks {
					t.Fatalf("rechecks=%d err=%v", rechecks, err)
				}
				if err == nil && (time.Until(api.directDeadline) != 250*time.Millisecond || state.directFinalDeadline != api.directDeadline || state.directFinalLive.directFinalDeadline != api.directDeadline) {
					t.Fatal("lost original remaining budget")
				}
			})
		})
	}
}
