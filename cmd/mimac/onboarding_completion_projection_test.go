// [INPUT] Committed bindings, a synthetic keyboard and a ready speech tool.
// [OUTPUT] Completion key selection, accessibility and layout checks.
// [POS] Isolated MyGo fixture without OS input monitoring.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestOnboardingCompletionTriggerChoicesKeepSpaceAsPositionOnly(t *testing.T) {
	want := []string{"fn", "left_alt", "left_meta", "right_meta", "right_alt"}
	choices := onboardingCompletionTriggerChoices()
	if len(choices) != len(want) {
		t.Fatalf("trigger choices = %v, want %v", choices, want)
	}
	for i := range want {
		if choices[i] != want[i] {
			t.Fatalf("trigger choices = %v, want %v", choices, want)
		}
	}
	caps := keyboardKeycapCaps("left_alt+space", 0)
	if len(caps) != 2 || caps[0].Key != "left_alt" || caps[1].Key != "space" {
		t.Fatalf("saved combination was not preserved for display: %+v", caps)
	}
	for _, choice := range choices {
		if choice == "space" {
			t.Fatal("space became a selectable trigger")
		}
	}
}

func TestOnboardingInteractiveCompletionUsesLiveTrigger(t *testing.T) {
	s := onboardingDeviceFixture(t)
	s.coordinator = newDeviceCoordinator()
	s.onboarding.step = onboardingStepCompletion
	s.currentVoiceTool = localASRToolID
	s.tools = []*voiceTool{{id: localASRToolID, name: "本机识别", active: true, directText: true, snapshot: voicetools.Snapshot{State: voicetools.Ready, ModelID: setupSmallModel, Source: "Qwen3-ASR 0.6B"}}}
	var grants permissionGuideSnapshot
	for _, id := range inputPermissionGuideIDs(false, true) {
		grants.rows = append(grants.rows, permissionGuideRow{id: id, access: permissionGuideGranted})
	}
	s.remoteState.readPermissions = func() permissionGuideSnapshot { return grants }
	s.onboarding.permissionSnapshot = grants
	r, err := pluginrt.New(pluginrt.Manifest{ID: keyboard.ProfileID, Start: func() (pluginrt.StopFunc, error) {
		s.keyboardInput.uid = "fixture"
		return func() error { s.keyboardInput.uid = ""; return nil }, nil
	}})
	testutil.NoError(t, err)
	s.plugins = r
	defer r.Close()
	for _, style := range keyboardKeycapStyleChoices() {
		k := s.keyboardSettings()
		k.Intent, k.KeycapStyle, k.Trigger = inputIntentOn, style.ID, "left_alt+space"
		testutil.NoError(t, s.saveKeyboardSettings(k))
		if summary := s.onboardingSummary(); !summary.keyboardReady {
			t.Fatalf("unavailable fixture %+v", summary)
		}
		v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
		v.SetPreferences(ui.Preferences{ReduceMotion: true})
		v.Frame()
		start := "开始使用 " + mygo.App.Name()
		anchor, ok := v.Find(start)
		if !ok {
			t.Fatal("missing finish button")
		}
		if b, ok := v.AccessByRole(ui.RoleToggleButton, "切换触发键为"+keyboardKeycapAccessibleLabel("left_alt")); !ok || !b.Checked {
			t.Fatal("chord not highlighted")
		}
		if _, ok := v.AccessByRole(ui.RoleButton, "空格位置示意"); ok {
			t.Fatal("space is actionable")
		}
		s.setOnboardingCompletionTrigger("space")
		if s.keyboardSettings().Trigger != k.Trigger {
			t.Fatal("space alone replaced chord")
		}
		for _, trigger := range onboardingCompletionTriggerChoices() {
			label := "切换触发键为" + keyboardKeycapAccessibleLabel(trigger)
			testutil.NoError(t, v.Click(label))
			v.Frame()
			b, ok := v.AccessByRole(ui.RoleToggleButton, label)
			if !ok || !b.Checked || s.keyboardSettings().Trigger != trigger {
				t.Fatalf("%s %s selection failed %+v %q", style.ID, trigger, s.keyboardSettings(), s.onboarding.errorText)
			}
			if pos, ok := v.Find(label); !ok || pos.X < 0 || pos.X+pos.W > windowMinWidth || pos.Y+pos.H > anchor.Y {
				t.Fatalf("overflow %+v", pos)
			}
			hint := onboardingKeyboardInstruction(s.keyboardSettings())
			if _, ok := v.Find(hint); !ok || !v.HasText("在备忘录里点一下输入位置，"+hint) {
				t.Fatalf("instruction stale %s", hint)
			}
			if got, ok := v.Find(start); !ok || got != anchor {
				t.Fatalf("moved from %v to %v", anchor, got)
			}
		}
		onboardingEvidence(t, v, "completion-"+style.ID)
	}

	// A different installed input method may warn without blocking a local tool.
	s.conflicts = keyboardConflictState{trigger: "right_alt", overlap: shortcutOverlap{"voice-doubao", "豆包输入法"}}
	if !s.onboardingSummary().keyboardReady {
		t.Fatal("another input method hid a working keyboard")
	}
	s.currentVoiceTool = "voice-doubao"
	s.tools = []*voiceTool{{id: "voice-doubao", name: "豆包输入法", kind: voiceInputMethod, active: true, liveText: voiceToolLiveTextMarkedRange, snapshot: voicetools.Snapshot{
		State: voicetools.Ready, Actions: []voicetools.Action{{Saved: &voicetools.SavedShortcut{Codes: []uint16{61}}}},
	}}}
	v := ui.NewTester(s.onboardingView, windowMinWidth, windowMinHeight)
	v.SetPreferences(ui.Preferences{ReduceMotion: true})
	v.Frame()
	if !v.HasText("触发键冲突") || s.onboardingSummary().keyboardReady {
		t.Fatal("selected input method overlap was not surfaced")
	}
	testutil.NoError(t, v.Click("切换触发键为"+keyboardKeycapAccessibleLabel("right_meta")))
	v.Frame()
	if v.HasText("触发键冲突") || !v.HasText("重新检查声音组件") {
		t.Fatal("did not distinguish overlap from component status")
	}
}
