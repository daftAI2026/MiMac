// Package xiaomi normalizes one observed Xiaomi HID report descriptor
// profile: VID 0x2717, PID 0x32b8, report 1 with three little-endian 16-bit
// usages on page 0x0007, and opaque reports 6, 7, and 8 with 120-byte
// payloads. It does not infer button meanings and does not claim support for
// Xiaomi HID devices in general.
package xiaomi

import (
	"errors"
	"fmt"
	"slices"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
)

const (
	reportIDKeys     byte   = 0x01
	reportID6        byte   = 0x06
	reportID7        byte   = 0x07
	reportID8        byte   = 0x08
	keyPayloadLen           = 3 * 2
	opaquePayloadLen        = 120
	maxUsage         uint16 = 0x00fe
)

var (
	ErrInvalidDevice       = errors.New("xiaomi HID: invalid bridge device")
	ErrInvalidNormalizer   = errors.New("xiaomi HID: invalid normalizer")
	ErrMalformedReport     = errors.New("xiaomi HID: malformed report")
	ErrUnsupportedReportID = errors.New("xiaomi HID: unsupported report ID")
	ErrRetired             = errors.New("xiaomi HID: connection retired")
	ErrPressIDExhausted    = errors.New("xiaomi HID: press ID exhausted")
)

// EdgeKind and Edge preserve the Xiaomi report API while sharing the common
// device input contract.
type EdgeKind = devices.EdgeKind
type Edge = devices.Edge

const (
	EdgeDown = devices.EdgeDown
	EdgeUp   = devices.EdgeUp
)

// Normalizer converts report snapshots to button edges. Use one instance for
// one connection generation and call it from a serialized owner. It is not
// concurrency-safe.
type Normalizer struct {
	device      bridge.Device
	nextPressID uint64
	held        [3]uint16 // unique nonzero usages in ascending order, then zeros
	tokens      [3]bridge.PressToken
	last        [keyPayloadLen]byte // last accepted key report, copied from the callback
	retired     bool
}

// NewNormalizer binds state and press IDs to the supplied bridge connection
// generation. Create a fresh instance for each reconnect.
func NewNormalizer(device bridge.Device) (*Normalizer, error) {
	if device.Generation() == 0 {
		return nil, ErrInvalidDevice
	}
	return &Normalizer{
		device:      device,
		nextPressID: 1,
	}, nil
}

// HandleReport accepts a report ID separately from its payload. Report 1 is
// interpreted as three little-endian uint16 usage slots. Reports 6, 7, and 8
// are length-checked and ignored; their opaque contents are never decoded.
// Unknown IDs and malformed input leave the current held set unchanged.
func (n *Normalizer) HandleReport(reportID byte, payload []byte) ([]Edge, error) {
	// Only bridge.NewDevice can issue a nonzero generation.
	if n == nil || n.device.Generation() == 0 {
		return nil, ErrInvalidNormalizer
	}
	if n.retired {
		return nil, ErrRetired
	}
	switch reportID {
	case reportIDKeys:
		if len(payload) != keyPayloadLen {
			return nil, fmt.Errorf("%w: report 1 has %d payload bytes, want %d", ErrMalformedReport, len(payload), keyPayloadLen)
		}
		if n.last == [keyPayloadLen]byte(payload) {
			return []Edge{}, nil
		}
		return n.handleKeys(payload)
	case reportID6, reportID7, reportID8:
		if len(payload) != opaquePayloadLen {
			return nil, fmt.Errorf("%w: report %d has %d payload bytes, want %d", ErrMalformedReport, reportID, len(payload), opaquePayloadLen)
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: 0x%02x", ErrUnsupportedReportID, reportID)
	}
}

// HandleNativeReport accepts a raw numbered HID report whose first byte is
// the report ID. It removes that byte before passing the payload to
// HandleReport; callers that already split the ID should use HandleReport.
func (n *Normalizer) HandleNativeReport(report []byte) ([]Edge, error) {
	if len(report) == 0 {
		return nil, fmt.Errorf("%w: missing report ID", ErrMalformedReport)
	}
	return n.HandleReport(report[0], report[1:])
}

// Retire ends this connection generation and rejects any later reports.
// The connection owner should also send bridge.DeviceDisconnected with the
// same device so the core can release its own held-key ownership.
func (n *Normalizer) Retire() {
	if n == nil || n.retired {
		return
	}
	n.retired = true
	n.tokens = [3]bridge.PressToken{}
	n.held = [3]uint16{}
	n.last = [keyPayloadLen]byte{}
}

func (n *Normalizer) handleKeys(payload []byte) ([]Edge, error) {
	var slots [3]uint16
	current := slots[:0]
	for i := range slots {
		usage := uint16(payload[2*i]) | uint16(payload[2*i+1])<<8
		switch {
		case usage == 0:
			continue
		case usage <= 3:
			return nil, fmt.Errorf("%w: keyboard rollover usage 0x%04x", ErrMalformedReport, usage)
		case usage > maxUsage:
			return nil, fmt.Errorf("%w: usage 0x%04x exceeds descriptor logical maximum 0x%04x", ErrMalformedReport, usage, maxUsage)
		}
		if !slices.Contains(current, usage) {
			current = append(current, usage)
		}
	}
	slices.Sort(current)
	// Stage the whole diff before committing. Releases and presses each
	// follow usage order. A wrapped press ID rejects even the releases.
	var tokens [3]bridge.PressToken
	edges := []Edge{}
	for i, usage := range n.held {
		if usage != 0 && !slices.Contains(current, usage) {
			edges = append(edges, Edge{Kind: EdgeUp, Press: n.tokens[i]})
		}
	}
	next := n.nextPressID
	for i, usage := range current {
		if old := slices.Index(n.held[:], usage); old >= 0 {
			tokens[i] = n.tokens[old]
			continue
		}
		if next == 0 {
			return nil, ErrPressIDExhausted
		}
		token, err := bridge.NewPressToken(n.device, fmt.Sprintf("hid:0007:%04x", usage), next)
		if err != nil {
			return nil, fmt.Errorf("xiaomi HID: create press token: %w", err)
		}
		tokens[i] = token
		edges = append(edges, Edge{Kind: EdgeDown, Press: token})
		next++
	}
	n.held, n.tokens, n.nextPressID = slots, tokens, next
	n.last = [keyPayloadLen]byte(payload)
	return edges, nil
}
