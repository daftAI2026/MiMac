package main

import (
	"errors"
	"io"
	"mimac.local/mimac/internal/adapters/volcasr"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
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
		if _, err := withProviderCredential(speechTestSecrets{}, cfg, provider); !errors.Is(err, errOpenAISpeechKeyMissing) {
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
	path := filepath.Join(t.TempDir(), cloudSpeechSettingsFilename)
	cfg, _ := (volcasr.Config{}).Normalize()
	selection := cloudSpeechSelection{provider: seedProvider, seed: cfg}
	host := &shell{voiceToolsState: voiceToolsState{currentVoiceTool: openAISpeechToolID},
		openAISpeechDraft: &openAISpeechSettingsDraft{path: path, original: selection, editing: selection}}
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	host.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", size: accessoryIconSize}: nil}
	a := appAppearance(false, 0)
	view := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().Children(func() { host.openAISpeechSettings(c, a, tool) })
	}, 660, 560)
	for _, sample := range []struct {
		provider speechProvider
		fields   []string
	}{
		{openAIProvider, []string{"接口地址", "模型", "语言", "提示词", "API 密钥"}},
		{groqProvider, []string{"接口地址", "模型", "语言", "提示词", "API 密钥"}},
		{siliconProvider, []string{"接口地址", "模型", "API 密钥"}},
		{deepgramProvider, []string{"接口地址", "模型", "语言", "API 密钥"}},
		{seedProvider, []string{"Endpoint", "Resource ID", "App ID", "Access Token"}},
		{customProvider, []string{"接口地址", "模型", "语言", "提示词", "API 密钥"}},
	} {
		if err := view.Click("选择供应商"); err != nil {
			t.Fatal(err)
		}
		want := []string{"OpenAI", "Groq", "硅基流动 SenseVoice", "Deepgram", volcASRToolName, "自定义 OpenAI 兼容"}
		if !slices.Equal(view.Menu(), want) {
			t.Fatalf("supplier menu = %v, want %v", view.Menu(), want)
		}
		if err := view.ChooseMenuItem(sample.provider.name); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"接口地址", "模型", "语言", "提示词", "API 密钥", "Endpoint", "Resource ID", "App ID", "Access Token"} {
			element, found := view.AccessByRole(ui.RoleTextField, field)
			if found != slices.Contains(sample.fields, field) || found && element.Offscreen {
				t.Fatalf("%s field %q visibility = %t, element = %+v", sample.provider.name, field, found, element)
			}
		}
		draft := host.openAISpeechDraft
		if host.currentVoiceTool != tool.id || draft.original != selection || draft.editing.provider != sample.provider ||
			draft.editing.batch.Protocol != sample.provider.protocol || draft.key != "" {
			t.Fatalf("choosing %s altered the saved tool or used the wrong transport", sample.provider.name)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("provider selection persisted before save")
		}
	}
}

func TestCloudSpeechBatchProvidersSendOnlyAfterRelease(t *testing.T) {
	for _, provider := range []speechProvider{openAIProvider, groqProvider, siliconProvider, deepgramProvider, customProvider} {
		t.Run(provider.key, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if provider == deepgramProvider {
					if r.URL.Path != "/v1/listen" || r.Header.Get("Content-Type") != "audio/wav" ||
						r.Header.Get("Authorization") != "Token test-key" || r.URL.Query().Get("model") != provider.model {
						t.Errorf("unexpected Deepgram request: %s", r.URL.Path)
					}
					wav, err := io.ReadAll(r.Body)
					if err != nil || len(wav) != 50 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
						t.Errorf("invalid Deepgram WAV body: %v", err)
					}
					io.WriteString(w, `{"results":{"channels":[{"alternatives":[{"transcript":"final"}]}]}}`)
				} else {
					if r.URL.Path != "/v1/audio/transcriptions" || r.Header.Get("Authorization") != "Bearer test-key" {
						t.Errorf("unexpected compatible request: %s", r.URL.Path)
					}
					model := provider.model
					if provider == customProvider {
						model = "custom-model"
					}
					if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("model") != model {
						t.Errorf("incorrect multipart model: %v", err)
					}
					io.WriteString(w, `{"text":"final"}`)
				}
			}))
			defer server.Close()
			cfg := provider.batchConfig(openaispeech.Config{})
			cfg.BaseURL = server.URL + "/v1"
			if provider == customProvider {
				cfg.Model = "custom-model"
			}
			keys := speechTestSecrets{}
			if err := writeOpenAISpeechCredential(keys, cfg, "test-key"); err != nil {
				t.Fatal(err)
			}
			selection := cloudSpeechSelection{provider: provider, batch: cfg}
			sink, err := selection.open(t.Context(), keys)
			if err != nil {
				t.Fatal(err)
			}
			defer sink.Close()
			if err := sink.TryWrite([]int16{1, 2, 3}); err != nil || requests.Load() != 0 {
				t.Fatalf("batch sent before release or rejected PCM: %v", err)
			}
			if err := sink.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if final, err := sink.FinalText(); err != nil || final != "final" || requests.Load() != 1 {
				t.Fatalf("unexpected result or request count: %q, %v, %d", final, err, requests.Load())
			}
		})
	}
}
