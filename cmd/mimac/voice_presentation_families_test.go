package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	nativeprefs "mimac.local/mimac/internal/platform/preferences"
	"mimac.local/mimac/internal/pluginrt"
)

func newVoicePresentationFamilyTest(t *testing.T, value hostPreferences, dir string) (*shell, *voiceTool, *voiceTool) {
	t.Helper()
	inputMethod := &voiceTool{id: "external-input-method", kind: voiceInputMethod, voicePromptBundleID: "test.input-method", active: true, releaseReady: true}
	provider := &voiceTool{id: "registered-provider", kind: voiceRecognition, directText: true, active: true, releaseReady: true}
	s := &shell{
		preferencesState: preferencesState{path: filepath.Join(dir, "preferences.json"), value: value},
		voiceToolsState: voiceToolsState{
			tools: []*voiceTool{inputMethod, provider}, toolPreferencesPath: filepath.Join(dir, "tools.json"),
			toolPreferences: toolPreferences{Version: 1, Enabled: []string{inputMethod.id, provider.id}},
		},
	}
	var err error
	s.plugins, err = pluginrt.New(s.voicePresentationManifest())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.plugins.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, inputMethod, provider
}

func requireVoicePresentationFamilySelection(t *testing.T, s *shell, tool *voiceTool, want voicePresentationMode) {
	t.Helper()
	if err := s.selectVoiceTool(tool); err != nil {
		t.Fatal(err)
	}
	checkVoicePresentationFamily(t, s, want)
}

func checkVoicePresentationFamily(t *testing.T, s *shell, want voicePresentationMode) {
	t.Helper()
	state := s.nativePreferencesState(nativeprefs.Dictation, false)
	if canFollow := s.currentVoiceTool == "external-input-method"; state.CanFollowVoiceTool != canFollow {
		t.Errorf("follow option for %s = %t, want %t", s.currentVoiceTool, state.CanFollowVoiceTool, canFollow)
	}
	if mode, ok := voicePresentationModeForIndex(state.VoicePresentation); !ok || mode != want {
		t.Errorf("settings for %s = %q, want %q", s.currentVoiceTool, mode, want)
	}
	if mode, active := s.voiceOverlay.mode, s.voicePresentationActive(); mode != want || active != isLocalVoicePresentation(want) {
		t.Errorf("HUD for %s = %q (active %t), want %q", s.currentVoiceTool, mode, active, want)
	}
}

func TestVoicePresentationFamiliesFollowDotAndSphere(t *testing.T) {
	s, ime, provider := newVoicePresentationFamilyTest(t, defaultHostPreferences(), t.TempDir())
	requireVoicePresentationFamilySelection(t, s, ime, voicePresentationMiMacSphere)
	if err := s.applyVoicePresentationPreference(voicePresentationFollowTool); err != nil {
		t.Fatal(err)
	}
	checkVoicePresentationFamily(t, s, voicePresentationFollowTool)

	s.preferencesState.value.ShowLiveText = true
	requireVoicePresentationFamilySelection(t, s, provider, voicePresentationDotBar)
	if !s.voiceOverlay.interim.PartialsEnabled() {
		t.Error("direct dot bar did not enable live captions")
	}
	if err := s.applyVoicePresentationPreference(voicePresentationFollowTool); err == nil {
		t.Error("provider accepted follow-tool")
	}
	checkVoicePresentationFamily(t, s, voicePresentationDotBar)
	if err := s.applyVoicePresentationPreference(voicePresentationMiMacSphere); err != nil {
		t.Fatal(err)
	}
	requireVoicePresentationFamilySelection(t, s, ime, voicePresentationFollowTool)
	requireVoicePresentationFamilySelection(t, s, provider, voicePresentationMiMacSphere)
}

func TestVoicePresentationFamiliesForDirectRecognitionPlugins(t *testing.T) {
	for _, id := range []string{appleSpeechToolID, openAISpeechToolID, volcASRToolID, localASRToolID} {
		t.Run(id, func(t *testing.T) {
			s, ime, _ := newVoicePresentationFamilyTest(t, defaultHostPreferences(), t.TempDir())
			var provider *voiceTool
			for _, tool := range builtInVoiceTools() {
				if tool.id == id {
					provider = tool
					break
				}
			}
			if provider == nil || !provider.directText || canFollowVoiceToolPrompt(provider) {
				t.Fatalf("%s does not use direct recognition without a native prompt", id)
			}
			provider.active = true
			s.tools = []*voiceTool{ime, provider}
			s.toolPreferences.Enabled = []string{ime.id, provider.id}

			requireVoicePresentationFamilySelection(t, s, ime, voicePresentationMiMacSphere)
			if err := s.applyVoicePresentationPreference(voicePresentationFollowTool); err != nil {
				t.Fatal(err)
			}
			requireVoicePresentationFamilySelection(t, s, provider, voicePresentationDotBar)
			if err := s.applyVoicePresentationPreference(voicePresentationMiMacSphere); err != nil {
				t.Fatal(err)
			}
			requireVoicePresentationFamilySelection(t, s, ime, voicePresentationFollowTool)
			requireVoicePresentationFamilySelection(t, s, provider, voicePresentationMiMacSphere)
		})
	}
}

func TestVoicePresentationFamiliesRememberBothLocalStylesForInputMethods(t *testing.T) {
	for _, imeMode := range []voicePresentationMode{voicePresentationDotBar, voicePresentationMiMacSphere} {
		t.Run(string(imeMode), func(t *testing.T) {
			providerMode := voicePresentationMiMacSphere
			if imeMode == voicePresentationMiMacSphere {
				providerMode = voicePresentationDotBar
			}
			s, ime, provider := newVoicePresentationFamilyTest(t, defaultHostPreferences(), t.TempDir())
			requireVoicePresentationFamilySelection(t, s, ime, voicePresentationMiMacSphere)
			if err := s.applyVoicePresentationPreference(imeMode); err != nil {
				t.Fatal(err)
			}
			requireVoicePresentationFamilySelection(t, s, provider, voicePresentationDotBar)
			if err := s.applyVoicePresentationPreference(providerMode); err != nil {
				t.Fatal(err)
			}
			requireVoicePresentationFamilySelection(t, s, ime, imeMode)
			requireVoicePresentationFamilySelection(t, s, provider, providerMode)
		})
	}
}

func TestVoicePresentationFamiliesSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	s, ime, provider := newVoicePresentationFamilyTest(t, defaultHostPreferences(), dir)
	for _, selection := range []struct {
		tool *voiceTool
		mode voicePresentationMode
	}{{ime, voicePresentationFollowTool}, {provider, voicePresentationMiMacSphere}} {
		if err := s.selectVoiceTool(selection.tool); err != nil {
			t.Fatal(err)
		}
		if err := s.applyVoicePresentationPreference(selection.mode); err != nil {
			t.Fatal(err)
		}
	}
	reloaded, err := readHostPreferences(s.preferencesState.path)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := readToolPreferences(s.toolPreferencesPath)
	if err != nil {
		t.Fatal(err)
	}
	restarted, ime, provider := newVoicePresentationFamilyTest(t, reloaded, dir)
	restarted.toolPreferences = tools
	restarted.restoreVoiceTools(tools, func(string) error { return nil })
	restarted.syncVoiceOverlay()
	checkVoicePresentationFamily(t, restarted, voicePresentationMiMacSphere)
	requireVoicePresentationFamilySelection(t, restarted, ime, voicePresentationFollowTool)
	requireVoicePresentationFamilySelection(t, restarted, provider, voicePresentationMiMacSphere)
}

func TestVoicePresentationFamiliesMigrateLegacySingleField(t *testing.T) {
	for _, tc := range []struct {
		legacy, provider voicePresentationMode
	}{
		{voicePresentationFollowTool, voicePresentationDotBar},
		{voicePresentationDotBar, voicePresentationDotBar},
		{voicePresentationMiMacSphere, voicePresentationMiMacSphere},
	} {
		t.Run(string(tc.legacy), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "preferences.json")
			raw := fmt.Sprintf(`{"version":2,"show_in_dock":false,"voice_presentation":%q}`, tc.legacy)
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			loaded, err := readHostPreferences(path)
			if err != nil {
				t.Fatal(err)
			}
			s, ime, provider := newVoicePresentationFamilyTest(t, loaded, dir)
			requireVoicePresentationFamilySelection(t, s, ime, tc.legacy)
			requireVoicePresentationFamilySelection(t, s, provider, tc.provider)
			unchanged, err := os.ReadFile(path)
			if err != nil || string(unchanged) != raw {
				t.Fatalf("reading and switching rewrote legacy preferences: %q, %v", unchanged, err)
			}
			requireVoicePresentationFamilySelection(t, s, ime, tc.legacy)
			newIME := voicePresentationDotBar
			if tc.legacy == newIME {
				newIME = voicePresentationMiMacSphere
			}
			if err := s.applyVoicePresentationPreference(newIME); err != nil {
				t.Fatal(err)
			}
			requireVoicePresentationFamilySelection(t, s, provider, tc.provider)
		})
	}
}
