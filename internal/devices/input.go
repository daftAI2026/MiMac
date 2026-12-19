// Package devices defines product-neutral physical input contracts.
package devices

import (
	"time"

	"mimac.local/mimac/internal/bridge"
)

const (
	InputStateWaiting      = "waiting"
	InputStateConnected    = "connected"
	InputStateDisconnected = "disconnected"
	InputStateAmbiguous    = "ambiguous"
	InputStateUnsupported  = "unsupported"
	InputStateReportError  = "report_error"
)

// EdgeKind identifies a normalized physical input edge. It carries no
// keyboard or action semantics.
type EdgeKind uint8

const (
	EdgeDown EdgeKind = iota + 1
	EdgeUp
	EdgeCancel
)

// Edge carries the same press token and event timestamp for a press, release,
// or cancellation.
type Edge struct {
	Kind  EdgeKind
	Press bridge.PressToken
	At    time.Time
}

// InputEvent reports a device-neutral input lifecycle state and any
// normalized physical edges. State is a stable code; Reason is display-ready.
// Device is zero when no connection generation is active. Consumers should
// treat Edges as immutable after dispatch.
type InputEvent struct {
	State  string
	Reason string
	Device bridge.Device
	Edges  []Edge
	Err    error
}
