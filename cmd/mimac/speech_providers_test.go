package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/platform/secretstore"
)

func TestSpeechProviderPresetsUseSharedTransportAndCredentials(t *testing.T) {
	old, _ := (openaispeech.Config{UseForDictationFallback: true}).Normalize()
	seen := make(map[string]bool)
	for _, provider := range speechProviders {
		if seen[provider.name] {
			t.Fatal("duplicate provider name")
		}
		seen[provider.name] = true
		if provider == seedProvider || provider == customProvider {
			continue
		}
		cfg, err := provider.batchConfig(old).Normalize()
		if err != nil || cfg.BaseURL != provider.endpoint || cfg.Model != provider.model || batchSpeechProvider(cfg) != provider {
			t.Fatalf("%s did not resolve to its intended contract: %v", provider.name, err)
		}
		if provider != openAIProvider && cfg.UseForDictationFallback {
			t.Fatal("fallback consent was passed to a different destination")
		}
		if _, err := withOpenAISpeechCredential(speechTestSecrets{}, cfg); !errors.Is(err, errOpenAISpeechKeyMissing) {
			t.Fatalf("%s was allowed without credentials", provider.name)
		}
	}
	if len(seen) != 6 {
		t.Fatal("preset list is incomplete")
	}
	custom := customProvider.batchConfig(old)
	if custom.BaseURL != "" || custom.Model != "" || custom.UseForDictationFallback {
		t.Fatal("custom selection reused a built-in destination")
	}
	secrets := speechTestSecrets{}
	compatible := openaispeech.Config{BaseURL: deepgramProvider.endpoint, Model: "custom-model"}
	if err := writeOpenAISpeechCredential(secrets, compatible, "synthetic-compatible-key"); err != nil {
		t.Fatal(err)
	}
	deepgram := deepgramProvider.batchConfig(old)
	if _, err := secrets.Get(openAISpeechAccount(deepgram)); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatal("the native protocol inherited credentials from a compatible gateway")
	}
}

func TestSpeechProviderMenuKeepsCurrentDestinationUntilSave(t *testing.T) {
	batch := &voiceTool{id: openAISpeechToolID}
	seed := &voiceTool{id: volcASRToolID, active: true}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{batch, seed}, currentVoiceTool: seed.id}}
	saved, _ := (openaispeech.Config{UseForDictationFallback: true}).Normalize()
	s.openAISpeechDraft = &openAISpeechSettingsDraft{saved: saved, config: saved, key: "unsubmitted"}
	view := ui.NewTester(func(c *ui.Context) {
		s.speechProviderMenu(c, appAppearance(false, 0), seedProvider, false)
	}, 280, 55)
	if err := view.Click("选择供应商"); err != nil {
		t.Fatal(err)
	}
	want := []string{"OpenAI", "Groq", "硅基流动 SenseVoice", "Deepgram", volcASRToolName, "自定义 OpenAI 兼容"}
	if !slices.Equal(view.Menu(), want) {
		t.Fatalf("supplier menu = %v, want %v", view.Menu(), want)
	}
	if err := view.ChooseMenuItem("Deepgram"); err != nil {
		t.Fatal(err)
	}
	draft := s.openAISpeechDraft
	if s.currentVoiceTool != seed.id || batch.active || draft == nil || !s.pendingBatchSpeechProvider(batch) ||
		draft.config.Protocol != openaispeech.ProtocolDeepgram || draft.key != "" || draft.config.UseForDictationFallback {
		t.Fatal("switching supplier changed the current route or carried credentials before save")
	}
}
