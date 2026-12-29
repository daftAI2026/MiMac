// [INPUT] Delivery status, editor identity evidence and read-only relay observation counters.
// [OUTPUT] Sanitized fixed diagnostics and bounded post-phase durations.
// [POS] Text delivery receipts.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"cmp"
	"errors"
)

// ErrProtectionUnknown reports that the adapter could not establish whether
// the target or one of its ancestors is protected. It must remain distinct
// from ordinary secure-input detection.
var ErrProtectionUnknown = errors.New("textoutput: target protection is unknown")

type DeliveryStatus string

const (
	DeliveryBlockedBeforeSend      DeliveryStatus = "blocked_before_send"
	DeliverySentUnverified         DeliveryStatus = "sent_unverified"
	DeliveryConfirmedInserted      DeliveryStatus = "confirmed_inserted"
	DeliveryClipboardRestoreFailed DeliveryStatus = "clipboard_restore_failed"
)

type deliveryRejection struct {
	cause                                          error
	stage, operation, role, reason, finalTransport string
	focusRefetches                                 int
}

func (e *deliveryRejection) Error() string { return e.cause.Error() }
func (e *deliveryRejection) Unwrap() error { return e.cause }

func rejectDelivery(err error, stage, role, reason string) error {
	return rejectDeliveryDetails(err, stage, "", role, reason, 0, "")
}

func rejectDeliveryDetails(err error, stage, operation, role, reason string, focusRefetches int, finalTransport string) error {
	if err == nil {
		return nil
	}
	if focusRefetches < 0 {
		focusRefetches = 0
	}
	if focusRefetches > 1 {
		focusRefetches = 1
	}
	return &deliveryRejection{
		cause: err, stage: stage, operation: operation, role: role, reason: reason,
		focusRefetches: focusRefetches, finalTransport: finalTransport,
	}
}

type directFinalReceipt struct {
	cause  error
	detail DeliveryDiagnostic
}

func (e *directFinalReceipt) Error() string { return e.cause.Error() }
func (e *directFinalReceipt) Unwrap() error { return e.cause }

// DeliveryDiagnostic contains only fixed codes, counters and timings.
type DeliveryDiagnostic struct {
	FollowedClick                        bool
	ObservedClick, ObservedScroll        bool
	Timing                               WriteTiming
	Step, RefetchSkip, Readback          string
	FirstAXCode, LastAXCode              int32
	RemainingMS                          int64
	RefetchAdopted, Sent                 bool
	Stage, Operation, Role, Reason       string
	AXCode                               int32
	AXDepth                              int
	FocusRefetches                       int
	FinalTransport                       string
	GapSkip, PasteOnlyReason             string
	RangeSource, SameLeaf, SameRoot      string
	PreviousEditor                       string
	RetryReadResult                      string
	HasRejection                         bool
	CaptureCheckStep, CaptureCheckReject string
	CaptureCheckAXCalls                  int
	CaptureCheckSlowestMS                int64
	ClipboardSnapshotMS                  int64
	CaptureCheckStartRemainingMS         int64
	FirstAXStep                          string
}

// WriteTiming covers native preparation, the one write (including key-up),
// and adapter cleanup/readback. A refusal has only a preparation interval.
type WriteTiming struct {
	Measured                    bool
	PrepareUS, CallUS, FinishUS int64
}

type deliveryFocusRefetchCount interface {
	DeliveryFocusRefetches() int
}

// Sanitized restricts all diagnostic strings to the adapter's fixed vocabulary.
func (d DeliveryDiagnostic) Sanitized() DeliveryDiagnostic {
	diagnostic := DeliveryDiagnostic{HasRejection: d.HasRejection, AXCode: d.AXCode, AXDepth: min(max(d.AXDepth, 0), 512)}
	diagnostic.FirstAXCode, diagnostic.LastAXCode = d.FirstAXCode, d.LastAXCode
	if t := d.Timing; t.Measured {
		diagnostic.Timing.Measured = true
		diagnostic.Timing.PrepareUS = min(max(t.PrepareUS, 0), 60_000_000)
		if d.Sent {
			diagnostic.Timing.CallUS = min(max(t.CallUS, 0), 60_000_000)
			diagnostic.Timing.FinishUS = min(max(t.FinishUS, 0), 60_000_000)
		}
	}
	diagnostic.ClipboardSnapshotMS = min(max(d.ClipboardSnapshotMS, 0), 60000)
	diagnostic.RemainingMS = min(max(d.RemainingMS, 0), directFinalBudgetMS)
	diagnostic.RefetchAdopted, diagnostic.Sent = d.RefetchAdopted, d.Sent
	diagnostic.FollowedClick = d.FollowedClick
	if d.HasRejection && !d.Sent {
		diagnostic.ObservedClick, diagnostic.ObservedScroll = d.ObservedClick, d.ObservedScroll
	}
	diagnostic.CaptureCheckAXCalls = min(max(d.CaptureCheckAXCalls, 0), 512)
	diagnostic.CaptureCheckSlowestMS = min(max(d.CaptureCheckSlowestMS, 0), directFinalBudgetMS)
	diagnostic.CaptureCheckStartRemainingMS = min(max(d.CaptureCheckStartRemainingMS, 0), directFinalBudgetMS)
	switch d.Step {
	case "anchor", "focus", "capability", "selection", "capture_check", "before_borrow", "borrow", "before_post", "prepare", "write", "readback":
		diagnostic.Step = d.Step
	}
	switch d.FirstAXStep {
	case "anchor", "focus", "leaf_metadata", "editable_root", "capability", "text_capability", "selection":
		diagnostic.FirstAXStep = d.FirstAXStep
	}
	switch d.RefetchSkip {
	case "none", "no_anchor", "expired", "already_retried", "not_transient", "sent", "input_changed":
		diagnostic.RefetchSkip = d.RefetchSkip
	}
	switch d.Readback {
	case "none", "unverified", "confirmed":
		diagnostic.Readback = d.Readback
	}
	switch d.Stage {
	case "capture", "revalidate", "post":
		diagnostic.Stage = d.Stage
	}
	switch d.Operation {
	case "capture_focus", "focus_anchor", "read_role", "read_selection",
		"ax_selected_text", "ax_text_operation", "unicode_event", "pid_paste", "clipboard_borrow":
		diagnostic.Operation = d.Operation
	}
	switch d.Role {
	case "editor", "container", "other":
		diagnostic.Role = d.Role
	}
	switch d.GapSkip {
	case "none", "wrong_step", "retry_used", "input_changed", "no_counter", "expired", "not_direct",
		"strict_route", "empty_field", "no_frozen_range", "identity", "range_source", "protection", "control_changed", "marker_missing",
		"root_required", "other":
		diagnostic.GapSkip = d.GapSkip
	}
	switch d.PasteOnlyReason {
	case "none", "range_adopted", "control_changed", "root_required", "other", "legacy_gap":
		diagnostic.PasteOnlyReason = d.PasteOnlyReason
	}
	switch d.RangeSource {
	case "leaf", "root", "none":
		diagnostic.RangeSource = d.RangeSource
	}
	if d.HasRejection && !d.Sent && d.FinalTransport == "pid_paste" && d.GapSkip != "" && (d.PreviousEditor == "live" || d.PreviousEditor == "invalidated") {
		diagnostic.PreviousEditor = d.PreviousEditor
	}
	switch d.SameLeaf {
	case "yes", "no", "unknown", "not_applicable":
		diagnostic.SameLeaf = d.SameLeaf
	}
	switch d.SameRoot {
	case "yes", "no", "unknown", "not_applicable":
		diagnostic.SameRoot = d.SameRoot
	}
	switch d.RetryReadResult {
	case "not_attempted", "recovered", "still_missing", "changed", "failed", "skipped":
		diagnostic.RetryReadResult = d.RetryReadResult
	}
	switch d.Reason {
	case "secure_input", "not_editable", "editable_false", "readonly_true", "setter_unavailable",
		"disabled", "unfocused", "missing_selection", "range_changed", "marker_changed", "invalid_attribute", "unsupported_role",
		"target_changed", "permission", "no_focus", "lookup_failed", "expired", "unsupported_text", "clipboard_changed",
		"secure_event", "secure_field", "protected_content", "protection_missing", "protection_invalid",
		"path_cycle", "path_invalid", "path_limit":
		diagnostic.Reason = d.Reason
	}
	diagnostic.FocusRefetches = min(max(0, d.FocusRefetches), 1)
	switch d.FinalTransport {
	case "ax_selected_text", "ax_text_operation", "unicode_event", "pid_paste", "unknown":
		diagnostic.FinalTransport = d.FinalTransport
	}
	switch d.CaptureCheckStep {
	case "identity", "permission", "secure_input", "foreground", "focus", "window", "role", "protection",
		"editable_root", "selection", "marker", "empty_field", "text", "anchor", "input":
		diagnostic.CaptureCheckStep = d.CaptureCheckStep
	}
	switch d.CaptureCheckReject {
	case "identity_unknown", "cross_window", "old_control_live", "second_field", "protected", "input_changed",
		"permission", "role_denied", "selection_changed", "marker_changed", "timeout", "lookup_failed":
		diagnostic.CaptureCheckReject = d.CaptureCheckReject
	}

	return diagnostic
}

func DeliveryDiagnostics(err error) DeliveryDiagnostic {
	var receipt *directFinalReceipt
	if errors.As(err, &receipt) {
		return receipt.detail.Sanitized()
	}
	var diagnostic DeliveryDiagnostic
	var rejection *deliveryRejection
	if errors.As(err, &rejection) {
		diagnostic.HasRejection = true
		diagnostic.Stage, diagnostic.Role, diagnostic.Reason = rejection.stage, rejection.role, rejection.reason
		diagnostic.Operation, diagnostic.FocusRefetches, diagnostic.FinalTransport = rejection.operation, rejection.focusRefetches, rejection.finalTransport
	}
	var ax *axCallError
	if errors.As(err, &ax) {
		diagnostic.AXCode = ax.code
	} else {
		var retry interface{ DeliveryAXCode() int32 }
		if errors.As(err, &retry) {
			diagnostic.AXCode = retry.DeliveryAXCode()
		}
	}
	var refetches deliveryFocusRefetchCount
	if errors.As(err, &refetches) && refetches.DeliveryFocusRefetches() > diagnostic.FocusRefetches {
		diagnostic.FocusRefetches = min(refetches.DeliveryFocusRefetches(), 1)
	}
	return diagnostic.Sanitized()
}

// PasteRejectedBeforeSend reports an explicit refusal at a paste gate.
// A generic error, a timeout without a gate receipt, or an unverified
// write cannot establish that the editor received nothing.
func (d DeliveryDiagnostic) PasteRejectedBeforeSend() bool {
	return d.HasRejection && !d.Sent && (d.Step == "before_borrow" || d.Step == "borrow" || d.Step == "before_post")
}

// DeliveryRejectionCodes returns fixed diagnostic codes without exposing AX
// attribute values, element identity, application identity, or text.
func DeliveryRejectionCodes(err error) (stage, role, reason string) {
	diagnostic := DeliveryDiagnostics(err)
	if !diagnostic.HasRejection {
		return "", "", ""
	}
	stage, role, reason = diagnostic.Stage, diagnostic.Role, diagnostic.Reason
	if stage == "" {
		stage = "unknown"
	}
	if role == "" {
		role = "unknown"
	}
	if reason == "" {
		reason = "unknown"
	}
	return stage, role, reason
}

// RelayDiagnostic contains only fixed codes, session-local ordinals and a
// length in UTF-16. No editor identity or user text leaves the adapter.
type RelayDiagnostic struct {
	FirstBlock, LastBlock, AXBlock         string
	Invalidated                            int
	Reanchored                             bool
	ObserverRegistered, RescuedBeforeClear bool
	ObserverWakes                          int
	ReanchorReason, ReanchorReject         string
	AXCode                                 int32
	Process, Window, Field                 int
	DraftPhase                             string
	DraftUTF16                             int
}

// ObservationCodes limits metrics to known events even for synthetic receipts.
func (d RelayDiagnostic) ObservationCodes() (reason, reject string) {
	reason, reject = "none", "none"
	switch d.ReanchorReason {
	case "invalid_element", "destroyed", "stable_baseline":
		reason = d.ReanchorReason
	}
	switch d.ReanchorReject {
	case "protected", "input_changed", "window_changed", "target_changed", "root_changed", "live_sibling", "root_unverified", "invalid_baseline", "unreadable", "edit_conflict", "unverified_press":
		reject = d.ReanchorReject
	}
	return reason, reject
}

type axCallError struct {
	code  int32
	cause error
}

func (e *axCallError) Error() string { return e.cause.Error() }
func (e *axCallError) Unwrap() error { return e.cause }

// IsTransientFocusError reports an invalid AX reference or an incomplete
// AX read. Only the adapter can decide if a pre-send refetch is still safe.
func IsTransientFocusError(err error) bool {
	var ax *axCallError
	if !errors.As(err, &ax) {
		return false
	}
	return ax.code == -25202 || ax.code == -25204
}

func (d *RelayDiagnostic) block(code string, err error) {
	d.LastBlock = code
	if d.FirstBlock == "" {
		d.FirstBlock = code
	}
	var ax *axCallError
	if d.AXCode == 0 && errors.As(err, &ax) {
		d.AXCode, d.AXBlock = ax.code, code
	}
}

type relayEditorScope interface {
	sameProcess(relayEditor) bool
	sameWindow(relayEditor) bool
}

func (d *RelayDiagnostic) field(current *relayField, fields []*relayField) {
	d.Process, d.Window, d.Field = 0, 0, 0
	scope, _ := current.editor.(relayEditorScope)
	for i, field := range fields {
		n := i + 1
		if d.Process == 0 && (field == current || (scope != nil && scope.sameProcess(field.editor))) {
			d.Process = n
		}
		if d.Window == 0 && (field == current || (scope != nil && scope.sameWindow(field.editor))) {
			d.Window = n
		}
		if field == current {
			d.Field = n
			break
		}
	}
}

func deliveryBlock(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSecureInput):
		return "protected_input"
	case errors.Is(err, ErrPermissionDenied):
		return "permission"
	case errors.Is(err, ErrTargetChanged):
		return "target_changed"
	case errors.Is(err, ErrNotEditable):
		return "explicit_deny"
	case errors.Is(err, ErrNoFocusedElement), errors.Is(err, ErrNoFrontmostApp):
		return "no_focus"
	case errors.Is(err, ErrInsertionUnconfirmed):
		return "read_failed"
	default:
		return "delivery_failed"
	}
}

// DictationDeliveryStatus classifies the one-shot final write receipt.
func DictationDeliveryStatus(err error) DeliveryStatus {
	switch {
	case errors.Is(err, ErrClipboardRestoreFailed):
		return DeliveryClipboardRestoreFailed
	case errors.Is(err, ErrSentUnverified), errors.Is(err, ErrInsertionUnconfirmed):
		return DeliverySentUnverified
	case err == nil, errors.Is(err, errReplacementAccepted):
		return DeliveryConfirmedInserted
	default:
		return DeliveryBlockedBeforeSend
	}
}

func (d *DeliveryDiagnostic) recordPasteDiagnostics(state snapshot) {
	d.FollowedClick = state.directClicked
	if state.directFinalRoute != "pid_paste" && !state.directPasteOnly && state.directRetryReadResult == "" {
		return
	}
	d.GapSkip = cmp.Or(state.directGapSkip, "none")
	d.PasteOnlyReason = directPasteOnlyReason(state)
	// Show range provenance on a rejected replacement. Leaf/root equality
	// reports the change. This diagnostic never participates in retry policy.
	if d.HasRejection && !d.Sent {
		d.PreviousEditor = state.directPreviousEditor
		if d.GapSkip == "identity" && d.PreviousEditor == "invalidated" && state.directPasteOnlyReasons == pasteOnlyControlChanged|pasteOnlyRangeAdopted {
			d.PasteOnlyReason = "range_adopted"
		}
	}
	d.RangeSource = directRangeSource(state)
	d.SameLeaf = cmp.Or(state.directSameLeaf, "unknown")
	d.SameRoot = cmp.Or(state.directSameRoot, "unknown")
	d.RetryReadResult = cmp.Or(state.directRetryReadResult, "not_attempted")
}
