// [INPUT] Synthetic permission snapshots, entry intent and window geometry.
// [OUTPUT] Offline checks for first use, General, relaunch and explicit reattachment.
// [POS] Permission guide presentation tests. Update CLAUDE.md.
package main

import (
	"errors"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/testutil"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/platform/permissionguide"
)

func TestPermissionGuideUnknownNeverAppearsGranted(t *testing.T) {
	rows := permissionGuideRows(permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideInput, title: "输入监控", access: permissionGuideUnknown},
		{id: permissionGuidePostEvent, title: "辅助功能", access: permissionGuideUnknown},
	}})
	for _, row := range rows {
		if row.access == permissionGuideGranted || permissionGuideAccessLabel(row.access) != "无法读取" {
			t.Fatalf("unknown %q was presented as %q", row.title, permissionGuideAccessLabel(row.access))
		}
	}
}

func TestPermissionGuideAccessProbesPreserveUnknownAndNotDetermined(t *testing.T) {
	if got := permissionGuideInputAccess(xiaomi.ListenAccessUnknown); got != permissionGuideUnknown {
		t.Fatalf("Input Monitoring API error mapped to %v", got)
	}
	if got := permissionGuideInputAccess(xiaomi.ListenAccessNotDetermined); got != permissionGuideNotDetermined {
		t.Fatalf("Input Monitoring first request mapped to %v", got)
	}
	if got := permissionGuideInputAccess(xiaomi.ListenAccessGranted); got != permissionGuideGranted {
		t.Fatalf("Input Monitoring grant mapped to %v", got)
	}
	if got := permissionGuideAccessibilityAccess(false, errors.New("native query unavailable")); got != permissionGuideUnknown {
		t.Fatalf("Accessibility query error mapped to %v", got)
	}
	if got := permissionGuideAccessibilityAccess(false, nil); got != permissionGuideNotGranted {
		t.Fatalf("Accessibility missing grant mapped to %v", got)
	}
	if got := permissionGuideAccessibilityAccess(true, nil); got != permissionGuideGranted {
		t.Fatalf("Accessibility grant mapped to %v", got)
	}
	if got := permissionGuideBluetoothAccess(permissionguide.BluetoothAccessNotDetermined); got != permissionGuideNotDetermined {
		t.Fatalf("Bluetooth notDetermined mapped to %v", got)
	}
	if got := permissionGuideBluetoothAccess(permissionguide.BluetoothAccessUnknown); got != permissionGuideUnknown {
		t.Fatalf("Bluetooth API error mapped to %v", got)
	}
}

func TestPermissionGuideUnknownInputOffersSettingsAndExplicitRequestForUndetermined(t *testing.T) {
	unknown := permissionGuideActionLabel(permissionGuideRow{id: permissionGuideInput, access: permissionGuideUnknown})
	if unknown != "打开设置" {
		t.Fatalf("unknown query action = %q, want direct settings", unknown)
	}
	undetermined := permissionGuideActionLabel(permissionGuideRow{id: permissionGuideInput, access: permissionGuideNotDetermined})
	if undetermined != "授权…" {
		t.Fatalf("notDetermined action = %q, want explicit request", undetermined)
	}
}

func TestPermissionGuideCapabilityRowsFollowEnabledCapabilities(t *testing.T) {
	// The selected plugin is shown before pairing succeeds so a new user can
	// authorize the HID listener without starting or probing that device.
	beforePairing := permissionGuideCapabilityIDs(true, false, false)
	if len(beforePairing) != 1 || beforePairing[0] != permissionGuideInput {
		t.Fatalf("unpaired selected device rows = %v", beforePairing)
	}
	configured := permissionGuideCapabilityIDs(true, true, true)
	want := []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideBluetooth}
	if len(configured) != len(want) {
		t.Fatalf("configured rows = %v, want %v", configured, want)
	}
	for index := range want {
		if configured[index] != want[index] {
			t.Fatalf("configured rows = %v, want %v", configured, want)
		}
	}
	withoutAudio := permissionGuideCapabilityIDs(true, true, false)
	if len(withoutAudio) != 2 || withoutAudio[1] != permissionGuidePostEvent {
		t.Fatalf("rows without selected audio route = %v", withoutAudio)
	}
}

func TestPermissionGuideRowsAreCopiedAndBluetoothCannotUseAppDrag(t *testing.T) {
	snapshot := permissionGuideSnapshot{rows: []permissionGuideRow{{id: permissionGuideInput}}}
	rows := permissionGuideRows(snapshot)
	rows[0].title = "changed"
	if snapshot.rows[0].title == "changed" {
		t.Fatal("permission rows share mutable storage")
	}
	if !permissionGuideAllowsAppDrag(permissionGuideInput) || !permissionGuideAllowsAppDrag(permissionGuidePostEvent) {
		t.Fatal("Input Monitoring and Assistive Access should accept the app bundle drag")
	}
	if permissionGuideAllowsAppDrag(permissionGuideBluetooth) {
		t.Fatal("Bluetooth must not show the app-drag prompt")
	}
}

func TestPermissionGuideBundleIdentityMustMatchPackagedAppName(t *testing.T) {
	cases := []struct {
		bundleID string
		name     string
		packaged bool
		want     bool
	}{
		{"dev.mimac.app", "MiMac", true, true},
		{"dev.mimac.app.dev", "MiMac Dev", true, true},
		{"dev.mimac.app", "MiMac Dev", true, false},
		{"dev.mimac.app.dev", "MiMac", true, false},
		{"dev.mimac.app.dev", "MiMac Dev", false, false},
		{"other.bundle", "MiMac", true, false},
	}
	for _, tc := range cases {
		if got := permissionGuideBundleIdentityAllowed(tc.bundleID, tc.name, "", tc.packaged); got != tc.want {
			t.Errorf("identity(%q, %q, %t) = %t, want %t", tc.bundleID, tc.name, tc.packaged, got, tc.want)
		}
	}
}

func TestPermissionGuideAllowsOnlyIsolatedVerificationBundle(t *testing.T) {
	testHome := t.TempDir()
	t.Setenv("HOME", testHome)
	cache := filepath.Join(testHome, "Library", "Caches", "MiMac")
	testutil.NoError(t, os.MkdirAll(cache, 0700))
	cache, err := filepath.EvalSymlinks(cache)
	testutil.NoError(t, err)
	fixture := filepath.Join(cache, "MiMac First Use.app")
	const id = "dev.mimac.verification.first-use"
	if runtime.GOOS != "darwin" {
		t.Skip("verification bundle uses the macOS cache location")
	}
	if !permissionGuideBundleIdentityAllowed(id, "MiMac First Use", fixture, true) {
		t.Fatal("the verification identity in the isolated cache was rejected")
	}
	if permissionGuideBundleIdentityAllowed(id, "MiMac First Use", cache+"-outside/fake.app", true) ||
		permissionGuideBundleIdentityAllowed(id, "MiMac Dev", fixture, true) {
		t.Fatal("verification identity escaped its isolated location or profile")
	}
}

func TestPermissionGuideWindowHeightTracksRequiredRows(t *testing.T) {
	noRows := permissionGuideWindowHeight(permissionGuideSnapshot{})
	twoRows := permissionGuideWindowHeight(permissionGuideSnapshot{rows: make([]permissionGuideRow, 2)})
	threeRows := permissionGuideWindowHeight(permissionGuideSnapshot{rows: make([]permissionGuideRow, 3)})
	fourRows := permissionGuideWindowHeight(permissionGuideSnapshot{rows: make([]permissionGuideRow, 4)})
	if noRows >= twoRows || twoRows >= threeRows || threeRows != 459 || fourRows != 534 {
		t.Fatalf("heights no/two/three/four = %d/%d/%d/%d", noRows, twoRows, threeRows, fourRows)
	}
}

func TestPermissionGuideCompanionBoundsAlignsTopAndStaysVisible(t *testing.T) {
	current := mygo.Rectangle{X: 40, Y: 20, Width: 500, Height: 369}
	settings := permissionguide.Rect{X: 400, Y: 80, Width: 600, Height: 700}
	workArea := mygo.Rectangle{X: 0, Y: 0, Width: 1600, Height: 900}
	got, ok := permissionGuideCompanionBounds(settings, workArea, current)
	if !ok || got.X != 1016 || got.Y != 80 || got.Width != current.Width || got.Height != current.Height {
		t.Fatalf("companion bounds = %#v, %t", got, ok)
	}
	tooSmall := mygo.Rectangle{X: 0, Y: 0, Width: 1000, Height: 900}
	if got, ok := permissionGuideCompanionBounds(permissionguide.Rect{X: 100, Y: 40, Width: 800, Height: 700}, tooSmall, current); !ok || got.X != 500 || got.Y != 40 {
		t.Fatalf("guide should clamp to the work area when neither side fits: %v %t", got, ok)
	}
	if got, ok := permissionGuideCompanionBounds(permissionguide.Rect{X: 700, Y: 80, Width: 300, Height: 600}, mygo.Rectangle{Width: 1800, Height: 900}, current); !ok || got.X != 1016 {
		t.Fatalf("when both sides fit, prefer right independently of old position: %v %t", got, ok)
	}
}

func TestPermissionGuideSelectedDeviceIncludesCaptureAndKeyOutputBeforeMappings(t *testing.T) {
	s := &shell{deviceProfiles: []devicePlugin{{ModuleID: "device", Profile: devices.Profile{ID: "selected"}}}, selectedProfile: "selected"}
	ids := s.requiredPermissionGuideIDs()
	if len(ids) != 2 || ids[0] != permissionGuideInput || ids[1] != permissionGuidePostEvent {
		t.Fatalf("initial device permissions = %v", ids)
	}
}

func TestBluetoothVoiceDeviceOffersPermissionBeforeAudioStarts(t *testing.T) {
	s := &shell{}
	testutil.NoError(t, s.setupPlugins())
	if s.audioRequested() || s.currentVoiceTool != "" {
		t.Fatal("expected a shell with no active audio route")
	}
	ids := s.requiredPermissionGuideIDs()
	if len(ids) != 3 || ids[2] != permissionGuideBluetooth {
		t.Fatalf("initial permissions for the Bluetooth voice device = %v", ids)
	}
}

func TestPermissionGuideMissingAccessUsesOneGrantAction(t *testing.T) {
	for _, id := range []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideBluetooth, permissionGuideMicrophone} {
		for _, access := range []permissionGuideAccess{permissionGuideNotDetermined, permissionGuideNotGranted, permissionGuideDenied} {
			if got := permissionGuideActionLabel(permissionGuideRow{id: id, access: access}); got != "授权…" {
				t.Errorf("id=%v access=%v label=%q, want 授权…", id, access, got)
			}
		}
	}
}

func TestPermissionGuideGrantCompletesOrOpensTheSameSettingsPath(t *testing.T) {
	cases := []struct {
		name          string
		id            permissionGuideID
		before, after permissionGuideAccess
		want          string
	}{
		{"input settings list", permissionGuideInput, permissionGuideNotDetermined, permissionGuideNotDetermined, "settings"},
		{"denied input", permissionGuideInput, permissionGuideDenied, permissionGuideDenied, "settings"},
		{"post event settings list", permissionGuidePostEvent, permissionGuideNotGranted, permissionGuideNotGranted, "settings"},
		{"native bluetooth grant succeeds", permissionGuideBluetooth, permissionGuideNotDetermined, permissionGuideGranted, "request,refresh"},
		{"query unknown", permissionGuideInput, permissionGuideUnknown, permissionGuideNotGranted, "settings"},
		{"native bluetooth query becomes unknown", permissionGuideBluetooth, permissionGuideNotDetermined, permissionGuideUnknown, "request,refresh"},
		{"already granted", permissionGuideInput, permissionGuideGranted, permissionGuideGranted, ""},
		{"restricted", permissionGuideInput, permissionGuideRestricted, permissionGuideRestricted, ""},
		{"bluetooth prompt pending", permissionGuideBluetooth, permissionGuideNotDetermined, permissionGuideNotDetermined, "request,refresh"},
		{"bluetooth denied", permissionGuideBluetooth, permissionGuideDenied, permissionGuideDenied, "settings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			runPermissionGuideGrant(tc.id, tc.before, func(id permissionGuideID) {
				if id != tc.id {
					t.Fatal("wrong request target")
				}
				events = append(events, "request")
			}, func() permissionGuideAccess { events = append(events, "refresh"); return tc.after }, func(id permissionGuideID) {
				if id != tc.id {
					t.Fatal("wrong settings target")
				}
				events = append(events, "settings")
			})
			if got := strings.Join(events, ","); got != tc.want {
				t.Fatalf("actions=%q want %q", got, tc.want)
			}
		})
	}
}

func TestPermissionGuideJoinRequiresAnExplicitSearchAndStableWindow(t *testing.T) {
	now := time.Unix(10, 0)
	sample := permissionguide.WindowSnapshot{ID: 40, Frame: permissionguide.Rect{X: 30, Y: 50, Width: 600, Height: 700}}
	s := permissionGuideState{}
	if ready, expired := s.permissionGuideSettingsJoinReady(sample, true, now); ready || !expired {
		t.Fatal("idle panel followed an unrelated settings window")
	}
	s.settingsSearchUntil = now.Add(permissionGuideSettingsSearchDuration)
	if ready, _ := s.permissionGuideSettingsJoinReady(sample, true, now); ready {
		t.Fatal("first observation treated as stable")
	}
	moved := sample
	moved.Frame.X++
	if ready, _ := s.permissionGuideSettingsJoinReady(moved, true, now.Add(100*time.Millisecond)); ready {
		t.Fatal("changed frame treated as stable")
	}
	replacement := moved
	replacement.ID++
	if ready, _ := s.permissionGuideSettingsJoinReady(replacement, true, now.Add(200*time.Millisecond)); ready {
		t.Fatal("different window with same frame treated as stable")
	}
	if ready, expired := s.permissionGuideSettingsJoinReady(replacement, true, now.Add(300*time.Millisecond)); !ready || expired {
		t.Fatal("two identical observations did not join")
	}
	s.followActive = true
	s.followWindowID = replacement.ID
	if ready, _ := s.permissionGuideSettingsJoinReady(moved, true, now.Add(400*time.Millisecond)); ready {
		t.Fatal("replacement window bypassed initial stability")
	}
	if ready, _ := s.permissionGuideSettingsJoinReady(moved, true, now.Add(500*time.Millisecond)); !ready {
		t.Fatal("stable replacement did not join")
	}
	s.followActive = false
	s.settingsOpenedFor = permissionGuideInput
	if ready, expired := s.permissionGuideSettingsJoinReady(moved, true, s.settingsSearchUntil); ready || !expired {
		t.Fatal("deadline allowed another join")
	}
	if s.settingsOpenedFor != 0 {
		t.Fatal("expired search can be rearmed by permission polling")
	}
	s.settingsSearchUntil = now.Add(permissionGuideSettingsSearchDuration)
	s.settingsCandidate = sample
	s.permissionGuideSettingsJoinReady(permissionguide.WindowSnapshot{}, false, now)
	if ready, _ := s.permissionGuideSettingsJoinReady(sample, true, now); ready {
		t.Fatal("missing observation preserved a stale candidate")
	}
}

func TestExplicitSettingsRouteKeepsSlowJoinAfterFastSearchDeadline(t *testing.T) {
	now := time.Unix(20, 0)
	settings := permissionguide.WindowSnapshot{ID: 75, Frame: permissionguide.Rect{X: 80, Y: 60, Width: 640, Height: 720}}
	deadline := now.Add(permissionGuideSettingsSearchDuration)
	s := permissionGuideState{
		phase:                       permissionGuideWaiting,
		currentID:                   permissionGuideInput,
		settingsOpenedFor:           permissionGuideInput,
		settingsExplicitJoinPending: true,
		settingsSearchUntil:         deadline,
		readbackUntil:               now.Add(2 * time.Minute),
	}

	if ready, expired := s.permissionGuideSettingsJoinReady(permissionguide.WindowSnapshot{}, false, deadline); ready || expired {
		t.Fatalf("explicit route expired instead of entering slow join: ready=%t expired=%t", ready, expired)
	}
	if !s.settingsSearchUntil.IsZero() || s.settingsOpenedFor != permissionGuideInput {
		t.Fatalf("slow join state deadline=%v route=%v", s.settingsSearchUntil, s.settingsOpenedFor)
	}
	if got := s.permissionGuideSettingsFollowInterval(); got != permissionGuidePollInterval {
		t.Fatalf("late search interval = %v, want regular poll interval %v", got, permissionGuidePollInterval)
	}
	if !s.readbackUntil.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("geometry search changed authorization readback deadline: %v", s.readbackUntil)
	}

	late := deadline.Add(350 * time.Millisecond)
	if ready, expired := s.permissionGuideSettingsJoinReady(settings, true, late); ready || expired {
		t.Fatal("first late observation skipped the stability check")
	}
	if got := s.permissionGuideSettingsFollowInterval(); got != permissionGuideSettingsLookupInterval {
		t.Fatalf("late window stability interval = %v, want fast interval %v", got, permissionGuideSettingsLookupInterval)
	}
	if ready, expired := s.permissionGuideSettingsJoinReady(settings, true, late.Add(permissionGuideSettingsLookupInterval)); !ready || expired {
		t.Fatalf("stable late Settings window did not join: ready=%t expired=%t", ready, expired)
	}
}

func TestExplicitAllGrantedSettingsSearchExpiresAtItsBoundedDeadline(t *testing.T) {
	now := time.Unix(40, 0)
	deadline := now.Add(permissionGuideSettingsSearchDuration)
	s := permissionGuideState{
		phase:                       permissionGuideComplete,
		settingsOpenedFor:           permissionGuideInput,
		settingsExplicitJoinPending: true,
		settingsSearchUntil:         deadline,
	}
	if ready, expired := s.permissionGuideSettingsJoinReady(permissionguide.WindowSnapshot{}, false, deadline.Add(-time.Millisecond)); ready || expired {
		t.Fatalf("completed explicit route ended before its deadline: ready=%t expired=%t", ready, expired)
	}
	if ready, expired := s.permissionGuideSettingsJoinReady(permissionguide.WindowSnapshot{}, false, deadline); ready || !expired {
		t.Fatalf("all-granted explicit search crossed its deadline: ready=%t expired=%t", ready, expired)
	}
}

func TestGrantedExplicitSettingsFollowDoesNotShowDragIllustration(t *testing.T) {
	s := &shell{
		snapshot: permissionGuideSnapshot{actionsEnabled: true, rows: []permissionGuideRow{
			{id: permissionGuideInput, access: permissionGuideGranted},
			{id: permissionGuidePostEvent, access: permissionGuideGranted},
			{id: permissionGuideBluetooth, access: permissionGuideGranted},
		}},
		currentID:  0,
		iconBounds: ui.Rect{X: 20, Y: 20, W: 96, H: 96},
	}
	s.syncPermissionGuideIllustration(permissionguide.Rect{X: 100, Y: 100, Width: 600, Height: 700}, mygo.Rectangle{Width: 1600, Height: 900})
	if s.illustration != nil {
		t.Fatal("already-granted permission showed the app-drag illustration")
	}
}

func TestPermissionGuideUnreadableAccessOffersDirectSettings(t *testing.T) {
	if got := permissionGuideActionLabel(permissionGuideRow{id: permissionGuideInput, access: permissionGuideUnknown}); got != "打开设置" {
		t.Fatalf("unreadable access action=%q, want direct settings", got)
	}
}

func TestPermissionGuideListPermissionsOpenSettingsWithoutAnExtraPrompt(t *testing.T) {
	for _, id := range []permissionGuideID{permissionGuideInput, permissionGuidePostEvent} {
		for _, access := range []permissionGuideAccess{permissionGuideNotDetermined, permissionGuideNotGranted, permissionGuideDenied, permissionGuideUnknown} {
			opened := false
			runPermissionGuideGrant(id, access, func(permissionGuideID) {
				t.Fatalf("list permission %d unexpectedly requested a second system prompt", id)
			}, func() permissionGuideAccess {
				t.Fatalf("list permission %d unexpectedly used a native-request refresh", id)
				return permissionGuideUnknown
			}, func(got permissionGuideID) {
				if got != id {
					t.Fatal("wrong settings target")
				}
				opened = true
			})
			if !opened {
				t.Fatalf("list permission %d did not open its settings target", id)
			}
		}
	}
}

func TestPermissionGuidePresentationOnlyRoutesAnExistingSettingsApp(t *testing.T) {
	input := permissionGuideRow{id: permissionGuideInput, access: permissionGuideDenied}
	control := permissionGuideRow{id: permissionGuidePostEvent, access: permissionGuideNotGranted}
	bluetooth := permissionGuideRow{id: permissionGuideBluetooth, access: permissionGuideNotDetermined}
	grantedInput := permissionGuideRow{id: permissionGuideInput, access: permissionGuideGranted}
	grantedControl := permissionGuideRow{id: permissionGuidePostEvent, access: permissionGuideGranted}
	restricted := permissionGuideRow{id: permissionGuideInput, access: permissionGuideRestricted}
	both := []permissionGuideRow{input, control}
	for _, test := range []struct {
		name                                   string
		entry                                  permissionGuideEntry
		running                                bool
		rows                                   []permissionGuideRow
		preferred                              permissionGuideID
		wantExplicit, wantOrdinary, wantResume permissionGuideID
	}{
		{"first use cold", permissionGuideAuthorization, false, both, 0, 0, 0, 0},
		{"first use running", permissionGuideAuthorization, true, both, 0, permissionGuideInput, 0, permissionGuideInput},
		{"first use skip granted", permissionGuideAuthorization, true, []permissionGuideRow{grantedInput, control}, 0, permissionGuidePostEvent, 0, permissionGuidePostEvent},
		{"first use skip restricted", permissionGuideAuthorization, true, []permissionGuideRow{restricted, control}, 0, permissionGuidePostEvent, 0, permissionGuidePostEvent},
		{"first use Bluetooth only", permissionGuideAuthorization, true, []permissionGuideRow{grantedInput, grantedControl, bluetooth}, 0, 0, 0, 0},
		{"restricted", permissionGuideAuthorization, true, []permissionGuideRow{restricted}, 0, 0, 0, 0},
		{"all granted", permissionGuideAuthorization, true, []permissionGuideRow{grantedInput, grantedControl}, 0, 0, 0, 0},
		{"General cold", permissionGuideAuthorization, false, both, permissionGuideInput, 0, 0, permissionGuideInput},
		{"General running", permissionGuideAuthorization, true, both, permissionGuidePostEvent, permissionGuidePostEvent, 0, permissionGuidePostEvent},
		{"General Bluetooth", permissionGuideAuthorization, true, []permissionGuideRow{input, bluetooth}, permissionGuideBluetooth, 0, 0, 0},
		{"overview", permissionGuideOverview, true, both, 0, 0, permissionGuideInput, 0},
		{"relaunch pending", permissionGuideRelaunch, true, both, permissionGuideInput, 0, permissionGuideInput, 0},
		{"relaunch next list", permissionGuideRelaunch, true, []permissionGuideRow{grantedInput, control}, permissionGuideInput, 0, permissionGuidePostEvent, 0},
		{"relaunch closed", permissionGuideRelaunch, false, both, permissionGuideInput, 0, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := permissionGuideState{snapshot: permissionGuideSnapshot{actionsEnabled: true, rows: test.rows}}
			var explicit, ordinary permissionGuideID
			calls := 0
			s.runPermissionGuidePresentation(test.preferred, test.entry, test.running, func(id permissionGuideID) {
				calls++
				explicit = id
				if s.resumeID != id {
					t.Fatal("explicit route did not bind resume target before waiting")
				}
			}, func(id permissionGuideID) {
				calls++
				ordinary = id
			})
			if calls > 1 || explicit != test.wantExplicit || ordinary != test.wantOrdinary || s.resumeID != test.wantResume {
				t.Fatalf("calls=%d explicit=%v ordinary=%v resume=%v", calls, explicit, ordinary, s.resumeID)
			}
		})
	}
}

func TestPermissionGuideAdvancesOnlyAfterObservedGrant(t *testing.T) {
	snapshot := permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideInput, access: permissionGuideDenied},
		{id: permissionGuidePostEvent, access: permissionGuideNotGranted},
	}}

	check := func(want permissionGuideID) {
		t.Helper()
		if got := nextPermissionGuideTarget(snapshot, permissionGuideInput, permissionGuideInput); got != want {
			t.Fatalf("target = %d, want %d", got, want)
		}
	}
	check(permissionGuideInput)
	snapshot.rows[0].access = permissionGuideGranted
	check(permissionGuidePostEvent)
	snapshot.rows[1].access = permissionGuideGranted
	check(0)

	snapshot.rows[0].access = permissionGuideNotDetermined
	check(permissionGuideInput)
	snapshot.rows[0].access = permissionGuideRestricted
	check(permissionGuideInput)
}

func TestPermissionGuideInitialPlacementUsesThePendingListDestination(t *testing.T) {
	snapshot := permissionGuideSnapshot{
		actionsEnabled: true,
		rows:           []permissionGuideRow{{id: permissionGuideInput, access: permissionGuideDenied}},
	}
	for _, preferred := range []permissionGuideID{0, permissionGuideInput} {
		if permissionGuidePresentationTarget(snapshot, preferred) != permissionGuideInput {
			t.Fatal("first use and General must reserve space beside visible Settings")
		}
	}
	snapshot.actionsEnabled = false
	if permissionGuidePresentationTarget(snapshot, permissionGuideInput) != 0 {
		t.Fatal("disabled actions reserved a destination")
	}
	snapshot.actionsEnabled = true
	snapshot.rows[0].access = permissionGuideGranted
	if permissionGuidePresentationTarget(snapshot, permissionGuideInput) != 0 {
		t.Fatal("already-granted row unexpectedly attaches a standalone guide")
	}
}

func TestPermissionGuideStandaloneStartsOnTheRightAndFits(t *testing.T) {
	panel := mygo.Rectangle{X: 710, Y: 197, Width: 500, Height: 359}
	for _, test := range []struct {
		area mygo.Rectangle
		want int
	}{
		{mygo.Rectangle{Width: 1920}, 960},
		{mygo.Rectangle{Width: 800}, 300},
		{mygo.Rectangle{X: 100, Width: 1200}, 700},
		{mygo.Rectangle{}, panel.X},
	} {
		if got := permissionGuideStandaloneX(test.area, panel); got != test.want {
			t.Fatalf("standalone x = %d, want %d for %+v", got, test.want, test.area)
		}
	}
}

func TestPermissionGuideSidecarJoinsExistingSettingsWithoutMovingIt(t *testing.T) {
	area := mygo.Rectangle{Width: 1920, Height: 1050}
	panel := mygo.Rectangle{Width: 500, Height: 537}
	settings := permissionguide.Rect{X: 203, Y: 145, Width: 740, Height: 625}
	if got, ok := permissionGuideCompanionBounds(settings, area, panel); !ok || got.X != 959 || got.Y != 145 {
		t.Fatalf("room to the right: guide = %v, found = %t", got, ok)
	}
	settings.X = 781
	if got, ok := permissionGuideCompanionBounds(settings, area, panel); !ok || got.X != 265 || got.Y != 145 {
		t.Fatalf("room to the left: guide = %v, found = %t", got, ok)
	}
}

// An unrequested capability must never become a target. No combination
// of stale selections can advance past an unconfirmed permission.
func TestPermissionTargetsForEveryCapabilityAndReceipt(t *testing.T) {
	ids := []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideBluetooth}
	for mask := range 8 {
		enabled := permissionGuideCapabilityIDs(mask&1 != 0, mask&2 != 0, mask&4 != 0)
		for receipts := range 6 * 6 * 6 {
			var snapshot permissionGuideSnapshot
			missing := map[permissionGuideID]bool{}
			var first permissionGuideID
			for i, id := range ids {
				if mask&(1<<i) == 0 {
					continue
				}
				if j := len(snapshot.rows); j >= len(enabled) || enabled[j] != id {
					t.Fatalf("mask=%d ids=%v", mask, enabled)
				}
				access := permissionGuideAccess(receipts / []int{1, 6, 36}[i] % 6)
				snapshot.rows = append(snapshot.rows, permissionGuideRow{id: id, access: access})
				if access != permissionGuideGranted {
					missing[id] = true
					if first == 0 {
						first = id
					}
				}
			}
			if len(enabled) != len(snapshot.rows) {
				t.Fatal("unexpected capability")
			}
			for opened := permissionGuideID(0); opened <= permissionGuideBluetooth; opened++ {
				for current := permissionGuideID(0); current <= permissionGuideBluetooth; current++ {
					want := first
					if missing[current] {
						want = current
					}
					if missing[opened] {
						want = opened
					}
					if got := nextPermissionGuideTarget(snapshot, opened, current); got != want {
						t.Fatalf("mask=%d receipts=%d opened=%d current=%d target=%d want=%d", mask, receipts, opened, current, got, want)
					}
				}
			}
		}
	}
}
