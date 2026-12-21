// [INPUT] Permission-guide snapshots and serialized native preference state.
// [OUTPUT] Regression coverage for status projection, management routing, and scroll requests.
// [POS] Tests for the MyGo-to-Swift preference bridge.
package main

import "testing"

import nativeprefs "mimac.local/mimac/internal/platform/preferences"

func TestGeneralPermissionsProjectStatusRowsAndOneManagementTarget(t *testing.T) {
	input := permissionGuideRowFor(permissionGuideInput)
	input.access = permissionGuideGranted
	control := permissionGuideRowFor(permissionGuidePostEvent)
	control.access = permissionGuideNotGranted
	bluetooth := permissionGuideRowFor(permissionGuideBluetooth)
	bluetooth.access = permissionGuideUnknown

	rows := preferencesPermissionRows(permissionGuideSnapshot{rows: []permissionGuideRow{input, control, bluetooth}})
	if len(rows) != 3 || rows[0].Title != input.title || rows[1].Title != control.title || rows[2].Title != bluetooth.title {
		t.Fatalf("unexpected app permission rows: %+v", rows)
	}
	if rows[0].ID != int32(input.id) || rows[1].ID != int32(control.id) || rows[2].ID != int32(bluetooth.id) {
		t.Fatalf("permissions did not keep their management targets: %+v", rows)
	}
	if !rows[0].Granted || rows[0].Status != "已授权" || rows[1].Granted || rows[1].Status != "未授权" || rows[2].Granted || rows[2].Status != "未授权" {
		t.Fatalf("permissions did not keep their individual system states: %+v", rows)
	}
	if got := preferencesPermissionActionID(permissionGuideSnapshot{rows: []permissionGuideRow{input, control, bluetooth}}); got != int32(control.id) {
		t.Fatalf("management target = %d, want first ungranted permission %d", got, control.id)
	}
	withoutAudio := preferencesPermissionRows(permissionGuideSnapshot{rows: []permissionGuideRow{input, control}})
	if len(withoutAudio) != 2 {
		t.Fatalf("Bluetooth is only shown when included in the capabilities snapshot: %+v", withoutAudio)
	}
	if got := preferencesPermissionActionID(permissionGuideSnapshot{rows: []permissionGuideRow{input}}); got != 0 {
		t.Fatalf("all-granted management target = %d, want default target 0", got)
	}
}

func TestGeneralPermissionRowsCollapseEveryNonGrantedState(t *testing.T) {
	for _, access := range []permissionGuideAccess{
		permissionGuideNotDetermined,
		permissionGuideNotGranted,
		permissionGuideDenied,
		permissionGuideRestricted,
		permissionGuideUnknown,
	} {
		t.Run(permissionGuideAccessLabel(access), func(t *testing.T) {
			row := permissionGuideRowFor(permissionGuideInput)
			row.access = access
			got := preferencesPermissionRows(permissionGuideSnapshot{rows: []permissionGuideRow{row}})
			if len(got) != 1 || got[0].Granted || got[0].Status != "未授权" {
				t.Fatalf("access %q projected to %+v; want status-only 未授权", permissionGuideAccessLabel(access), got)
			}
		})
	}
}

func TestGeneralPermissionActionUsesFreshFirstMissingTarget(t *testing.T) {
	input := permissionGuideRowFor(permissionGuideInput)
	input.access = permissionGuideGranted
	control := permissionGuideRowFor(permissionGuidePostEvent)
	control.access = permissionGuideNotGranted
	bluetooth := permissionGuideRowFor(permissionGuideBluetooth)
	bluetooth.access = permissionGuideDenied
	snapshot := permissionGuideSnapshot{rows: []permissionGuideRow{input, control, bluetooth}}

	for _, tc := range []struct {
		name  string
		value int32
		want  permissionGuideID
	}{
		{name: "explicit first missing", value: int32(control.id), want: control.id},
		{name: "stale target now granted", value: int32(input.id), want: control.id},
		{name: "default picks first missing", value: 0, want: control.id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := preferencesPermissionActionTarget(tc.value, snapshot)
			if !ok || got != tc.want {
				t.Fatalf("target = %d, valid=%t; want %d", got, ok, tc.want)
			}
		})
	}

	allGranted := permissionGuideSnapshot{rows: []permissionGuideRow{input, control, bluetooth}}
	for i := range allGranted.rows {
		allGranted.rows[i].access = permissionGuideGranted
	}
	if got, ok := preferencesPermissionActionTarget(0, allGranted); !ok || got != 0 {
		t.Fatalf("all-granted target = %d, valid=%t; want default 0", got, ok)
	}
	if _, ok := preferencesPermissionActionTarget(999, snapshot); ok {
		t.Fatal("out-of-range permission ID was accepted")
	}
}

func TestNativePreferencesShowsPermissionRowsOnGeneralPage(t *testing.T) {
	snapshot := permissionGuideSnapshot{rows: []permissionGuideRow{
		permissionGuideRowFor(permissionGuideInput),
		permissionGuideRowFor(permissionGuidePostEvent),
		permissionGuideRowFor(permissionGuideBluetooth),
		permissionGuideRowFor(permissionGuideMicrophone),
	}}
	for _, page := range []nativeprefs.Page{nativeprefs.General, nativeprefs.Permissions} {
		rows := nativePreferencesPermissionRows(page, snapshot)
		if len(rows) != 4 {
			t.Errorf("page %q has %d permission rows, want 4", page, len(rows))
			continue
		}
		for index, row := range snapshot.rows {
			if rows[index].ID != int32(row.id) || rows[index].Title != row.title {
				t.Errorf("page %q row %d lost its management target: %+v", page, index, rows[index])
			}
		}
	}
	if rows := nativePreferencesPermissionRows(nativeprefs.Dictation, snapshot); len(rows) != 0 {
		t.Fatalf("dictation page unexpectedly has permission rows: %+v", rows)
	}
}

func TestNativePreferencesPermissionScrollRequestIsConsumedOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request uint64
		applied uint64
		want    uint64
	}{
		{name: "pending request", request: 3, applied: 2, want: 3},
		{name: "already applied", request: 3, applied: 3, want: 0},
		{name: "no request", request: 0, applied: 0, want: 0},
		{name: "stale request", request: 2, applied: 3, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nativePreferencesPermissionScrollRequest(tc.request, tc.applied); got != tc.want {
				t.Fatalf("projected scroll request = %d, want %d", got, tc.want)
			}
		})
	}

	s := &shell{settingsState: settingsState{permissionScrollRequest: 5, permissionScrollApplied: 2}}
	s.consumeNativePreferencesPermissionScrollRequest(1)
	if s.permissionScrollApplied != 2 {
		t.Fatalf("older request advanced applied counter to %d", s.permissionScrollApplied)
	}
	s.consumeNativePreferencesPermissionScrollRequest(6)
	if s.permissionScrollApplied != 2 {
		t.Fatalf("unissued request advanced applied counter to %d", s.permissionScrollApplied)
	}
	s.consumeNativePreferencesPermissionScrollRequest(4)
	if s.permissionScrollApplied != 4 {
		t.Fatalf("successful update applied counter = %d, want 4", s.permissionScrollApplied)
	}
}
