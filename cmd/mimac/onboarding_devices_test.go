// [INPUT] Synthetic device, permission and binding-store transitions.
// [OUTPUT] Draft, commit, failure, resume and opt-in diagnostics regressions.
// [POS] No real device, system permission, discovery or microphone access.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/testutil"
)

func onboardingDeviceFixture(t *testing.T) *shell {
	t.Helper()
	p, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	s := &shell{settingsState: settingsState{bindings: emptyInputBindings(), inputBindingsPath: filepath.Join(t.TempDir(), "input-bindings.json")},
		deviceProfiles: []devicePlugin{{ModuleID: xiaomiPlugin, Profile: p, UsesBluetoothAudio: true, VoiceButtonID: xiaomi.VoiceButtonID}}, selectedProfile: p.ID}
	s.onboarding.step = onboardingStepDevice
	s.prepareOnboardingDeviceDraft()
	primeOnboardingTestSymbols(s, nil)
	return s
}

func TestOnboardingDraftIgnoresDiscoveryAndNeverEnablesOnClick(t *testing.T) {
	s := onboardingDeviceFixture(t)
	v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
	origin, ok := v.Find("继续")
	if !ok {
		t.Fatal("missing Continue")
	}
	s.deviceStatus = "已连接"
	v.Frame()
	if s.onboarding.deviceDraft != onboardingDeviceKeyboard || !v.HasText(s.buttonLabel(s.voiceButtonID())+"键 · 已连接，勾选后使用") {
		t.Error("connected device changed draft or lost status")
	}
	testutil.NoError(t, v.Click("选择键盘"))
	if next, ok := v.Find("继续"); !ok || next != origin || !v.HasText("稍后设置") {
		t.Fatalf("empty draft moved navigation or lost skip: %v -> %v", origin, next)
	}
	if node, ok := v.AccessByRole(ui.RoleButton, "继续"); !ok || !node.Disabled {
		t.Fatal("empty draft must disable Continue")
	}
	testutil.NoError(t, v.Click("选择"+s.activeProfile().Name))
	s.deviceStatus = "未连接"
	v.Frame()
	if node, ok := v.AccessByRole(ui.RoleButton, "继续"); !ok || node.Disabled {
		t.Fatal("offline remote blocked Continue")
	}
	if s.onboarding.deviceDraft != onboardingDeviceRemote || s.committedOnboardingDevices() != 0 {
		t.Fatal("click or detection changed intent")
	}
	if _, err := os.Stat(s.inputBindingsPath); !os.IsNotExist(err) {
		t.Fatal("draft was persisted")
	}
	s.prepareOnboardingDeviceDraft()
	if s.onboarding.deviceDraft != onboardingDeviceKeyboard {
		t.Fatal("back kept unconfirmed edits")
	}
}

func TestOnboardingOneCommitPreservesRulesAndRestoresEachSelection(t *testing.T) {
	s := onboardingDeviceFixture(t)
	config := s.keyboardSettings()
	config.Trigger, config.Gesture, config.Source, config.KeycapStyle = "left_alt+space", keyboard.DoubleTapLock, "example-mic", "pbt"
	testutil.NoError(t, s.saveKeyboardSettings(config))
	for _, choice := range []onboardingDeviceChoice{onboardingDeviceKeyboard | onboardingDeviceRemote, onboardingDeviceRemote, onboardingDeviceKeyboard} {
		s.onboarding.deviceDraft = choice
		before := s.bindings.Revision
		if !s.saveOnboardingDeviceChoice() || !s.saveOnboardingDeviceChoice() {
			t.Fatal(s.onboarding.errorText)
		}
		if s.bindings.Revision != before+1 {
			t.Fatalf("one Continue wrote %d revisions", s.bindings.Revision-before)
		}
		disk, err := readInputBindings(s.inputBindingsPath)
		testutil.NoError(t, err)
		s.bindings = disk
		s.prepareOnboardingDeviceDraft()
		if s.onboarding.deviceDraft != choice {
			t.Fatalf("resume lost selected set %d", choice)
		}
		got := s.keyboardSettings()
		got.Intent = config.Intent
		if got != config {
			t.Fatal("device selection replaced existing keyboard preferences")
		}
		ids := s.requiredPermissionGuideIDs()
		if !slices.Equal(ids, inputPermissionGuideIDs(choice&onboardingDeviceRemote != 0, choice&onboardingDeviceKeyboard != 0)) {
			t.Fatalf("unexpected permission union %v for %v", ids, choice)
		}
	}
}

func TestOnboardingCommitFailurePreservesLiveBindingsAndDraft(t *testing.T) {
	s := onboardingDeviceFixture(t)
	s.bindings.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: inputIntentAuto}
	s.prepareOnboardingDeviceDraft()
	if s.onboarding.deviceDraft != onboardingDeviceRemote || !s.saveOnboardingDeviceChoice() || s.bindings.Revision != 0 {
		t.Fatal("review changed legacy automatic intent")
	}
	s.onboarding.deviceDraft |= onboardingDeviceKeyboard
	s.remoteState.stopPending = true
	if s.saveOnboardingDeviceChoice() {
		t.Fatal("changed devices during teardown")
	}
	s.remoteState.stopPending = false
	other := emptyInputBindings()
	other.Revision = 1
	testutil.NoError(t, saveInputBindings(s.inputBindingsPath, 0, other))
	if s.saveOnboardingDeviceChoice() || s.onboarding.errorText == "" || s.bindings.Revision != 0 || s.keyboardSettings().Intent != inputIntentOff ||
		s.bindings.Devices[legacyXiaomiProfileID].Intent != inputIntentAuto || s.onboarding.deviceDraft != onboardingDeviceRemote|onboardingDeviceKeyboard {
		t.Fatal("failed commit modified intent, discarded the draft or advanced")
	}
	got, err := readInputBindings(s.inputBindingsPath)
	testutil.NoError(t, err)
	if !reflect.DeepEqual(got, other) {
		t.Fatal("overwrote an external edit")
	}
}

func TestOnboardingCompletionSharesPermissionSnapshotWithoutPolling(t *testing.T) {
	s := onboardingDeviceFixture(t)
	s.onboarding.deviceDraft = onboardingDeviceRemote | onboardingDeviceKeyboard
	if !s.saveOnboardingDeviceChoice() {
		t.Fatal(s.onboarding.errorText)
	}
	s.onboarding.step = onboardingStepCompletion
	rows := s.requiredPermissionGuideIDs()
	if !slices.Equal(rows, []permissionGuideID{permissionGuideInput, permissionGuidePostEvent, permissionGuideBluetooth, permissionGuideMicrophone}) {
		t.Fatalf("dual device permissions: %v", rows)
	}
	for _, missing := range []permissionGuideID{permissionGuideBluetooth, permissionGuideMicrophone, permissionGuideInput, 0} {
		snapshot := permissionGuideSnapshot{}
		for _, id := range rows {
			if id != missing {
				snapshot.rows = append(snapshot.rows, permissionGuideRow{id: id, access: permissionGuideGranted})
			}
		}
		s.publishPermissionGuideSnapshot(snapshot)
		if s.onboardingDeviceAuthorized(onboardingDeviceKeyboard) != (missing == 0 || missing == permissionGuideBluetooth) ||
			s.onboardingDeviceAuthorized(onboardingDeviceRemote) != (missing == 0 || missing == permissionGuideMicrophone) || s.pollTimer != nil {
			t.Errorf("wrong readiness or extra poll with %v missing", missing)
		}
	}
}

func TestOnboardingReportIsOptionalBoundedAndTransitionOnly(t *testing.T) {
	s := onboardingDeviceFixture(t)
	s.recordOnboarding("opened")
	if s.report.Onboarding != nil {
		t.Fatal("diagnostics enabled on normal launch")
	}
	s.report.Onboarding = []onboardingEvent{}
	s.onboarding.step = onboardingStepPermissions
	s.onboarding.errorText = "private detail"
	snapshot := permissionGuideSnapshot{appBundlePath: "secret path", rows: []permissionGuideRow{{id: permissionGuideInput, access: permissionGuideGranted}}}
	s.updateOnboardingPermissions(snapshot)
	s.updateOnboardingPermissions(snapshot)
	if len(s.report.Onboarding) != 1 || s.report.Onboarding[0].Granted != 1 || s.report.Onboarding[0].Keyboard {
		t.Fatal("duplicate event or draft reported as committed")
	}
	for range 90 {
		s.recordOnboarding("entered")
	}
	s.recordOnboarding("closed")
	data, err := json.Marshal(s.report.Onboarding)
	testutil.NoError(t, err)
	if len(s.report.Onboarding) != 48 || s.report.Onboarding[47].Event != "closed" || strings.Contains(string(data), "private detail") || strings.Contains(string(data), "secret path") {
		t.Fatal("diagnostic retention or privacy violation")
	}
}
