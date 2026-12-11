package textoutput

// MarkedTextWatchStatus contains fixed, privacy-safe capability and lifecycle
// codes. It never carries editor text or native error details.
type MarkedTextWatchStatus uint8

const (
	MarkedTextWatchNone MarkedTextWatchStatus = iota
	MarkedTextWatchActive
	MarkedTextWatchUnsupported
	MarkedTextWatchSecure
	MarkedTextWatchFocusChanged
	MarkedTextWatchNotEditable
	MarkedTextWatchUnavailable
	MarkedTextWatchExistingComposition
	MarkedTextWatchReadError
)

func (s MarkedTextWatchStatus) Code() string {
	switch s {
	case MarkedTextWatchActive:
		return "watching"
	case MarkedTextWatchUnsupported:
		return "unsupported"
	case MarkedTextWatchSecure:
		return "secure"
	case MarkedTextWatchFocusChanged:
		return "focus_changed"
	case MarkedTextWatchNotEditable:
		return "not_editable"
	case MarkedTextWatchUnavailable:
		return "unavailable"
	case MarkedTextWatchExistingComposition:
		return "existing_composition"
	case MarkedTextWatchReadError:
		return "read_error"
	default:
		return "unknown"
	}
}
