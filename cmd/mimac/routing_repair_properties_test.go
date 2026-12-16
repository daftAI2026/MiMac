package main

import (
	"errors"
	"fmt"
	"testing"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/testutil"
)

// The device monitor can coalesce a release with the start edge. A failed
// start preflight still owns the observed press until that release; diagnostics
// must count exactly the accepted physical edges, irrespective of batching.
func TestAcceptedButtonDiagnosticsConservePairedEdgesAcrossRoutingDimensions(t *testing.T) {
	for _, stale := range []bool{false, true} {
		for _, rejectStart := range []bool{false, true} {
			for _, coalesced := range []bool{false, true} {
				name := fmt.Sprintf("stale=%t/reject=%t/coalesced=%t", stale, rejectStart, coalesced)
				t.Run(name, func(t *testing.T) {
					preflightErr := error(nil)
					if rejectStart {
						preflightErr = errors.New("synthetic route preflight rejection")
					}
					preflightCalls := 0
					s, device, _ := deviceEdgeCountTestShell(t, func() error {
						preflightCalls++
						return preflightErr
					})
					press, err := bridge.NewPressToken(device, "voice", 1)
					testutil.NoError(t, err)
					if stale {
						current, err := bridge.NewDevice(device.ID(), device.Generation()+1)
						testutil.NoError(t, err)
						testutil.NoError(t, s.coordinator.step(bridge.DeviceConnected(current)))
					}

					edges := []devices.Edge{
						{Kind: devices.EdgeDown, Press: press},
						{Kind: devices.EdgeUp, Press: press},
					}
					deliver := func(edges []devices.Edge) {
						t.Helper()
						s.handleDeviceEvent(devices.InputEvent{
							State: devices.InputStateConnected, Device: device, Edges: edges,
						})
					}
					if coalesced {
						deliver(edges)
					} else {
						deliver(edges[:1])
						if !stale && !rejectStart {
							prepared := s.coordinator.core.Snapshot().Session.Token
							testutil.NoError(t, s.coordinator.step(bridge.SourcePrepared(prepared, "property-source")))
						}
						deliver(edges[1:])
					}

					want := 1
					if stale {
						want = 0
					}
					if got := s.report.ButtonDowns["voice"]; got != want {
						t.Fatalf("down count=%d, want %d", got, want)
					}
					if got := s.report.ButtonUps["voice"]; got != want {
						t.Fatalf("up count=%d, want %d", got, want)
					}
					if got := s.report.Core.ReceivedEdges; got != uint64(2*want) {
						t.Fatalf("Core received edges=%d, want %d", got, 2*want)
					}
					snapshot := s.coordinator.core.Snapshot()
					if stale || rejectStart {
						if snapshot.HasSession || len(snapshot.PressedButtons) != 0 || len(snapshot.HeldKeys) != 0 {
							t.Fatalf("rejected or stale paired edges left active state: %+v", snapshot)
						}
					} else {
						if !snapshot.HasSession || snapshot.Session.Phase != bridge.PhaseDraining ||
							len(snapshot.PressedButtons) != 0 || len(snapshot.HeldKeys) == 0 {
							t.Fatalf("successful release did not retain the finishing lease before drain: %+v", snapshot)
						}
						token := snapshot.Session.Token
						if coalesced {
							testutil.NoError(t, s.coordinator.step(bridge.SourcePrepared(token, "property-source")))
						}
						testutil.NoError(t, s.coordinator.step(bridge.SourceDrained(token)))
						finished := s.coordinator.core.Snapshot()
						if finished.HasSession || len(finished.PressedButtons) != 0 || len(finished.HeldKeys) != 0 {
							t.Fatalf("explicit drain did not retire the session and key lease: %+v", finished)
						}
					}
					wantPreflightCalls := 1
					if stale {
						wantPreflightCalls = 0
					}
					if preflightCalls != wantPreflightCalls {
						t.Fatalf("preflight calls=%d, want %d", preflightCalls, wantPreflightCalls)
					}
					if !stale && rejectStart && s.report.Error != "core event: "+preflightErr.Error() {
						t.Fatalf("preflight rejection was lost: %q", s.report.Error)
					}
				})
			}
		}
	}
}
