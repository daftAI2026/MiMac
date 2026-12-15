package textoutput

import "errors"

type DeliveryStatus string

const (
	DeliveryBlockedBeforeSend      DeliveryStatus = "blocked_before_send"
	DeliverySentUnverified         DeliveryStatus = "sent_unverified"
	DeliveryConfirmedInserted      DeliveryStatus = "confirmed_inserted"
	DeliveryClipboardRestoreFailed DeliveryStatus = "clipboard_restore_failed"
)

type deliveryRejection struct {
	cause               error
	stage, role, reason string
}

func (e *deliveryRejection) Error() string { return e.cause.Error() }
func (e *deliveryRejection) Unwrap() error { return e.cause }

func rejectDelivery(err error, stage, role, reason string) error {
	if err == nil {
		return nil
	}
	return &deliveryRejection{cause: err, stage: stage, role: role, reason: reason}
}

// DeliveryRejectionCodes returns fixed diagnostic codes without exposing AX
// attribute values, element identity, application identity, or text.
func DeliveryRejectionCodes(err error) (stage, role, reason string) {
	var rejection *deliveryRejection
	if !errors.As(err, &rejection) {
		return "", "", ""
	}
	switch rejection.stage {
	case "capture", "revalidate":
		stage = rejection.stage
	default:
		stage = "unknown"
	}
	switch rejection.role {
	case "editor", "container", "other":
		role = rejection.role
	default:
		role = "unknown"
	}
	switch rejection.reason {
	case "secure_input", "not_editable", "disabled", "unfocused", "missing_selection",
		"invalid_attribute", "unsupported_role", "target_changed", "permission", "no_focus", "lookup_failed":
		reason = rejection.reason
	default:
		reason = "unknown"
	}
	return stage, role, reason
}

// RelayDiagnostic contains only fixed codes, session-local ordinals and a
// length in UTF-16. No editor identity or user text leaves the adapter.
type RelayDiagnostic struct {
	FirstBlock             string
	AXCode                 int32
	Process, Window, Field int
	DraftPhase             string
	DraftUTF16             int
}

type axCallError struct {
	code  int32
	cause error
}

func (e *axCallError) Error() string { return e.cause.Error() }
func (e *axCallError) Unwrap() error { return e.cause }

func (d *RelayDiagnostic) block(code string, err error) {
	if d.FirstBlock == "" {
		d.FirstBlock = code
	}
	var ax *axCallError
	if d.AXCode == 0 && errors.As(err, &ax) {
		d.AXCode = ax.code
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
