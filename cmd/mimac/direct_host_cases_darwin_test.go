//go:build darwin && mimac_direct_matrix

// [INPUT] 隔离编辑器和按键用例
// [OUTPUT] 核对窗口读取、编辑器角色、滚动同叶、控件原位重建与换框、标记写入、普通光标和选区复读、实际写入、旁路字段和剪贴板
// [POS] 原生编辑器用例和预期结果回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/textoutput"
)

func browserDirectMatrixCases() []matrixCase {
	cases := []matrixCase{
		// The first utterance starts from the saved cold-start dot preference.
		{"offline_dot", "opaque", "opaque", "", false, nil},
		{"last_click", "input", "field2", "move_caret", false, nil},
		{"click_selection", "input", "field2", "same_range", false, textoutput.ErrSelectionChanged},
		{"dom_rewrap", "opaque", "opaque", "rewrap", false, nil},
		{"window_once", "input", "input", "", false, nil},
		{"window_persistent", "input", "input", "", false, textoutput.ErrNativeAX},
		{"window_switch", "input", "field2", "", false, textoutput.ErrFocusedElementChanged},
		{"capture_leaf", "opaque", "opaque", "", false, nil},
		{"capture_parent", "opaque", "opaque", "", false, nil},
		{"lock_gap_caret", "input", "input", "", false, nil},
		{"adopt_gap_caret_borrow", "input", "input", "", false, nil},
		{"adopt_gap_caret_post", "input", "input", "", false, nil},
		{"lock_gap_once", "input", "input", "", false, nil},
		{"lock_gap_persistent", "input", "input", "", false, textoutput.ErrSelectionChanged},
		{"capture_live_switch", "input", "field2", "", false, textoutput.ErrFocusedElementChanged},
		{"opaque", "opaque", "opaque", "", false, nil},
		{"input", "input", "input", "", false, nil},
		{"textarea", "input", "textarea", "", false, nil},
		{"readonly", "opaque", "readonly", "", false, nil},
		{"password", "input", "password", "", false, textoutput.ErrSecureInput},
		{"password_switch", "input", "input", "", false, nil},
		{"password_before_borrow", "opaque", "password", "focus", true, textoutput.ErrSecureInput},
		{"password_after_borrow", "opaque", "password", "borrow", true, textoutput.ErrSecureInput},
		{"keep", "opaque", "opaque", "", true, nil},
		{"new_copy", "opaque", "opaque", "", true, nil},
		{"copy_before_borrow_editor", "input", "input", "", true, nil},
		{"copy_before_borrow_opaque", "opaque", "opaque", "", true, textoutput.ErrClipboardChanged},
		{"secure_keep", "password", "password", "", true, textoutput.ErrSecureInput},
		{"focus_drift", "input", "textarea", "same_range", false, textoutput.ErrFocusedElementChanged},
		{"second_field_same_range", "input", "field2", "same_range", false, textoutput.ErrFocusedElementChanged},
		{"focus_between_batches", "input", "field2", "after_app_batch", false, textoutput.ErrFocusedElementChanged},
	}
	cases = append(cases, browserDirectScrollMatrixCases()...)
	cases = append(cases, []matrixCase{
		{"input_counter_focus_return", "input", "input", "", false, nil},
		// Only the fixture knows which logical field received the replacement.
		{"post_destroy_to_sibling", "input", "field2", "borrow", false, textoutput.ErrFocusedElementChanged},
		{"post_destroy_unnamed", "input", "input", "borrow", false, textoutput.ErrFocusedElementChanged},
		{"post_destroy_gap_caret", "input", "input", "borrow", false, nil},
		{"post_destroy_and_rebuild", "input", "input", "borrow", false, nil},
		{"destroy_reused_id", "input", "field2", "replace_input", false, textoutput.ErrFocusedElementChanged},
		{"rebuild_gap_caret_persistent", "input", "input", "replace_input", false, textoutput.ErrSelectionChanged},
		{"rebuild_gap_caret", "input", "input", "replace_input", false, nil},
		{"destroy_to_sibling", "input", "field2", "replace_input", false, textoutput.ErrFocusedElementChanged},
		{"rebuild_gap_keep", "input", "input", "replace_input", true, textoutput.ErrSelectionChanged},
		{"rebuild_gap_off", "input", "input", "replace_input", false, textoutput.ErrSelectionChanged},
		{"destroy_unnamed", "input", "input", "replace_input", false, textoutput.ErrFocusedElementChanged},
		{"destroy_and_rebuild", "input", "input", "replace_input", false, nil},
		{"missing_before_post", "input", "input", "", false, nil},
		{"adopt_gap_borrow", "input", "input", "", false, nil},
		{"adopt_gap_post", "input", "input", "", false, nil},
		{"adopt_gap_persistent", "input", "input", "", false, textoutput.ErrSelectionChanged},
		{"drift_after_gap", "input", "input", "borrow", false, textoutput.ErrSelectionChanged},
		{"selection_drift", "input", "input", "move_caret", false, textoutput.ErrSelectionChanged},
		{"deep_ax_rich", "deep", "deep", "", false, nil},
	}...)
	return append(cases, slowAXDirectMatrixCases()...)
}

func browserDirectScrollMatrixCases() []matrixCase {
	return []matrixCase{
		{"scroll_default", "scrollInput", "scrollInput", "scroll_live", false, nil},
		{"scroll_wheel_default", "scrollInput", "scrollInput", "scroll_wheel_live", false, nil},
		{"scroll_preserve", "scrollInput", "scrollInput", "scroll_live", false, nil},
		{"scroll_same_id_replacement", "scrollInput", "scrollInput", "scroll_replace_input", false, textoutput.ErrFocusedElementChanged},
	}
}

func cocoaDirectMatrixCases() []matrixCase {
	return append([]matrixCase{
		{"offline_dot", "textview", "textview", "", false, nil},
		{"last_click", "field", "field2", "move_caret", false, nil},
		{"click_selection", "field", "field2", "same_range", false, textoutput.ErrSelectionChanged},
		{"copy_before_post", "window", "window", "", false, textoutput.ErrClipboardChanged},
		{"textview", "textview", "textview", "", false, nil},
		{"window_once", "field", "field", "", false, nil},
		{"window_persistent", "field", "field", "", false, textoutput.ErrNativeAX},
		{"window_switch", "field", "field2", "", false, textoutput.ErrNotEditable},
		{"capture_leaf", "field", "field", "", false, nil},
		{"capture_parent", "field", "field", "", false, nil},
		{"lock_gap_caret", "field", "field", "", false, nil},
		{"adopt_gap_caret_borrow", "field", "field", "", false, nil},
		{"adopt_gap_caret_post", "field", "field", "", false, nil},
		{"lock_gap_once", "field", "field", "", false, nil},
		{"lock_gap_persistent", "field", "field", "", false, textoutput.ErrSelectionChanged},
		{"capture_live_switch", "field", "field2", "", false, textoutput.ErrFocusedElementChanged},
		{"field", "field", "field", "", false, nil},
		{"second_field", "field2", "field2", "", false, nil},
		{"marker_range_once", "input", "input", "", false, nil},
		{"marker_range_persistent", "input", "input", "", false, textoutput.ErrSelectionChanged},
		{"web_editable", "editable", "editable", "", false, nil},
		{"input", "input", "input", "", false, nil},
		{"textarea", "input", "textarea", "", false, nil},
		{"readonly", "input", "readonly", "", false, nil},
		{"button", "button", "button", "", false, textoutput.ErrNotEditable},
		{"secure_field", "field", "secure", "", false, textoutput.ErrSecureInput},
		{"password", "input", "password", "", false, textoutput.ErrSecureInput},
		{"web_to_native_drift", "input", "field", "same_range", false, textoutput.ErrFocusedElementChanged},
		{"password_recovery", "field", "field", "", false, nil},
		{"window", "window", "window", "", false, nil},
		{"rich", "rich", "rich", "", false, nil},
		{"composite", "composite", "composite", "", false, nil},
		{"focus_drift", "field", "textarea", "same_range", false, textoutput.ErrFocusedElementChanged},
		{"second_field_same_range", "field", "field2", "same_range", false, textoutput.ErrFocusedElementChanged},
		{"missing_before_post", "field", "field", "", false, nil},
		{"adopt_gap_borrow", "field", "field", "", false, nil},
		{"adopt_gap_post", "field", "field", "", false, nil},
		{"adopt_gap_persistent", "field", "field", "", false, textoutput.ErrSelectionChanged},
		{"adopt_gap_persistent_keep", "field", "field", "", true, textoutput.ErrSelectionChanged},
		{"drift_after_gap", "field", "field", "borrow", false, textoutput.ErrSelectionChanged},
		{"selection_drift", "field", "field", "move_caret", false, textoutput.ErrSelectionChanged},
	}, slowAXDirectMatrixCases()...)
}

func slowAXDirectMatrixCases() []matrixCase {
	field, second, paste := "input", "textarea", "opaque"
	if os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") == "cocoa" {
		field, second, paste = "field", "field2", "window"
	}
	return []matrixCase{
		{"slow_ax_spike_52ms", field, field, "", false, nil},
		{"slow_ax_overdeadline", field, field, "", false, context.DeadlineExceeded},
		{"slow_board_snapshot", field, field, "", false, nil},
		{"slow_board_expired", field, field, "", false, context.DeadlineExceeded},
		{"input_counter_same_leaf_same_range", field, field, "", false, nil},
		{"input_counter_focus_drift", field, second, "", false, textoutput.ErrFocusedElementChanged},
		{"input_counter_selection_drift", field, field, "", false, textoutput.ErrSelectionChanged},
		{"legacy_formats", paste, paste, "", false, nil},
	}
}

type matrixCase struct {
	name, start, end string
	action           string // after the final focus is bound
	keep             bool
	reject           error
}

func checkMatrixFields(t *testing.T, before, after fixtureResult, written, text string, atStart bool) {
	t.Helper()
	fields := []string{"opaque", "input", "field2", "scrollInput", "textarea", "readonly", "editable", "composite", "containerChild", "deep"}
	if os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") == "cocoa" {
		if before.Other != "untouched" || after.Other != before.Other {
			t.Fatal("unrelated field changed or missing")
		}
		if after.WindowEditor.PasswordLength != 0 {
			t.Fatal("secure control changed")
		}
		for _, key := range []string{"richStructure", "richDecorations", "richTail"} {
			if before.Web[key] == "" || before.Web[key] != after.Web[key] {
				t.Fatalf("WKWebView rich structure changed: %s", key)
			}
		}
		fields = []string{"textview", "field", "field2", "input", "textarea", "readonly", "editable", "composite", "rich", "window"}
	}
	for _, field := range fields {
		value, exists := before.Web[field]
		if !exists {
			t.Fatalf("no baseline for field %s", field)
		}
		if field == written {
			switch {
			case atStart:
				value = text + value
			case field == "deep" || field == "rich":
				if strings.Count(value, "🙂oldworld") != 1 {
					t.Fatal("invalid rich selection baseline")
				}
				value = strings.Replace(value, "🙂oldworld", text, 1)
			case field == "window":
				value += text
			default:
				value = "L|" + text + "|R"
			}
		}
		if after.Web[field] != value {
			t.Fatalf("field=%s failed exact result, keys=%s pastes=%s", field, after.Web["keyCount"], after.Web["pasteCount"])
		}
	}
}

func (tc matrixCase) slowBoard() bool { return strings.HasPrefix(tc.name, "slow_board_") }

func (tc matrixCase) slowAX() bool { return strings.HasPrefix(tc.name, "slow_ax_") }

func (tc matrixCase) inputCounterChange() bool { return strings.HasPrefix(tc.name, "input_counter_") }

func (tc matrixCase) inputCounterAction() string {
	switch tc.name {
	case "input_counter_same_leaf_same_range", "input_counter_focus_drift":
		return "same_range"
	case "input_counter_focus_return":
		return "focus_bounce"
	case "input_counter_selection_drift":
		return "move_caret"
	default:
		return "snapshot"
	}
}

// The synthetic field is three levels deep. The browser fixture has
// a longer renderer path. Both profiles include one 52 ms stalled read.
func (tc matrixCase) readDelay() time.Duration {
	if tc.end == "field" {
		return 34 * time.Millisecond
	}
	return 6 * time.Millisecond
}

func (tc matrixCase) sameSlot() bool {
	return tc.name == "post_destroy_gap_caret" || tc.name == "rebuild_gap_caret" || tc.name == "destroy_and_rebuild" || tc.name == "post_destroy_and_rebuild"
}
func (tc matrixCase) unnamedSlot() bool {
	return tc.name == "destroy_unnamed" || tc.name == "post_destroy_unnamed"
}
func (tc matrixCase) replacedAfterBorrow() bool { return strings.HasPrefix(tc.name, "post_destroy_") }
func (tc matrixCase) rebuildGap() bool          { return strings.HasPrefix(tc.name, "rebuild_gap_") }
func (tc matrixCase) caretGap() bool            { return strings.Contains(tc.name, "_gap_caret") }
func (tc matrixCase) lockGap() bool             { return strings.HasPrefix(tc.name, "lock_gap_") }
func (tc matrixCase) adoptedGap() bool          { return strings.HasPrefix(tc.name, "adopt_gap_") }

func (tc matrixCase) checkReceipt(t *testing.T, after fixtureResult, start time.Time, deliveryErr error) {
	t.Helper()
	keys, pastes := after.Web["keyCount"], after.Web["pasteCount"]
	status := textoutput.DictationDeliveryStatus(deliveryErr)
	diagnostic := textoutput.DeliveryDiagnostics(deliveryErr)
	if tc.slowBoard() {
		fields := directFinalTraceFields(diagnostic)
		if !strings.Contains(fields, " write_prepare_us=") || strings.Contains(fields, " write_call_us=") != (tc.reject == nil) || strings.Contains(fields, " write_finish_us=") != (tc.reject == nil) {
			t.Errorf("missing or fabricated write phases: %s", fields)
		}
		if diagnostic.ClipboardSnapshotMS < 410 || tc.reject != nil && diagnostic.ClipboardSnapshotMS < 650 || diagnostic.FinalTransport != "pid_paste" || diagnostic.Role != "editor" || diagnostic.RangeSource != "leaf" ||
			(tc.reject != nil && (diagnostic.Step != "borrow" || diagnostic.RemainingMS != 0 || after.Web["pasteShortcuts"] != "0")) ||
			(tc.reject == nil && (diagnostic.RemainingMS <= 0 || diagnostic.RemainingMS > 250)) {
			t.Fatalf("unexpected snapshot phase or reset budget: %+v", diagnostic)
		}
	}
	if tc.slowAX() {
		if diagnostic.FinalTransport != "pid_paste" || diagnostic.Role != "editor" || diagnostic.RangeSource != "leaf" || diagnostic.CaptureCheckAXCalls == 0 || diagnostic.CaptureCheckSlowestMS < tc.readDelay().Milliseconds() {
			t.Fatalf("missing slow PID paste leaf editor path: %+v", diagnostic)
		}
		if tc.reject != nil && (diagnostic.Step != "before_borrow" || diagnostic.RemainingMS != 0 || after.Web["pasteShortcuts"] != "0") {
			t.Fatalf("unexpected deadline phase: %+v", diagnostic)
		}
	}
	if tc.sameSlot() && (!diagnostic.Sent || diagnostic.SameLeaf != "no" || diagnostic.RangeSource != "leaf" || after.Web["inputs"] != "1" || after.Web["keyCount"] != "1") {
		t.Fatalf("rebuilt editor needs a single paste to the new leaf: %+v", diagnostic)
	}
	if tc.replacedAfterBorrow() && !tc.sameSlot() && (diagnostic.FinalTransport != "pid_paste" || diagnostic.Step != "before_post" || diagnostic.PreviousEditor != "invalidated" || diagnostic.PasteOnlyReason != "range_adopted" || diagnostic.SameLeaf != "no" || diagnostic.RangeSource != "leaf" || diagnostic.GapSkip != "identity" || diagnostic.Sent) {
		t.Fatalf("missing post-borrow editor rejection: %+v", diagnostic)
	}
	if !tc.sameSlot() && tc.name != "rebuild_gap_caret_persistent" && (tc.action == "replace_input" || tc.action == "scroll_replace_input") && (diagnostic.FinalTransport != "pid_paste" || diagnostic.Step != "before_borrow" ||
		diagnostic.Role != "editor" || diagnostic.SameLeaf != "no" || diagnostic.RangeSource != "leaf" || diagnostic.PreviousEditor != "invalidated") {
		t.Fatalf("missing frozen editor invalidation evidence: %+v", diagnostic)
	}
	gapStep := "before_borrow"
	if tc.name == "rebuild_gap_caret_persistent" {
		gapStep = "before_post"
	}
	if (tc.name == "adopt_gap_persistent_keep" || tc.rebuildGap() && tc.reject != nil) && (diagnostic.FinalTransport != "pid_paste" || diagnostic.Step != gapStep ||
		diagnostic.Reason != "missing_selection" || diagnostic.Sent || keys != "0" || pastes != "0" || status != textoutput.DeliveryBlockedBeforeSend) {
		t.Fatalf("expected no send on missing selection before borrowing: %+v", diagnostic)
	}
	if tc.name == "copy_before_borrow_editor" && (diagnostic.FinalTransport != "unicode_event" || diagnostic.Role != "editor" || !diagnostic.Sent || keys != "1" || pastes != "0" || after.Web["inputs"] != "1") {
		t.Fatalf("expected exactly one direct text event after independent copy: %+v", diagnostic)
	}
	if tc.name == "scroll_default" && (diagnostic.FinalTransport != "unicode_event" || diagnostic.Role != "editor" || !diagnostic.Sent || keys != "1" || pastes != "0" || after.Web["inputs"] != "1") {
		t.Fatalf("scroll changed the default editor transaction: %+v", diagnostic)
	}
	if tc.name == "scroll_wheel_default" && (diagnostic.FinalTransport != "unicode_event" || diagnostic.Role != "editor" || !diagnostic.Sent || keys != "1" || pastes != "0" || after.Web["inputs"] != "1") {
		t.Fatalf("real wheel changed the default editor transaction: %+v", diagnostic)
	}
	if tc.name == "scroll_preserve" && (diagnostic.FinalTransport != "pid_paste" || diagnostic.Role != "editor" ||
		diagnostic.RangeSource != "leaf" || !diagnostic.Sent || keys != "1" || pastes != "1" || after.Web["pasteShortcuts"] != "1" ||
		status != textoutput.DeliverySentUnverified) {
		t.Fatalf("scroll-preserved editor did not receive exactly one verified-path paste: %+v", diagnostic)
	}
	if tc.inputCounterChange() && (diagnostic.FinalTransport != "pid_paste" || diagnostic.Role != "editor" || diagnostic.RangeSource != "leaf" || diagnostic.Sent == (tc.reject != nil)) {
		t.Fatalf("input-counter case left the locked PID paste leaf path: %+v", diagnostic)
	}
	switch {
	case tc.reject != nil:
		if tc.name == "password_after_borrow" && diagnostic.Step != "before_post" || tc.name == "password_before_borrow" && diagnostic.Step != "before_borrow" {
			t.Fatalf("wrong lease phase %s", diagnostic.Step)
		}
		if tc.name == "window_switch" && tc.start == "field" && (diagnostic.Reason != "unfocused" || diagnostic.Step != "capability") {
			t.Fatalf("expected old field to report loss of focus: %+v", diagnostic)
		}
		if !errors.Is(deliveryErr, tc.reject) {
			t.Fatalf("unexpected rejection: %v", deliveryErr)
		}
		if keys != "0" || pastes != "0" || after.Web["appKitDowns"] != "" && after.Web["appKitDowns"] != "0" || after.Web["inputs"] != "0" || status != textoutput.DeliveryBlockedBeforeSend ||
			diagnostic.Sent || (tc.reject != context.DeadlineExceeded && errors.Is(deliveryErr, context.DeadlineExceeded)) {
			t.Fatalf("not safely blocked: %v %+v", deliveryErr, diagnostic)
		}
	case (tc.slowBoard() || tc.slowAX() || tc.inputCounterChange() || tc.name == "missing_before_post" || tc.adoptedGap() || tc.lockGap()) && tc.end == "field":
		// The Cocoa field editor reports Cmd+V through AppKit, outside the DOM paste counter.
		if keys != "1" || after.Web["pasteShortcuts"] != "1" || !diagnostic.Sent || diagnostic.FinalTransport != "pid_paste" || status != textoutput.DeliverySentUnverified {
			t.Fatalf("invalid field paste: %+v", diagnostic)
		}
	case tc.sameSlot() || tc.slowBoard() || tc.slowAX() || tc.inputCounterChange() || tc.name == "scroll_preserve" || matrixUsesPaste(tc.end) || tc.name == "missing_before_post" || tc.adoptedGap() || tc.lockGap():
		if pastes != "1" || keys != "1" || after.Web["pasteShortcuts"] != "1" {
			t.Fatal("expected one paste")
		}
		stamp, err := strconv.ParseInt(after.Web["pasteAtMs"], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if tc.end == "window" {
			if stamp < start.UnixMilli() || after.WindowEditor.Down != 1 || after.WindowEditor.Up != 1 {
				t.Fatal("incomplete native paste")
			}
			t.Logf("final_reply_to_window_paste_ms=%d", stamp-start.UnixMilli())
		} else {
			t.Logf("final_reply_to_DOM_paste_ms=%d", stamp-start.UnixMilli())
			if tc.name == "input_counter_focus_return" || tc.lockGap() {
				first, err := strconv.ParseInt(after.Web["firstInputMs"], 10, 64)
				if err != nil || after.Web["inputs"] != "1" || stamp < start.UnixMilli() || first < stamp {
					t.Fatal("missing or out-of-order editor input")
				}
				t.Logf("final_reply_to_DOM_input_ms=%d", first-start.UnixMilli())
			}
		}
		if status != textoutput.DeliverySentUnverified || !diagnostic.Sent || diagnostic.FinalTransport != "pid_paste" || diagnostic.HasRejection {
			t.Fatalf("invalid paste receipt: %s %+v", status, diagnostic)
		}
	case tc.end == "readonly":
		// A renderer can omit the AX read-only denial. A single
		// unverified event must leave both the DOM and recovery intact.
		if status != textoutput.DeliverySentUnverified && (status != textoutput.DeliveryBlockedBeforeSend || keys != "0" || pastes != "0") {
			t.Fatalf("invalid read-only receipt: %s", status)
		}
	}
}

func matrixSecureField(field string) bool {
	return field == "password" || field == "secure"
}

func matrixUsesPaste(field string) bool {
	return field == "opaque" || field == "window" || field == "composite"
}
