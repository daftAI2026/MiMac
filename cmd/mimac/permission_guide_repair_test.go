package main

import (
	"testing"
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

func TestPermissionGuideCachesEmptyProofForTheSameContext(t *testing.T) {
	now := time.Now()
	prepared := &permissionGuideRegistrationPreparation{
		id: permissionGuideInput, generation: 7, bundle: "/Applications/Test.app", preparedAt: now, done: true,
	}
	later := now.Add(10 * time.Minute)
	if !prepared.reusable(later, prepared.id, prepared.generation, prepared.bundle) {
		t.Fatal("hover after cancellation would repeat a completed empty preflight")
	}
	if prepared.reusable(later, permissionGuidePostEvent, prepared.generation, prepared.bundle) ||
		prepared.reusable(later, prepared.id, prepared.generation+1, prepared.bundle) ||
		prepared.reusable(later, prepared.id, prepared.generation, "/Applications/Other.app") {
		t.Fatal("preflight crossed its permission, guide generation, or bundle")
	}
	prepared.done = false
	if prepared.reusable(later, prepared.id, prepared.generation, prepared.bundle) {
		t.Fatal("an expired in-flight query was reused")
	}
}

func TestPermissionGuideRepairActionNeedsProofAndIdleMatchingPage(t *testing.T) {
	const generation = 3
	id := permissionGuideInput
	snapshot := permissionGuideSnapshot{
		actionsEnabled: true, appBundlePath: "/Applications/Test.app",
		rows: []permissionGuideRow{{id: id, access: permissionGuideDenied}},
	}
	preparation := &permissionGuideRegistrationPreparation{
		id: id, generation: generation, bundle: snapshot.appBundlePath, done: true,
		proof: &permissionguide.RegistrationRepairProof{},
	}
	for _, tc := range []struct {
		name                              string
		page, visible, interacting, valid bool
		attempted                         map[permissionGuideID]uint64
		repair                            *permissionGuideRegistrationRepair
		want                              bool
	}{
		{name: "explicit idle action", page: true, visible: true, valid: true, want: true},
		{name: "wrong page", visible: true, valid: true},
		{name: "closed guide", page: true, valid: true},
		{name: "drag active", page: true, visible: true, interacting: true, valid: true},
		{name: "expired proof", page: true, visible: true},
		{name: "same generation already attempted", page: true, visible: true, valid: true, attempted: map[permissionGuideID]uint64{id: generation}},
		{name: "different repair in flight", page: true, visible: true, valid: true, repair: &permissionGuideRegistrationRepair{phase: permissionGuideRegistrationRepairRunning}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := permissionGuideRegistrationRepairActionEligible(snapshot, id, generation, tc.attempted, tc.repair,
				preparation, tc.page, tc.visible, tc.interacting, tc.valid)
			if got != tc.want {
				t.Fatalf("repair eligibility = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestPermissionGuideNativeDragWaitsForTwoPostResetPageObservations(t *testing.T) {
	const generation = 5
	id := permissionGuideInput
	repair := &permissionGuideRegistrationRepair{id: id, generation: generation, phase: permissionGuideRegistrationRepairRunning}
	page := permissionGuideRegistrationPageObservation{}
	settings := permissionguide.WindowSnapshot{ID: 100, PID: 900}
	if permissionGuideRegistrationDragStateReady(id, id, generation, repair, page) {
		t.Fatal("native file was offered while reset was running")
	}
	repair.phase = permissionGuideRegistrationRepairAwaitingPage
	page = nextPermissionGuideRegistrationPageObservation(page, id, settings, true, true, false)
	if page.ready || permissionGuideRegistrationDragStateReady(id, id, generation, repair, page) {
		t.Fatal("one window observation was mistaken for settled readiness")
	}
	page = nextPermissionGuideRegistrationPageObservation(page, id, settings, true, true, false)
	if !page.ready {
		t.Fatal("matching second observation did not settle the Settings window")
	}
	repair.phase = permissionGuideRegistrationRepairReady
	if !permissionGuideRegistrationDragStateReady(id, id, generation, repair, page) ||
		permissionGuideRegistrationDragStateReady(id, id, generation+1, repair, page) ||
		permissionGuideRegistrationDragStateReady(permissionGuidePostEvent, id, generation, repair, page) {
		t.Fatal("ready file offer was not confined to its selected permission and guide generation")
	}
	page = nextPermissionGuideRegistrationPageObservation(page, id, permissionguide.WindowSnapshot{ID: 101, PID: settings.PID}, true, true, false)
	if page.ready || permissionGuideRegistrationDragStateReady(id, id, generation, repair, page) {
		t.Fatal("a replaced window carried over old readiness")
	}
	if !permissionGuideRegistrationDragStateReady(id, id, generation, nil, permissionGuideRegistrationPageObservation{}) {
		t.Fatal("ordinary drag acquired a dependency on stale-registration proof")
	}
}
