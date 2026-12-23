// [INPUT] First-use catalog and controlled MyGo transitions.
// [OUTPUT] Stable navigation, complete directory rows, explicit selection and accessible progress.
// [POS] Headless layout tests. No downloads, settings windows or input-source changes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func onboardingEvidence(t *testing.T, v *ui.Tester, name string) {
	t.Helper()
	if out := os.Getenv("MIMAC_ONBOARDING_UI_EVIDENCE"); out != "" {
		testutil.NoError(t, os.MkdirAll(out, 0700))
		f, err := os.Create(filepath.Join(out, name+".png"))
		testutil.NoError(t, err)
		err = png.Encode(f, v.Image())
		testutil.NoError(t, f.Close())
		testutil.NoError(t, err)
	}
}

func TestOnboardingFocusedVoicePanelsKeepNavigationFixed(t *testing.T) {
	for _, reduce := range []bool{true, false} {
		s := onboardingDeviceFixture(t)
		s.bindings.Devices[keyboard.ProfileID] = inputDeviceBinding{Intent: inputIntentOn}
		s.onboarding.step = onboardingStepVoice
		s.tools = builtInVoiceTools()
		s.onboarding.toolLocations = map[string]voicetools.State{}
		s.voiceToolIcons = map[string]*voiceToolIcon{}
		for _, tool := range s.tools {
			s.voiceToolIcons[tool.id] = &voiceToolIcon{}
		}
		v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
		v.SetPreferences(ui.Preferences{ReduceMotion: reduce})
		v.Frame()
		v.Advance(200 * time.Millisecond)
		for _, name := range []string{"Qwen3-ASR 0.6B", "Qwen3-ASR 1.7B", "云端语音服务"} {
			if _, ok := v.Find(name); !ok {
				t.Fatalf("missing %s on clean install", name)
			}
		}
		if v.HasText("Apple 语音识别") || v.HasText("Paraformer 中文") {
			t.Fatal("unexpected first choice")
		}
		for _, label := range []string{"下载Qwen3-ASR 0.6B", "下载Qwen3-ASR 1.7B", "配置云端语音服务"} {
			if box, ok := v.Find(label); !ok || box.W != 64 || box.H != controlHeight {
				t.Fatalf("first-use action %s: %+v", label, box)
			}
		}
		onboardingEvidence(t, v, "first-models")
		anchors := map[string]ui.Rect{}
		for _, name := range []string{"选择语音工具", onboardingStepSubheading(onboardingStepVoice), "上一步", "继续"} {
			box, ok := v.Find(name)
			if !ok {
				t.Fatal(name)
			}
			anchors[name] = box
		}
		check := func(busy bool) {
			t.Helper()
			v.Frame()
			for _, delay := range []time.Duration{0, 70 * time.Millisecond, 160 * time.Millisecond} {
				if delay > 0 {
					v.Advance(delay)
				}
				for name, rect := range anchors {
					if got, ok := v.Find(name); !ok || got.Y != rect.Y {
						t.Fatalf("%s moved from %v to %v in %s", name, rect, got, s.onboarding.voice.panel)
					}
				}
			}
			if b, ok := v.AccessByRole(ui.RoleButton, "继续"); !ok || b.Disabled != busy {
				t.Fatalf("navigation disabled=%t, expected %t", b.Disabled, busy)
			}
		}
		click := func(label string) { t.Helper(); testutil.NoError(t, v.Click(label)); check(false) }
		s.onboarding.toolLocations["voice-wetype"] = voicetools.Ready
		check(false)
		if !v.HasText("微信输入法") || v.HasText("Qwen3-ASR 1.7B") {
			t.Fatal("installed input method not reflected")
		}
		s.onboarding.toolLocations["voice-doubao"] = voicetools.Ready
		check(false)
		if box, ok := v.Find("选择已安装的输入法"); !ok || box.W != 64 || box.H != controlHeight {
			t.Fatalf("input method action: %+v", box)
		}
		onboardingEvidence(t, v, "first-inputs")
		click("选择已安装的输入法")
		if !v.HasText("微信输入法") || !v.HasText("豆包输入法") {
			t.Fatal("missing inline input choices")
		}
		click("更换其他工具")
		click("配置云端语音服务")
		if !v.HasText("OpenAI") || !v.HasText("火山引擎") {
			t.Fatal("missing provider choices")
		}
		click("更换其他工具")
		click("更多语音工具…")
		if !v.HasText("Apple 语音识别") || !v.HasText("Paraformer 中文") {
			t.Fatal("missing secondary tools")
		}
		heading, ok := v.Find("本机识别")
		if !ok {
			t.Fatal("missing model section")
		}
		// The first three entries must be readable without scrolling, including the third subtitle.
		for _, model := range s.onboardingModels()[:2] {
			hint, ok := v.Find(onboardingModelHint(model, false))
			if !ok || hint.Y < heading.Y || hint.Y+hint.H > heading.Y+setupVoicePanelHeight-settingsRowPadding {
				t.Fatalf("directory clips %s: heading=%v hint=%v", model.Name, heading, hint)
			}
		}
		onboardingEvidence(t, v, "voice-directory")
		click("更换其他工具")
		s.showOnboardingVoicePanel(setupModelPrefix + setupSmallModel)
		job := &modelTransfer{percent: 50, downloadedBytes: 421000000, totalBytes: 842000000, cancel: func() {}}
		s.modelTransfers = map[string]*modelTransfer{setupSmallModel: job}
		s.onboarding.voice.intent = &onboardingVoiceIntent{phase: onboardingVoiceDownloading, modelID: setupSmallModel, transfer: job}
		check(true)
		if !v.HasText("50%") {
			t.Fatal("missing byte progress")
		}
		if reduce {
			onboardingEvidence(t, v, "model-download")
		}
		job.percent = 100
		check(true)
		if !v.HasText("100% · 正在完成安装") {
			t.Fatal("missing install state")
		}
		testutil.NoError(t, v.Click("取消下载"))
		check(true)
		if !job.cancelling {
			t.Fatal("did not cancel")
		}
		s.finishModelTransfer(setupSmallModel, job, context.Canceled)
		check(false)
		ime := s.voiceToolByID("voice-doubao")
		ime.active = true
		ime.snapshot = voicetools.Snapshot{State: voicetools.Ready, Actions: []voicetools.Action{{Saved: &voicetools.SavedShortcut{Codes: []uint16{61}}}}}
		s.showOnboardingVoicePanel(ime.id)
		check(false)
		if !v.HasText("的语音快捷键重叠") {
			t.Fatal("no inline picker for confirmed conflict")
		}
		if reduce {
			onboardingEvidence(t, v, "shortcut-conflict")
		}
		ime.snapshot.Actions = nil
		check(false)
		if v.HasText("的语音快捷键重叠") {
			t.Fatal("unconfirmed conflict")
		}
		click("更换其他工具")
	}
}

func TestOnboardingFocusedModelDoesNotAdvanceOrSelectOnRead(t *testing.T) {
	for _, download := range []bool{false, true} {
		s, tool, job := onboardingTransferFixture(t)
		s.currentVoiceTool = ""
		s.toolPreferencesPath = t.TempDir() + "/tools.json"
		s.toolPreferences = toolPreferences{Version: 1, Enabled: []string{localASRToolID}}
		primeOnboardingTestSymbols(s, nil)
		s.voiceToolIcons = map[string]*voiceToolIcon{localASRToolID: {}}
		s.onboarding.voice.intent.previous = ""
		s.onboarding.voice.intent.previousModel = ""
		delete(s.modelTransfers, setupSmallModel)
		if !download {
			s.onboarding.voice = onboardingVoiceState{}
			s.onboardingVoiceDiscoveryFinished(tool, tool.sequence)
		}
		v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
		v.SetPreferences(ui.Preferences{ReduceMotion: true})
		v.Frame()
		before, _ := v.Find("继续")
		if download {
			tool.busy, tool.sequence = true, 17
			s.onboardingVoiceModelTransferFinished(setupSmallModel, job, nil)
			v.Frame()
			if s.currentVoiceTool != "" || !v.HasText("正在完成安装") {
				t.Fatal("selected before verification")
			}
			tool.busy = false
			s.onboardingVoiceDiscoveryFinished(tool, 17)
		} else {
			if s.currentVoiceTool != "" || !v.HasText("已在本机 · 无需下载") {
				t.Fatal("local presence alone must not select")
			}
			testutil.NoError(t, v.Click("使用Qwen3-ASR 0.6B"))
		}
		v.Frame()
		b, ok := v.AccessByRole(ui.RoleButton, "继续")
		if s.currentVoiceTool != localASRToolID || s.onboarding.step != onboardingStepVoice || !v.HasText("已选用") || !ok || b.Disabled || !b.Focused || b.Bounds.Y != before.Y {
			t.Fatalf("selection or focus after download=%t, tool=%q error=%q button=%+v", download, s.currentVoiceTool, s.onboarding.errorText, b)
		}
		if download {
			onboardingEvidence(t, v, "model-selected")
		}
		testutil.NoError(t, v.Click("更换其他工具"))
		if s.onboarding.voice.panel != "" || s.currentVoiceTool != localASRToolID {
			t.Fatal("back discarded the choice")
		}
	}
}

func TestOnboardingOffListModelRemainsReachable(t *testing.T) {
	s, tool, _ := onboardingTransferFixture(t)
	s.onboarding.voice = onboardingVoiceState{}
	s.modelTransfers = nil
	primeOnboardingTestSymbols(s, nil)
	s.voiceToolIcons = map[string]*voiceToolIcon{localASRToolID: {}}
	tool.snapshot.Models = []voicetools.ModelChoice{{ID: "other", Name: "自定义本机模型", Imported: true, Ready: true}}
	tool.snapshot.ModelID = "other"
	s.currentVoiceTool = ""
	v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
	v.SetPreferences(ui.Preferences{ReduceMotion: true})
	v.Frame()
	if !v.HasText("另有 1 款本机模型可用") || s.currentVoiceTool != "" {
		t.Fatal("unexpected off-list inventory")
	}
	s.currentVoiceTool = localASRToolID
	v.Frame()
	testutil.NoError(t, v.Click("已选用 "+s.voiceToolSummary(tool)))
	if s.onboarding.voice.panel != setupModelPrefix+"other" || s.currentVoiceTool != localASRToolID {
		t.Fatal("off-list choice was lost")
	}
}
