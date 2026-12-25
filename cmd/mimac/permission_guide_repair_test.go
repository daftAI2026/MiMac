// [INPUT] Synthetic probe results, cancellation and guide row state.
// [OUTPUT] Regression coverage for action retries and per-gesture sharing.
// [POS] Offline permission repair tests. Update CLAUDE.md.
package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"mimac.local/mimac/internal/platform/permissionguide"
)

func TestPermissionGuideRepairTextAppearsOnlyAfterFailure(t *testing.T) {
	id := permissionGuideInput
	s := &shell{}
	snapshot := permissionGuideSnapshot{
		actionsEnabled: true,
		rows:           []permissionGuideRow{{id: id, access: permissionGuideDenied}},
	}
	for _, test := range []struct {
		name    string
		attempt *permissionGuideRepairAttempt
		access  permissionGuideAccess
		want    bool
	}{
		{"first visit or cancelled drop", nil, permissionGuideDenied, false},
		{"accepted drop but no proof", &permissionGuideRepairAttempt{id: id}, permissionGuideDenied, false},
		{"repair failed", &permissionGuideRepairAttempt{id: id, failed: true}, permissionGuideDenied, true},
		{"failure from another service", &permissionGuideRepairAttempt{id: permissionGuidePostEvent, failed: true}, permissionGuideDenied, false},
		{"granted after drop", &permissionGuideRepairAttempt{id: id, failed: true}, permissionGuideGranted, false},
		{"grant not yet asked", &permissionGuideRepairAttempt{id: id, failed: true}, permissionGuideNotDetermined, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s.repairAttempt = test.attempt
			snapshot.rows[0].access = test.access
			title, detail := s.permissionGuideRepairCopy(snapshot)
			if got := title != "" && detail != ""; got != test.want {
				t.Fatalf("repair text visible = %t, want %t", got, test.want)
			}
		})
	}
}

func TestPermissionGuideRepairEligibilityIsLimitedToDeniedListRows(t *testing.T) {
	snapshot := permissionGuideSnapshot{actionsEnabled: true, rows: []permissionGuideRow{
		{id: permissionGuideInput, access: permissionGuideDenied},
		{id: permissionGuidePostEvent, access: permissionGuideNotGranted},
		{id: permissionGuideBluetooth, access: permissionGuideDenied},
	}}
	for _, test := range []struct {
		id   permissionGuideID
		want bool
	}{
		{permissionGuideInput, true},
		{permissionGuidePostEvent, true},
		{permissionGuideBluetooth, false},
	} {
		if got := permissionGuideMayRepair(snapshot, test.id); got != test.want {
			t.Errorf("may repair %v = %t, want %t", test.id, got, test.want)
		}
	}
	snapshot.rows[0].access = permissionGuideGranted
	if permissionGuideMayRepair(snapshot, permissionGuideInput) {
		t.Fatal("granted permission remained eligible for repair")
	}
}

func TestPermissionGuideRegistrationServiceMapping(t *testing.T) {
	for _, test := range []struct {
		id      permissionGuideID
		service permissionguide.RegistrationService
		ok      bool
	}{
		{permissionGuideInput, permissionguide.ListenRegistration, true},
		{permissionGuidePostEvent, permissionguide.AccessibilityRegistration, true},
		{permissionGuideBluetooth, "", false},
	} {
		service, ok := permissionGuideRegistrationService(test.id)
		if ok != test.ok || service != test.service {
			t.Errorf("registration service for %v = %q, %t; want %q, %t", test.id, service, ok, test.service, test.ok)
		}
	}
}

func TestPermissionGuideRepairSurvivesAnUnresolvedRequest(t *testing.T) {
	id := permissionGuideInput
	snapshot := permissionGuideSnapshot{
		actionsEnabled: true,
		rows:           []permissionGuideRow{{id: id}},
	}
	for _, access := range []permissionGuideAccess{
		permissionGuideUnknown, permissionGuideNotDetermined, permissionGuideNotGranted, permissionGuideDenied,
	} {
		snapshot.rows[0].access = access
		if !permissionGuideRepairPending(snapshot, id) {
			t.Fatalf("lost accepted drop in transitional access state %v", access)
		}
	}
	for _, access := range []permissionGuideAccess{permissionGuideGranted, permissionGuideRestricted} {
		snapshot.rows[0].access = access
		if permissionGuideRepairPending(snapshot, id) {
			t.Fatalf("kept accepted drop in terminal access state %v", access)
		}
	}
}

func TestDragRegistrationPreparationRunsOffCallerAndCachesNoProof(t *testing.T) {
	const bundle = "/Applications/MiMac Dev.app"
	const generation = 7
	started, release := make(chan struct{}), make(chan struct{})
	launched := make(chan *permissionGuideDragRegistrationPreparation, 1)
	go func() {
		launched <- startDragRegistrationPreparation(bundle, generation, func(ctx context.Context) (*permissionguide.DragRegistrationProof, error) {
			close(started)
			select {
			case <-release:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	}()
	var preparation *permissionGuideDragRegistrationPreparation
	select {
	case preparation = <-launched:
	case <-time.After(time.Second):
		t.Fatal("starting preflight waited for its result")
	}
	defer preparation.cancel()
	<-started
	if !preparation.reusable(time.Now(), generation, bundle, registrationRequest{}) {
		t.Fatal("in-flight preflight was not reused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if preparation.wait(ctx) {
		t.Fatal("pre-open wait did not return on cancellation")
	}
	close(release)
	<-preparation.done
	if !preparation.reusable(time.Now().Add(time.Hour), generation, bundle, registrationRequest{}) {
		t.Fatal("completed no_proof was not cached for the guide generation")
	}
	if preparation.reusable(time.Now(), generation+1, bundle, registrationRequest{}) || preparation.reusable(time.Now(), generation, "/Other/MiMac Dev.app", registrationRequest{}) {
		t.Fatal("cached result crossed generation or bundle identity")
	}
	if preparation.proof != nil {
		t.Fatal("no_proof unexpectedly produced a repair candidate")
	}
}

func TestPreOpenPreparationErrorCanBeRetried(t *testing.T) {
	const bundle = "/Applications/MiMac Dev.app"
	preparation := startDragRegistrationPreparation(bundle, 7, func(context.Context) (*permissionguide.DragRegistrationProof, error) {
		return nil, errors.New("failed")
	})
	<-preparation.done
	if preparation.reusable(time.Now(), 7, bundle, registrationRequest{}) {
		t.Fatal("transient preflight error suppressed a future drag preflight")
	}
}

func TestRegistrationNoProofRetriesOnExplicitNavigationWithoutBlockingDrag(t *testing.T) {
	const bundle = "/Applications/MiMac Dev.app"
	var row permissionGuideRegistration
	calls := 0
	probe := func(context.Context) (*permissionguide.DragRegistrationProof, error) {
		calls++
		return nil, nil
	}
	check := func(request registrationRequest, want int) *permissionGuideDragRegistrationPreparation {
		t.Helper()
		p := row.prepare(bundle, 7, request, probe)
		<-p.done
		if calls != want || row.takeProof(p) != nil {
			t.Fatalf("got %d probes, want %d and no reset candidate", calls, want)
		}
		return p
	}
	check(registrationRequest{}, 1)
	for range 100 {
		check(registrationRequest{}, 1)
	}
	explicit := registrationRequest{retryNoProof: true}
	checked := check(explicit, 2) // Explicit button/title click retries passive no_proof off the main thread.
	if check(registrationRequest{}, 2) != checked {
		t.Fatal("drag delivery discarded completed no_proof and would block the main thread")
	}
	check(explicit, 3) // Repeat explicit click can retry again off the main thread.
}

func TestPreOpenDeadlineLeavesProbeForDragDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var row permissionGuideRegistration
		release := make(chan struct{})
		probe := func(ctx context.Context) (*permissionguide.DragRegistrationProof, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return nil, nil
			}
		}
		prepare := func(request registrationRequest) *permissionGuideDragRegistrationPreparation {
			return row.prepare("/Applications/MiMac Dev.app", 7, request, probe)
		}
		p := prepare(registrationRequest{})
		explicit := registrationRequest{retryNoProof: true}
		if prepare(explicit) != p {
			t.Fatal("click started a second probe")
		}
		ctx, cancel := context.WithTimeout(t.Context(), permissionGuidePreOpenWait)
		defer cancel()
		if p.wait(ctx) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("slow probe did not time out at pre-open")
		}
		delivery := prepare(registrationRequest{})
		if delivery != p || row.cleared || row.repairing {
			t.Fatal("timeout lost the running probe or started a repair")
		}
		close(release)
		if !delivery.wait(t.Context()) || delivery.err != nil {
			t.Fatalf("pre-open deadline canceled delivery: %v", delivery.err)
		}
		if prepare(explicit) == p {
			t.Fatal("inconclusive delivery suppressed the next explicit click")
		}
		<-row.preparation.done
	})
}

func TestRegistrationDoesNotRepeatAnActiveOrSuccessfulReset(t *testing.T) {
	probe := func(context.Context) (*permissionguide.DragRegistrationProof, error) { return nil, nil }
	for _, row := range []permissionGuideRegistration{{repairing: true}, {cleared: true}} {
		for _, request := range []registrationRequest{{}, {retryNoProof: true}} {
			if row.prepare("/Applications/MiMac Dev.app", 7, request, probe) != nil || row.preparation != nil {
				t.Fatal("active or cleared row started another probe")
			}
		}
	}
}

func TestInFlightPassiveNoProofMarksExplicitRetryEligible(t *testing.T) {
	const bundle = "/Applications/MiMac Dev.app"
	var row permissionGuideRegistration
	release := make(chan struct{})
	calls := 0
	probe := func(context.Context) (*permissionguide.DragRegistrationProof, error) {
		calls++
		if calls == 1 {
			<-release
		}
		return nil, nil
	}
	passive := row.prepare(bundle, 7, registrationRequest{}, probe)
	if passive.explicit {
		t.Fatal("passive preparation marked explicit")
	}
	// Joining the in-flight passive probe preserves its passive marker so the caller
	// can run one fresh explicit probe when passive finishes with no_proof.
	joined := row.prepare(bundle, 7, registrationRequest{retryNoProof: true}, probe)
	if joined != passive || joined.explicit {
		t.Fatal("explicit click did not join in-flight passive probe or hid its passive origin")
	}
	close(release)
	<-passive.done
	if calls != 1 || row.takeProof(passive) != nil {
		t.Fatalf("unexpected passive outcome: calls=%d", calls)
	}
	retry := row.prepare(bundle, 7, registrationRequest{retryNoProof: true}, probe)
	if retry == passive || !retry.explicit {
		t.Fatal("retry after in-flight passive no_proof did not start an explicit probe")
	}
	<-retry.done
	if calls != 2 {
		t.Fatalf("got %d probes, want 2", calls)
	}
}
