package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mimac.local/mimac/internal/platform/audioroute"
)

// The backend errors are precomputed outcomes: this checks the compatibility
// wrapper's captured-PID gate and forwarding (8dcc646), not UID classification.
// Exact/ambiguous UID decisions are exercised by audioroute readiness tests
// (7459777); Core Audio object reuse is covered by 7a4c026 tests.
func TestCompatRouteAdmissionPinsPIDAndForwardsBackendOutcome(t *testing.T) {
	outcomes := []struct {
		name string
		err  error
	}{{"ready", nil}, {"wrong route", audioroute.ErrInputRouteMismatch}, {"query fault", errors.New("synthetic query fault")}}
	for _, currentPID := range []int32{42, 43} {
		for _, clientPID := range []int32{42, 43} {
			for _, outcome := range outcomes {
				t.Run(fmt.Sprintf("app%d/client%d/%s", currentPID, clientPID, outcome.name), func(t *testing.T) {
					base := newCompatRouteTestInspector()
					base.input = audioroute.ProcessInput{Found: true, PID: clientPID, RunningInput: true, InputDeviceUIDs: []string{"synthetic"}}
					inspector := &compatApplicationInspector{
						compatAudioInspector: &routeAdmissionInspector{compatRouteTestInspector: base, waitErr: outcome.err},
						bundleID:             "test.inputmethod",
						resolve:              func(context.Context) (int32, error) { return currentPID, nil },
					}
					input, processErr := inspector.ProcessInput(42)
					wantQuery := currentPID == 42
					if !wantQuery && (processErr != nil || input.Found) {
						t.Fatalf("changed app PID passed process gate: %+v %v", input, processErr)
					}
					if wantQuery && clientPID != 42 && !errors.Is(processErr, errCompatRouteTargetMissing) {
						t.Fatalf("replaced audio client accepted: %+v %v", input, processErr)
					}
					waitErr := inspector.WaitForInput(context.Background(), 42, compatAudioDeviceUID)
					wantWaitErr := outcome.err
					if !wantQuery {
						wantWaitErr = errCompatRouteTargetMissing
					}
					if (waitErr == nil) != (wantWaitErr == nil) || (wantWaitErr != nil && !errors.Is(waitErr, wantWaitErr)) {
						t.Fatalf("wait error=%v, want %v", waitErr, wantWaitErr)
					}
					_, waitPID, waitUID, waits, queries := base.snapshot()
					wantQueries, wantWaits := 0, 0
					if wantQuery {
						wantQueries, wantWaits = 1, 1
					}
					if queries != wantQueries || waits != wantWaits || (waits == 1 && (waitPID != 42 || waitUID != compatAudioDeviceUID)) {
						t.Fatalf("query=%d wait=%d pid=%d uid=%q", queries, waits, waitPID, waitUID)
					}
				})
			}
		}
	}
}

// This spy records wrapper calls and returns a precomputed readiness result.
type routeAdmissionInspector struct {
	*compatRouteTestInspector
	waitErr error
}

func (i *routeAdmissionInspector) WaitForInput(ctx context.Context, pid int32, uid string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i.compatRouteTestInspector.WaitForInput(ctx, pid, uid)
	return i.waitErr
}
