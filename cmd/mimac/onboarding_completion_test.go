package main

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestOnboardingCompletionResumesWithoutMarkingSetupFinished(t *testing.T) {
	record := onboardingRecord{Version: onboardingRecordVersion, Started: true, Step: int(onboardingStepPermissions)}
	next, write := onboardingRecordForStep(record, onboardingAdjacentStep(onboardingStepPermissions, 1), true)
	if !write || next.Completed || next.Step != int(onboardingStepCompletion) {
		t.Fatalf("entering completion skipped its explicit finish action: %+v", next)
	}
	path := filepath.Join(t.TempDir(), onboardingRecordFile)
	testutil.NoError(t, writeOnboardingRecord(path, next))
	loaded, exists, err := readOnboardingRecord(path)
	if err != nil || !exists || onboardingInitialStep(loaded, true, permissionGuideContinuation{}) != onboardingStepCompletion || !shouldPresentOnboarding(loaded, true, true, nil) {
		t.Fatalf("closing on completion lost the unfinished step: %+v %v", loaded, err)
	}
	if onboardingAdjacentStep(onboardingStepCompletion, -1) != onboardingStepPermissions {
		t.Fatal("completion return link no longer leads to permissions")
	}
}

func TestOnboardingCompletionUsesCurrentMappingsAndFits(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	for _, size := range [][2]int{{900, 660}, {1304, 840}} {
		for _, dark := range []bool{false, true} {
			t.Run(fmt.Sprintf("%dx%d-dark%t", size[0], size[1], dark), func(t *testing.T) {
				s := &shell{settingsState: settingsState{navigationSymbols: map[symbolKey]*ui.Bitmap{}}}
				s.onboarding.step = onboardingStepCompletion
				s.deviceProfiles = []devicePlugin{{Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID}}
				s.bindings = emptyInputBindings()
				s.bindings.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: inputIntentOn}
				s.deviceStatus = "已连接"
				attachOnboardingRemote(t, s)
				for _, id := range s.requiredPermissionGuideIDs() {
					s.onboarding.permissionSnapshot.rows = append(s.onboarding.permissionSnapshot.rows, permissionGuideRow{id: id, access: permissionGuideGranted})
				}
				primeOnboardingTestSymbols(s, nil)
				v := ui.NewTester(s.onboardingView, size[0], size[1])
				v.SetDark(dark)
				start, found := v.Find("开始使用 " + mygo.App.Name())
				if !found || start.H != navigationHeight {
					t.Fatalf("missing completion handoff: %v", start)
				}
				back, found := v.Find("返回系统权限")
				if !found || back.Y <= start.Y+start.H || back.Y+back.H > float32(size[1])-24 {
					t.Fatalf("completion actions do not fit: %v", back)
				}
				if _, found := v.Find("未选择语音工具"); !found {
					t.Fatal("completion invented voice readiness")
				}
				s.tools = []*voiceTool{{id: "sample", name: "Sample Voice", active: true, directText: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}}
				s.currentVoiceTool = "sample"
				s.profile.Profiles = map[string]map[string]string{profile.ID: {"hid:0007:0028": "Command+K"}}
				v.Frame()
				for _, value := range []string{"Sample Voice", "⌘K"} {
					if _, found := v.Find(value); !found {
						t.Fatalf("completion did not project the current configuration: %q", value)
					}
				}
				s.deviceStatus = "未连接"
				v.Frame()
				if v.HasText("Sample Voice") || !v.HasText("连接指引…") {
					t.Fatal("no device ready should show pending actions only")
				}
				if _, found := v.Find("3 / 3"); found {
					t.Fatal("completion is presented as a numbered setup step")
				}
			})
		}
	}
}

func TestOnboardingCompletionFollowsSelectedVoiceTarget(t *testing.T) {
	path := voicePickerTestSettingsPath(t)
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	s := &shell{settingsState: settingsState{navigationSymbols: map[symbolKey]*ui.Bitmap{}}}
	s.deviceProfiles = []devicePlugin{{Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID}}
	s.onboarding.step = onboardingStepCompletion
	s.bindings = emptyInputBindings()
	s.bindings.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.deviceStatus = "已连接"
	attachOnboardingRemote(t, s)
	for _, id := range s.requiredPermissionGuideIDs() {
		s.onboarding.permissionSnapshot.rows = append(s.onboarding.permissionSnapshot.rows, permissionGuideRow{id: id, access: permissionGuideGranted})
	}
	primeOnboardingTestSymbols(s, nil)
	cloud := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", active: true, directText: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	local := &voiceTool{id: localASRToolID, name: "本机离线语音识别", active: true, directText: true, snapshot: voicetools.Snapshot{
		State: voicetools.Ready, ModelID: "whisper-large-v3-turbo", Source: "Whisper large-v3-turbo",
	}}
	ime := imeTestTool("voice-doubao")
	ime.active, ime.snapshot.State, ime.sequence = true, voicetools.Ready, 1
	s.tools = []*voiceTool{cloud, local, ime}
	view := ui.NewTester(s.onboardingView, 900, 660)
	check := func(want string) {
		t.Helper()
		view.Frame()
		if _, ok := view.Find(want); !ok || view.HasText(cloud.name) || view.HasText(local.name) {
			t.Errorf("completion did not show %q as the concrete target: %v", want, view.Texts())
		}
	}
	s.currentVoiceTool = cloud.id
	for _, test := range []struct {
		provider    speechProvider
		model, want string
	}{
		{seedProvider, "volc.bigasr.sauc.duration", "豆包流式语音识别模型 1.0"},
		{seedProvider, "volc.seedasr.sauc.concurrent", "豆包流式语音识别模型 2.0"},
		{qwenProvider, "qwen3-asr-flash", "Qwen3-ASR-Flash"},
		{funASRProvider, "fun-asr-flash-2026-06-15", "Fun-ASR-Flash（2026-06-15）"},
		{openAIProvider, "gpt-4o-mini-transcribe", "GPT-4o Mini Transcribe"},
		{groqProvider, "whisper-large-v3-turbo", "Whisper Large V3 Turbo · Groq"},
	} {
		p := test.provider
		settings := cloudSpeechSettings{Provider: p.key}
		if p == seedProvider {
			settings.Seed = &volcasr.Config{Endpoint: p.endpoint, ResourceID: test.model, AuthMode: volcasr.AuthAPIKey}
		} else {
			settings.Batch = map[string]openaispeech.Config{p.key: {BaseURL: p.endpoint, Protocol: p.protocol, Model: test.model}}
		}
		testutil.NoError(t, settings.save(path))
		cloud.setCloudSpeechProvider(p)
		cloud.sequence++
		check(test.want)
	}
	s.currentVoiceTool = local.id
	check("Whisper Large V3 Turbo · 本机")
	local.snapshot.Models = []voicetools.ModelChoice{{ID: local.snapshot.ModelID, Name: "导入模型", Imported: true, Ready: true}}
	local.snapshot.Source = "导入模型"
	check("导入模型")
	local.snapshot.ModelID, local.snapshot.Source = "qwen3-asr-0-6b", "Qwen3-ASR 0.6B"
	check("Qwen3-ASR 0.6B")
	local.busy = true
	check("Qwen3-ASR 0.6B（未就绪）")
	local.snapshot = voicetools.Snapshot{State: voicetools.ConfigMissing}
	check("语音工具未就绪")
	s.currentVoiceTool = ime.id
	check("豆包输入法")
	s.toolLoadFailed = true
	check("无法读取设置")
	s.toolLoadFailed = false
	ime.active = false
	check("未选择语音工具")
	s.mappingLoadFailed = true
	check("无法读取设置")
}

func TestOnboardingHandoffStartsSelectedRemote(t *testing.T) {
	for _, test := range []struct {
		name       string
		step       onboardingStep
		button     string
		connected  bool
		denied     bool
		wantActive bool
	}{
		{"complete-connected", onboardingStepCompletion, "开始使用 " + mygo.App.Name(), true, false, true},
		{"complete-offline", onboardingStepCompletion, "开始使用 " + mygo.App.Name(), false, false, true},
		{"complete-without-input-access", onboardingStepCompletion, "开始使用 " + mygo.App.Name(), false, true, false},
		{"skip", onboardingStepWelcome, "稍后设置", true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, factory, _, _ := newPowerPermissionRecoveryShell(t)
			factory.connectAt[1] = test.connected
			s.remoteState.readPermissions = func() permissionGuideSnapshot {
				input := permissionGuideGranted
				if test.denied {
					input = permissionGuideDenied
				}
				return remotePermissionSnapshot(input, permissionGuideGranted)
			}
			s.onboarding.step = test.step
			s.navigationSymbols = make(map[symbolKey]*ui.Bitmap)
			primeOnboardingTestSymbols(s, nil)
			view := ui.NewTester(s.onboardingView, 900, 660)
			if factory.starts != 0 {
				t.Fatal("showing the page started the remote")
			}
			testutil.NoError(t, view.Click(test.button))
			if s.remoteEnabled() != test.wantActive || s.deviceNeedsPermission != test.denied {
				t.Fatalf("active=%t needs input access=%t error=%v", s.remoteEnabled(), s.deviceNeedsPermission, s.remoteState.err)
			}
			if test.wantActive {
				testutil.NoError(t, view.Click(test.button))
				if !s.remoteEnabled() || factory.starts != 1 || s.remoteHasReservation() != test.connected {
					t.Fatalf("repeated completion: active=%t starts=%d reserved=%t", s.remoteEnabled(), factory.starts, s.remoteHasReservation())
				}
				if !test.connected && s.remoteLabel() != "等待遥控器" {
					t.Fatalf("offline remote status = %q", s.remoteLabel())
				}
			} else if factory.starts != 0 {
				t.Fatal("incomplete setup unexpectedly started the remote")
			}
		})
	}
}

func TestOnboardingInputCheckKeepsExplicitPermissionRequestAvailable(t *testing.T) {
	s := &shell{}
	dir := t.TempDir()
	s.preferencesState.path = filepath.Join(dir, "preferences.json")
	s.preferencesState.value = defaultHostPreferences()
	s.bindings, _ = projectInputBindings(emptyProfile(), false, true, nil)
	s.inputBindingsPath = filepath.Join(dir, "input-bindings.json")
	var silent []bool
	testutil.NoError(t, s.setupPluginsWith(func(func(xiaomi.MonitorEvent)) (hidMonitor, error) {
		silent = append(silent, s.remoteState.suppressInputPrompt)
		return nil, xiaomi.ErrInputMonitoringRequired
	}))
	t.Cleanup(func() { _ = s.plugins.Close() })
	s.remoteState.readPermissions = func() permissionGuideSnapshot {
		return remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted)
	}
	s.refreshRemotePermissions()
	s.toggleRemote()
	if len(silent) != 2 || !silent[0] || silent[1] || s.remoteState.suppressInputPrompt {
		t.Fatalf("input monitor prompt suppression on completion and explicit retry = %v", silent)
	}
}

// Attach the same inert device, key lease and audio route used in the tray tests.
// Toggling plugin activation alone is not proof of a usable voice path.
func attachOnboardingRemote(t *testing.T, s *shell) {
	t.Helper()
	start := func() (pluginrt.StopFunc, error) { return func() error { return nil }, nil }
	r, err := pluginrt.New(pluginrt.Manifest{ID: remotePlugin, Start: start}, pluginrt.Manifest{ID: outputPlugin, Start: start})
	testutil.NoError(t, err)
	s.plugins = r
	t.Cleanup(func() { testutil.NoError(t, r.Close()) })
	testutil.NoError(t, r.Enable(remotePlugin))
	testutil.NoError(t, r.Enable(outputPlugin))
	s.coordinator = newDeviceCoordinator()
	s.coordinator.sink = &toolShortcutsTestSink{}
	testutil.NoError(t, s.coordinator.step(bridge.DeviceConnected(connectedEvent(t, 1).Device)))
	s.remoteState.reservation = &remoteTestReservation{}
	s.remoteState.reservationGeneration = 1
	s.liveAudio.connection = &liveAudioConnection{done: make(chan struct{}), route: &liveAudioConnectionTestRoute{ready: true}}
	close(s.liveAudio.connection.done)
}

func TestOnboardingRemoteOnlyRequiresCurrentVoicePath(t *testing.T) {
	s := onboardingDeviceFixture(t)
	s.onboarding.step = onboardingStepCompletion
	s.bindings.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	s.deviceStatus = "已连接"
	s.onboarding.permissionSnapshot = trayGrants()
	s.currentVoiceTool = localASRToolID
	s.tools = builtInVoiceTools()
	local := s.voiceToolByID(localASRToolID)
	local.active = true
	local.snapshot = voicetools.Snapshot{State: voicetools.Ready, ModelID: setupSmallModel, Source: "Qwen3-ASR 0.6B"}
	attachOnboardingRemote(t, s)
	v := ui.NewTester(s.onboardingView, 900, 660)
	v.SetPreferences(ui.Preferences{ReduceMotion: true})
	check := func(want bool, label string) {
		t.Helper()
		v.Frame()
		got := s.onboardingSummary()
		if got.keyboard || got.remoteReady != want || v.HasText("设置完成") != want || !v.HasText(label) || v.HasText("键盘") || v.HasText("右侧") {
			t.Fatalf("remote only ready=%t: %+v %v", want, got, v.Texts())
		}
	}
	check(true, "按住遥控器的语音键说话")
	onboardingEvidence(t, v, "remote-ready")
	s.remoteState.reservationGeneration = 2
	check(false, "正在连接")
	s.remoteState.reservationGeneration = 1
	route := s.liveAudio.connection
	s.liveAudio.connection = nil
	check(false, "正在准备音频")
	s.liveAudio.connection = route
	check(true, "按住右上角的语音键")
	s.deviceStatus = "按键格式暂不支持"
	check(false, "按键格式暂不支持")
	s.deviceReadBusy = true
	s.deviceStatus = "正在检测"
	check(false, "正在检测")
	s.deviceReadBusy = false
	s.deviceStatus = "未连接"
	check(false, "连接指引…")
	onboardingEvidence(t, v, "remote-offline")
	s.deviceStatus = "已连接"
	check(true, "设置完成")
}
