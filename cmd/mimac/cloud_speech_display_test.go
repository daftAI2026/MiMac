package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/voicetools"
)

func TestCloudSpeechDisplayRevisionAndSavedSelection(t *testing.T) {
	path := voicePickerTestSettingsPath(t)
	tool := &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	save := func(model string) cloudSpeechSettings {
		t.Helper()
		cfg := siliconProvider.batchConfig(openaispeech.Config{})
		cfg.Model = model
		st := cloudSpeechSettings{Provider: siliconProvider.key, Batch: map[string]openaispeech.Config{siliconProvider.key: cfg}}
		if err := st.save(path); err != nil {
			t.Fatal(err)
		}
		return st
	}
	save("TeleAI/TeleSpeechASR")
	if got := s.onboardingVoiceLabel(); got != "TeleSpeechASR" {
		t.Fatal(got)
	}
	st := save(siliconProvider.model)
	if got := s.voiceSelectionLabel(); got != "TeleSpeechASR" {
		t.Fatalf("same revision read through to disk: %s", got)
	}
	s.finishCloudSpeechSave(tool, &openAISpeechSettingsDraft{}, path, st, cloudSpeechSelection{provider: siliconProvider}, false, nil)
	const want = "SenseVoice Small · 硅基流动"
	if s.onboardingVoiceLabel() != want || s.voiceSelectionLabel() != want || s.voiceToolSelectionName(tool) != want {
		t.Fatalf("saved selection not shared: %+v", s.cloudSpeechDisplay())
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	tool.sequence++
	if got := s.onboardingVoiceLabel(); got != "语音工具未就绪" {
		t.Fatalf("invalid settings reused a model label: %s", got)
	}
	save("TeleAI/TeleSpeechASR")
	tool.sequence++
	if got := s.voiceSelectionLabel(); got != "TeleSpeechASR" {
		t.Fatal(got)
	}
}

func TestCloudSpeechDisplayCardFollowsConfiguredFamily(t *testing.T) {
	tool := &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	configureMappingBatchChoices(t, s, funASRProvider, qwenProvider)
	// Inventory order is independent of the saved family.
	s.cloudSpeechConfiguredChoices = []speechProvider{qwenProvider, funASRProvider}
	target := s.cloudCardProvider(qwenProvider)
	if target != funASRProvider || s.cloudModelLabels(target).full != "Fun-ASR-Flash（2026-06-15）" {
		t.Fatalf("card resolved to %s", target.key)
	}
	a := appAppearance(false, 0)
	view := ui.NewTester(func(c *ui.Context) {
		s.cloudProviderSettings(c, a, tool, qwenProvider)
	}, 380, 620)
	view.Frame()
	if draft := s.openAISpeechDraft; draft == nil || draft.editing.provider != target {
		t.Fatal("card editor selected a different model")
	}
	s.cloudSpeechConfiguredChoices = []speechProvider{qwenProvider}
	target = s.cloudCardProvider(qwenProvider)
	if target != qwenProvider || cloudProviderCardAction(target, s.currentCloudProvider(), true) != cloudProviderSelect {
		t.Fatal("remaining family was incorrectly marked as selected")
	}
}

func TestCloudSpeechDisplayLegacySeedResourceFailure(t *testing.T) {
	path := voicePickerTestSettingsPath(t)
	st := cloudSpeechSettings{Provider: seedProvider.key, SeedUseForDictationFallback: true}
	if err := st.save(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), volcASRSettingsFilename), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &shell{}
	if d := s.cloudSpeechDisplay(); d.labels != (speechModelLabels{}) || d.fallback != "" {
		t.Fatal("invalid legacy settings invented a version or a fallback")
	}
}
