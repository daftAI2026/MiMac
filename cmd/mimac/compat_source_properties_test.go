package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mimac.local/mimac/internal/adapters/audiooutput"
)

// This is a policy test for the production classifier, not a device/source
// health test: Runtime separately verifies that the physical source is healthy.
// Exhaust accepted receiver/output failures and unrelated failures across
// wrapper depth and joined noise, with an explicit expected result per class.
func TestRetainSourceAfterReceiverLossBoundedErrorProduct(t *testing.T) {
	foreign := errors.New("unrelated input-source failure")
	cases := []struct {
		name   string
		err    error
		retain bool
	}{
		{name: "receiver stopped", err: errCompatReceiverStopped, retain: true},
		{name: "active receiver missing", err: errCompatActiveReceiverMissing, retain: true},
		{name: "active route changed", err: errCompatActiveRouteChanged, retain: true},
		{name: "MiMac output route failed", err: errCompatOutputRouteFailed, retain: true},
		{name: "output route failure with cause", err: errors.Join(errCompatOutputRouteFailed, errors.New("queue route changed")), retain: true},
		{name: "backpressure deadline", err: errors.Join(audiooutput.ErrBackpressure, context.DeadlineExceeded), retain: true},
		{name: "wrapped backpressure deadline", err: errors.Join(
			fmt.Errorf("sink: %w", audiooutput.ErrBackpressure),
			fmt.Errorf("write: %w", context.DeadlineExceeded),
		), retain: true},
		{name: "retryable backpressure", err: audiooutput.ErrBackpressure},
		{name: "unrelated deadline", err: context.DeadlineExceeded},
		{name: "canceled source", err: context.Canceled},
		{name: "source read failure", err: errors.New("microphone disconnected")},
		{name: "joined source failure", err: errors.Join(context.Canceled, foreign)},
	}

	for _, tc := range cases {
		wrapped := tc.err
		for depth := 0; depth <= 3; depth++ {
			for _, joinForeign := range []bool{false, true} {
				candidate := wrapped
				if joinForeign {
					candidate = errors.Join(candidate, foreign)
				}
				if got := retainSourceAfterReceiverLoss(candidate); got != tc.retain {
					t.Fatalf("case=%q wrapperDepth=%d joinForeign=%t got=%t want=%t err=%v",
						tc.name, depth, joinForeign, got, tc.retain, candidate)
				}
			}
			wrapped = fmt.Errorf("route wrapper %d: %w", depth+1, wrapped)
		}
	}
}
