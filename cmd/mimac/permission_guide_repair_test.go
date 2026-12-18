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

func TestRegistrationNoProofRetriesOncePerUserAction(t *testing.T) {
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
	action := registrationRequest{userAction: true}
	check(action, 2) // Click after passive no_proof.
	check(action, 3) // Repeat click.
	drag := check(action, 4)
	if check(registrationRequest{userAction: true, dragStart: drag}, 4) != drag {
		t.Fatal("delivery replaced its completed threshold probe")
	}
	check(registrationRequest{}, 4)
	check(registrationRequest{userAction: true, dragStart: nil}, 5)  // Direct delivery.
	check(registrationRequest{userAction: true, dragStart: drag}, 6) // Earlier gesture.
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
		action := registrationRequest{userAction: true}
		if prepare(action) != p {
			t.Fatal("click started a second probe")
		}
		ctx, cancel := context.WithTimeout(t.Context(), permissionGuidePreOpenWait)
		defer cancel()
		if p.wait(ctx) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal("slow probe did not time out at pre-open")
		}
		drag := prepare(action)
		delivery := prepare(registrationRequest{userAction: true, dragStart: drag})
		if drag != p || delivery != p || row.cleared || row.repairing {
			t.Fatal("timeout lost the running probe or started a repair")
		}
		close(release)
		if !delivery.wait(t.Context()) || delivery.err != nil {
			t.Fatalf("pre-open deadline canceled delivery: %v", delivery.err)
		}
		if prepare(action) == p {
			t.Fatal("inconclusive delivery suppressed the next user action")
		}
		<-row.preparation.done
	})
}

func TestRegistrationDoesNotRepeatAnActiveOrSuccessfulReset(t *testing.T) {
	probe := func(context.Context) (*permissionguide.DragRegistrationProof, error) { return nil, nil }
	for _, row := range []permissionGuideRegistration{{repairing: true}, {cleared: true}} {
		for _, request := range []registrationRequest{{}, {userAction: true}, {userAction: true, dragStart: &permissionGuideDragRegistrationPreparation{}}} {
			if row.prepare("/Applications/MiMac Dev.app", 7, request, probe) != nil || row.preparation != nil {
				t.Fatal("active or cleared row started another probe")
			}
		}
	}
}
