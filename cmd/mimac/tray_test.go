// [INPUT] Isolated profiles, in-memory capability changes and native menu callbacks.
// [OUTPUT] Device intent, command guards, recovery identity and setup regressions.
// [POS] Host menu and About tests, without hardware or system authorization.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

type trayRecorder struct {
	items []*mygo.MenuItem
	sets  int
}

func (r *trayRecorder) SetMenu(m *mygo.Menu) { r.items = m.Items(); r.sets++ }
func (*trayRecorder) Destroy()               {}

func (r *trayRecorder) check(t *testing.T, want ...string) {
	t.Helper()
	var labels []string
	for _, item := range r.items {
		if item.Type == mygo.MenuItemSeparator {
			labels = append(labels, "|")
		} else {
			labels = append(labels, item.Label)
		}
	}
	if !slices.Equal(labels, want) {
		t.Fatalf("menu %q, want %q", labels, want)
	}
}

func trayTestHost(t *testing.T, remote, keys inputBindingIntent) (*shell, *trayRecorder) {
	t.Helper()
	r := &trayRecorder{}
	s := &shell{isolatedDevelopment: true, tray: r}
	testutil.NoError(t, s.setupPluginsWith(nil))
	t.Cleanup(func() { s.plugins.Close() })
	s.bindings = emptyInputBindings()
	s.bindings.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: remote}
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: keys}
	s.inputBindingsPath = t.TempDir() + "/input-bindings.json"
	s.remoteState.readPermissions = func() permissionGuideSnapshot { return trayGrants() }
	s.refreshRemotePermissions()
	return s, r
}

func trayGrants() permissionGuideSnapshot {
	return permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideInput, access: permissionGuideGranted},
		{id: permissionGuidePostEvent, access: permissionGuideGranted},
		{id: permissionGuideBluetooth, access: permissionGuideGranted},
		{id: permissionGuideMicrophone, access: permissionGuideGranted},
	}}
}

func TestTrayPermissionMatrix(t *testing.T) {
	const on, off = inputIntentOn, inputIntentOff
	for _, tc := range []struct {
		name         string
		remote, keys inputBindingIntent
		change       map[permissionGuideID]permissionGuideAccess
		r, k, label  string
		target       permissionGuideID
	}{
		{"both off", off, off, map[permissionGuideID]permissionGuideAccess{1: permissionGuideDenied, 3: permissionGuideDenied}, "", "", "", 0},
		{"remote only", on, off, map[permissionGuideID]permissionGuideAccess{4: permissionGuideDenied}, "", "", "", 0},
		{"keyboard only", off, on, map[permissionGuideID]permissionGuideAccess{3: permissionGuideDenied}, "", "", "", 0},
		{"both ready", on, on, nil, "", "", "", 0},
		{"legacy auto", inputIntentAuto, off, map[permissionGuideID]permissionGuideAccess{1: permissionGuideNotDetermined}, "待授权", "", "输入监控权限…", 1},
		{"shared", on, on, map[permissionGuideID]permissionGuideAccess{2: permissionGuideNotGranted}, "待授权", "待授权", permissionGuideRowFor(2).title + "权限…", 2},
		{"bluetooth", on, on, map[permissionGuideID]permissionGuideAccess{3: permissionGuideDenied}, "语音待授权", "", "蓝牙权限…", 3},
		{"mic", on, on, map[permissionGuideID]permissionGuideAccess{4: permissionGuideDenied}, "", "待授权", "麦克风权限…", 4},
		{"several", on, on, map[permissionGuideID]permissionGuideAccess{1: permissionGuideDenied, 3: permissionGuideDenied, 4: permissionGuideDenied}, "待授权", "待授权", "系统权限…", 1},
		{"restricted", on, on, map[permissionGuideID]permissionGuideAccess{3: permissionGuideRestricted}, "权限受限", "", "检查系统权限…", 3},
		{"unknown", off, on, map[permissionGuideID]permissionGuideAccess{4: permissionGuideUnknown}, "", "待检查", "检查系统权限…", 4},
		{"confirmed first", on, on, map[permissionGuideID]permissionGuideAccess{1: permissionGuideUnknown, 4: permissionGuideDenied}, "待检查", "待授权", "检查系统权限…", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r := trayTestHost(t, tc.remote, tc.keys)
			next := trayGrants()
			for id, access := range tc.change {
				next.rows[id-1].access = access
			}
			s.publishPermissionGuideSnapshot(next)
			remote, keys := tc.remote != off, tc.keys != off
			rg, kg, target, label := s.trayPermissions(remote, keys)
			if rg.suffix() != tc.r || kg.suffix() != tc.k || target != tc.target || label != tc.label || r.items[0].Checked != remote || r.items[1].Checked != keys {
				t.Fatalf("remote=%+v keyboard=%+v target=%d label=%s", s.trayState.remote, s.trayState.keyboard, target, label)
			}
			if target != 0 && (r.items[2].Label != label || r.items[2].Disabled) {
				t.Fatal("missing permission command")
			}
			if target == 0 && r.items[2].Type != mygo.MenuItemSeparator {
				t.Fatal("unexpected permission command")
			}
			if tc.r != "" && r.items[0].Label != trayLabel(s.activeProfile().Name, tc.r) || tc.k != "" && r.items[1].Label != trayLabel(keyboard.Name, tc.k) {
				t.Fatal("wrong device suffix")
			}
		})
	}
}

func TestTrayReadyAndReadback(t *testing.T) {
	s, r := trayTestHost(t, inputIntentOn, inputIntentOn)
	start := func() (pluginrt.StopFunc, error) { return func() error { return nil }, nil }
	runtime, err := pluginrt.New(pluginrt.Manifest{ID: remotePlugin, Start: start}, pluginrt.Manifest{ID: keyboard.ProfileID, Start: start})
	testutil.NoError(t, err)
	testutil.NoError(t, s.plugins.Close())
	s.plugins = runtime
	testutil.NoError(t, runtime.Enable(remotePlugin))
	testutil.NoError(t, runtime.Enable(keyboard.ProfileID))
	s.coordinator = newDeviceCoordinator()
	s.remoteState.reservation = &remoteTestReservation{}
	s.remoteState.reservationGeneration = 1
	s.currentVoiceTool = appleSpeechToolID
	s.tools = []*voiceTool{{id: appleSpeechToolID, active: true}}
	s.tools[0].snapshot.State = voicetools.Ready
	s.liveAudio.connection = &liveAudioConnection{done: make(chan struct{}), route: &liveAudioConnectionTestRoute{ready: true}}
	close(s.liveAudio.connection.done)
	s.updateTrayMenu()
	if r.items[0].Label != "小米蓝牙遥控器 2 Pro（等待连接）" || r.items[1].Label != "键盘（准备中）" {
		t.Fatalf("%+v", s.trayState)
	}
	s.keyboardInput.uid = "test"
	testutil.NoError(t, s.coordinator.step(bridge.DeviceConnected(connectedEvent(t, 1).Device)))
	s.updateTrayMenu()
	r.check(t, "小米蓝牙遥控器 2 Pro", "键盘", "|", "听写记录…", "按键映射…", "设置…", "|", "退出 "+mygo.App.Name())
	for _, item := range r.items[:2] {
		if !item.Checked || item.Disabled || item.Type != mygo.MenuItemCheckbox {
			t.Fatal("not enabled")
		}
	}
	reads, sets := 0, r.sets
	s.remoteState.readPermissions = func() permissionGuideSnapshot { reads++; return trayGrants() }
	for range 10 {
		s.invalidateDeviceView()
	}
	if reads != 0 || r.sets != sets || s.permissionPoll != nil || s.pollTimer != nil {
		t.Fatal("unchanged device invalidation polled or replaced menu")
	}
	for _, id := range []permissionGuideID{permissionGuideBluetooth, permissionGuideMicrophone} {
		next := trayGrants()
		next.rows[id-1].access = permissionGuideDenied
		s.publishPermissionGuideSnapshot(next)
		if s.trayState.permission != id {
			t.Fatal("missing isolated change", id)
		}
		r.items[2].Click(r.items[2], nil)
		if s.trayState.permission != 0 || s.guideWindow != nil {
			t.Fatal("stale entry opened guide")
		}
	}
	if reads != 2 {
		t.Fatal(reads)
	}
}

func clickTraySwitch(item *mygo.MenuItem) {
	item.Checked = !item.Checked
	item.Click(item, nil)
}

func TestTraySwitchRevalidation(t *testing.T) {
	s, r := trayTestHost(t, inputIntentAuto, inputIntentOff)
	clickTraySwitch(r.items[0])
	if s.remoteSwitchOn() || s.remoteEnabled() || s.remoteState.autoEnableAttempted || r.items[0].Checked {
		t.Fatal("pending remote was started")
	}
	clickTraySwitch(r.items[1])
	if s.window != nil || s.guideWindow != nil || !r.items[1].Checked || s.remoteSwitchOn() {
		t.Fatal("tray-only keyboard enable")
	}
	clickTraySwitch(r.items[1])
	if r.items[1].Checked {
		t.Fatal("keyboard still on")
	}
	s.inputBindingsPath = ""
	before := r.sets
	clickTraySwitch(r.items[1])
	if r.sets != before+1 || r.items[1].Checked {
		t.Fatal("failed save left false native checkmark")
	}
	for _, change := range []func(*shell){
		func(s *shell) { s.remoteState.reserveInFlight = true },
		func(s *shell) { s.powerState.locked = true },
		func(s *shell) { s.audioQuitPending = true },
		func(s *shell) { s.keyboardInput.timer = &time.Timer{} },
		func(s *shell) { s.mappingLoadFailed = true },
	} {
		s, r := trayTestHost(t, inputIntentOff, inputIntentOff)
		old := r.items
		change(s)
		clickTraySwitch(old[0])
		clickTraySwitch(old[1])
		if r.items[0].Checked || r.items[1].Checked || !r.items[0].Disabled || !r.items[1].Disabled || s.bindings.Revision != 0 {
			t.Fatal("stale controls changed intent")
		}
	}
	s, r = trayTestHost(t, inputIntentOff, inputIntentOff)
	s.deviceProfiles[0].Profile.ID = "another"
	clickTraySwitch(r.items[0])
	if s.bindings.Revision != 0 {
		t.Fatal("changed profile toggled")
	}
	s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	clickTraySwitch(r.items[1])
	if !r.items[1].Checked || s.bindings.Revision != 0 {
		t.Fatal("stale click reversed intent")
	}
}

func TestTrayRecovery(t *testing.T) {
	s, r := trayTestHost(t, inputIntentOff, inputIntentOff)
	original := s.coordinator
	s.coordinator = uncertainToggleShell(t).coordinator
	s.updateTrayMenu()
	if !r.items[0].Disabled || r.items[2].Label != toggleRecoveryLabel || r.items[2].Disabled {
		t.Fatal(s.trayState)
	}
	s.coordinator = original
	s.powerState.stopping = true
	s.updateTrayMenu()
	if !r.items[0].Disabled || r.items[2].Label != "重试清理" || r.items[2].Disabled {
		t.Fatal(s.trayState)
	}
	s.powerState.stopping = false
	s.powerState.resumeRemote = true
	s.powerState.locked = true
	s.updateTrayMenu()
	if !r.items[0].Checked || r.items[0].Disabled {
		t.Fatal("resume cannot be cancelled")
	}
	s.powerState = powerState{}
	s.deviceNeedsRestart = true
	s.updateTrayMenu()
	if !r.items[0].Disabled || r.items[0].Label != trayLabel(s.activeProfile().Name, "需重启") {
		t.Fatal(s.trayState)
	}
	s.mappingLoadFailed = true
	s.updateTrayMenu()
	if r.items[0].Label != trayLabel(s.activeProfile().Name, "设置不可用") || r.items[1].Label != "键盘（设置不可用）" {
		t.Fatal(s.trayState)
	}
}

func TestTrayRetrievalAndReplacement(t *testing.T) {
	s, r := trayTestHost(t, inputIntentOff, inputIntentOff)
	recording := func() *audiosession.ReceiverPCM {
		return &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, Samples: []int16{1}}
	}
	s.uninsertedDictation = "first"
	s.dictationDeliveryNotice = &dictationDeliveryNotice{message: "请核对本次输入结果"}
	s.interruptedDictation = &interruptedDictation{text: "second"}
	s.lateDictationResults = []string{"third", "next"}
	s.interruptedRecording = recording()
	s.updateTrayMenu()
	r.check(t, s.activeProfile().Name, "键盘", "|", "请核对本次输入结果", "复制本次听写", "复制上次中断的听写", "复制此前未送达的听写", "存储上次中断的录音…", "|", "听写记录…", "按键映射…", "设置…", "|", "退出 "+mygo.App.Name())
	old := r.items
	if !old[3].Disabled {
		t.Fatal("notice is actionable")
	}
	s.clearDictationDeliveryNotice()
	s.updateTrayMenu()
	if r.items[3].Label != "复制本次听写" {
		t.Fatal("notice expired with text")
	}
	s.uninsertedDictation = "other"
	s.interruptedDictation = &interruptedDictation{text: "other interrupted"}
	s.lateDictationResults = []string{"replacement", "another"}
	s.interruptedRecording = recording()
	var copies []string
	s.clipboardWrite = func(text string) error { copies = append(copies, text); return nil }
	for _, item := range old[4:8] {
		item.Click(item, nil)
	}
	if len(copies) != 0 || s.interruptedRecordingSavePending {
		t.Fatal("stale command used replacement")
	}
	s.interruptedRecordingSavePending = true
	s.updateTrayMenu()
	if !r.items[6].Disabled || r.items[6].Label != "正在存储上次中断的录音…" {
		t.Fatal("pending export")
	}
	s.interruptedRecordingSavePending = false
	s.interruptedRecording.Samples = nil
	s.updateTrayMenu()
	if r.items[6].Type != mygo.MenuItemSeparator {
		t.Fatal("empty recording available")
	}
	write := s.clipboardWrite
	s.clipboardWrite = func(string) error { return errors.New("failed") }
	for _, item := range r.items[3:6] {
		item.Click(item, nil)
	}
	s.clipboardWrite = write
	for range 4 {
		item := r.items[3]
		item.Click(item, nil)
	}
	if !slices.Equal(copies, []string{"other", "other interrupted", "replacement", "another"}) || s.trayState.trayRetrieval != (trayRetrieval{}) {
		t.Fatal(copies)
	}
}

func TestTrayFirstRunAndSaving(t *testing.T) {
	s, r := trayTestHost(t, inputIntentOff, inputIntentOff)
	s.initialOnboarding = true
	s.updateTrayMenu()
	if r.items[6].Label != "首次设置…" {
		t.Fatal(s.trayState)
	}
	s.onboarding.record = onboardingRecord{Version: 1, Started: true, Step: int(onboardingStepVoice)}
	s.updateTrayMenu()
	if r.items[6].Label != "继续设置…" {
		t.Fatal(s.trayState)
	}
	s.report.OnboardingError = "write failed"
	s.updateTrayMenu()
	if r.items[6].Label != "继续设置…" {
		t.Fatal("write failure hid progress")
	}
	stale := r.items[6]
	s.onboarding.record.Completed = true
	s.updateTrayMenu()
	stale.Click(stale, nil)
	if r.items[6].Type != mygo.MenuItemSeparator || s.onboarding.window != nil {
		t.Fatal("completed guide reopened")
	}
	s.cloudSpeechSaving, s.settingsModalID = true, "cloud/test"
	for _, item := range r.items[3:6] {
		item.Click(item, nil)
	}
	if s.page != "" || s.window != nil || s.settingsModalID != "cloud/test" {
		t.Fatal("save bypassed")
	}
}

func TestTrayAboutReplay(t *testing.T) {
	s := &shell{releaseVersion: "1"}
	s.page = pageAbout
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	replay, found := view.AccessByRole(ui.RoleButton, "重新查看首次设置…")
	licenses, ok := view.AccessByRole(ui.RoleButton, licensesTitle)
	if !found || !ok || replay.Bounds.Y <= licenses.Bounds.Y+licenses.Bounds.H || replay.Bounds.W != licenses.Bounds.W || replay.Bounds.Y+replay.Bounds.H > windowMinHeight {
		t.Fatal(view.Texts(), replay.Bounds)
	}
}

func TestTrayWaitingRemoteCanStop(t *testing.T) {
	s, _, queue, clock, _, _ := newRemoteReservationRetryFixture(t, 1)
	s.remoteState.reserve = func(string) (remoteVoiceReservation, error) {
		return nil, xiaomi.ErrVoiceMappingServiceNotReady
	}
	enableRemoteRetryTestPlugin(t, s)
	r := &trayRecorder{}
	s.tray = r
	s.keyboardAccess = trayGrants()
	s.updateTrayMenu()
	if !r.items[0].Checked || r.items[0].Disabled || s.remoteState.reservationRetry.phase != reservationWaiting {
		t.Fatal("reservation wait prevented cancellation")
	}
	clickTraySwitch(r.items[0])
	nextRemoteDispatch(t, queue)
	if s.remoteSwitchOn() || r.items[0].Checked || len(clock.pendingTimers()) != 0 {
		t.Fatal("remote or retry still active")
	}
}

func TestTrayRuntimeFailurePreservesIntent(t *testing.T) {
	s, r := trayTestHost(t, inputIntentOff, inputIntentOff)
	clickTraySwitch(r.items[0])
	if !s.remoteIntentAllowsStart() || s.remoteEnabled() || !r.items[0].Checked || r.items[0].Label != trayLabel(s.activeProfile().Name, "未就绪") {
		t.Fatal("isolated start failure lost intent or appeared ready", s.trayState)
	}
	clickTraySwitch(r.items[0])
	if s.remoteSwitchOn() || r.items[0].Checked {
		t.Fatal("failed start cannot be switched off")
	}
}
