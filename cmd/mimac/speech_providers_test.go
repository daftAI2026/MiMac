// [INPUT] Speech provider metadata and representative configurations.
// [OUTPUT] Catalog names, resource choices, authentication and credential visibility regressions.
// [POS] Host speech provider catalog tests.
package main

import (
	"errors"
	"image"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/secretstore"
)

func TestSpeechProviderPresetsUseSharedTransportAndCredentials(t *testing.T) {
	old, _ := (openaispeech.Config{UseForDictationFallback: true}).Normalize()
	legacy, _ := (openaispeech.Config{Model: "gpt-4o-transcribe"}).Normalize()
	if old.Model != "gpt-transcribe" || openAIProvider.batchConfig(legacy).Model != "gpt-4o-transcribe" {
		t.Fatal("the current default or saved OpenAI model was not preserved")
	}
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
	if len(seen) != 9 {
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

func TestSpeechProvidersExposeOfficialWebsitesAndCredentialPages(t *testing.T) {
	want := map[string][2]string{
		seedProvider.key:       {"https://www.volcengine.com/product/doubao-speech", "https://console.volcengine.com/speech/app"},
		qwenProvider.key:       {"https://bailian.console.aliyun.com/", "https://bailian.console.aliyun.com/?tab=model#/api-key"},
		funASRProvider.key:     {"https://bailian.console.aliyun.com/", "https://bailian.console.aliyun.com/?tab=model#/api-key"},
		siliconProvider.key:    {"https://siliconflow.cn/", "https://cloud.siliconflow.cn/account/ak"},
		elevenLabsProvider.key: {"https://elevenlabs.io/", "https://elevenlabs.io/app/settings/api-keys"},
		deepgramProvider.key:   {"https://deepgram.com/", "https://console.deepgram.com/"},
		openAIProvider.key:     {"https://platform.openai.com/", "https://platform.openai.com/api-keys"},
		groqProvider.key:       {"https://groq.com/", "https://console.groq.com/keys"},
		customProvider.key:     {"", ""},
	}
	for _, provider := range speechProviders {
		got, ok := want[provider.key]
		if !ok || provider.websiteURL != got[0] || provider.apiKeyURL != got[1] {
			t.Errorf("%s provider links = %q / %q; want %q / %q", provider.key, provider.websiteURL, provider.apiKeyURL, got[0], got[1])
		}
	}
}

func TestSpeechProviderMenuKeepsCurrentDestinationUntilSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), cloudSpeechSettingsFilename)
	cfg, _ := (volcasr.Config{}).Normalize()
	selection := cloudSpeechSelection{provider: seedProvider, seed: cfg}
	host := &shell{voiceToolsState: voiceToolsState{currentVoiceTool: openAISpeechToolID},
		openAISpeechDraft: &openAISpeechSettingsDraft{path: path, original: selection, editing: selection}}
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).FillWidth().Children(func() { host.openAISpeechSettings(c, a, tool) })
	}, 660, 560)
	for _, sample := range []struct {
		provider speechProvider
		fields   []string
	}{
		{openAIProvider, []string{"接口地址", "语言", "提示词", "API 密钥"}},
		{groqProvider, []string{"接口地址", "语言", "提示词", "API 密钥"}},
		{siliconProvider, []string{"接口地址", "API 密钥"}},
		{deepgramProvider, []string{"接口地址", "语言", "API 密钥"}},
		{elevenLabsProvider, []string{"接口地址", "语言", "API 密钥"}},
		{qwenProvider, []string{"接口地址", "语言", "API 密钥"}},
		{seedProvider, []string{"Endpoint", "API 密钥"}},
		{customProvider, []string{"接口地址", "模型", "语言", "提示词", "API 密钥"}},
	} {
		if err := view.Click("选择供应商"); err != nil {
			t.Fatal(err)
		}
		want := []string{"火山引擎", "-", "阿里云百炼", "硅基流动", "ElevenLabs", "Deepgram", "OpenAI", "Groq", "-", "自定义 OpenAI 兼容"}
		if !slices.Equal(view.Menu(), want) {
			t.Fatalf("supplier menu = %v, want %v", view.Menu(), want)
		}
		host.openAISpeechDraft.revealSecret = true
		if err := view.ChooseMenuItem(sample.provider.vendorLabel()); err != nil {
			t.Fatal(err)
		}
		if host.openAISpeechDraft.revealSecret {
			t.Fatalf("switching to %s retained the prior secret visibility", sample.provider.name)
		}
		secretLabel := "API 密钥"
		if slices.Contains(sample.fields, "Access Token") {
			secretLabel = "Access Token"
		}
		if slices.Contains(sample.fields, secretLabel) {
			if _, ok := view.AccessByRole(ui.RoleButton, "显示 "+secretLabel); !ok {
				t.Errorf("%s secret field has no accessible visibility toggle", sample.provider.name)
			}
		}
		if view.HasText("获取密钥") != (sample.provider.apiKeyURL != "") {
			t.Errorf("%s credential link visibility does not match provider link", sample.provider.name)
		}
		if sample.provider.apiKeyURL != "" {
			link, linkOK := view.AccessByRole(ui.RoleLink, "获取密钥")
			heading, headingOK := view.AccessByRole(ui.RoleHeading, "凭据")
			secretFieldName := "API 密钥"
			if slices.Contains(sample.fields, "Access Token") {
				secretFieldName = "Access Token"
			}
			field, fieldOK := view.AccessByRole(ui.RoleTextField, secretFieldName)
			if !linkOK || !headingOK || !fieldOK || link.Offscreen || heading.Offscreen || field.Offscreen ||
				link.Bounds.Y > heading.Bounds.Y+heading.Bounds.H || link.Bounds.Y+link.Bounds.H > field.Bounds.Y {
				t.Errorf("%s credential link is not in the group heading above its field: heading=%+v link=%+v field=%+v",
					sample.provider.name, heading, link, field)
			}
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

func TestCloudSecretVisibilityToggleFitsModalWidthAndClosesHidden(t *testing.T) {
	settings := cloudSpeechSettings{Provider: openAIProvider.key,
		Batch: map[string]openaispeech.Config{openAIProvider.key: openAIProvider.batchConfig(openaispeech.Config{})}}
	selection, err := settings.selection(t.TempDir(), openAIProvider)
	if err != nil {
		t.Fatal(err)
	}
	draft := &openAISpeechSettingsDraft{settings: settings, original: selection, editing: selection, providerLocked: true}
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}, openAISpeechDraft: draft}
	a := appAppearance(false, 1)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	// Distinct bitmaps verify the cloud row selects the requested tint in the symbol cache.
	idle, hover, pressed := color.RGBA{R: 255, A: 255}, color.RGBA{G: 255, A: 255}, color.RGBA{B: 255, A: 255}
	for tint, ink := range map[ui.Color]color.RGBA{
		a.theme.TextMuted: idle, a.theme.Text: hover, a.theme.Text.Alpha(0.7): pressed,
	} {
		pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
		pixel.SetRGBA(0, 0, ink)
		host.navigationSymbols[symbolKey{name: "eye.slash", size: credentialEyeSize, tint: tint}] = ui.NewBitmap(pixel)
	}
	view := ui.NewTester(func(c *ui.Context) {
		host.openAISpeechProviderSettings(c, a, tool, &openAIProvider)
	}, int(modalWidth-2*settingsPaneInset), int(windowMinHeight-settingsPaneInset*2))
	if draft.revealSecret {
		t.Fatal("API secrets are visible on the first render")
	}
	field, fieldOK := view.AccessByRole(ui.RoleTextField, "API 密钥")
	reveal, revealOK := view.AccessByRole(ui.RoleButton, "显示 API 密钥")
	if !fieldOK || !revealOK || field.Offscreen || reveal.Offscreen || field.Bounds.W < credentialInputMinWidth {
		t.Fatalf("API key controls do not fit the modal: field=%+v reveal=%+v", field, reveal)
	}
	if reveal.Bounds.X < field.Bounds.X || reveal.Bounds.X+reveal.Bounds.W > field.Bounds.X+field.Bounds.W {
		t.Fatalf("visibility control is not inside the API key field: field=%+v control=%+v", field, reveal)
	}
	getKey, getKeyOK := view.AccessByRole(ui.RoleLink, "获取密钥")
	if !getKeyOK || getKey.Offscreen || getKey.Bounds.X+getKey.Bounds.W > modalWidth-2*settingsPaneInset {
		t.Fatalf("API key link does not fit the modal: %+v", getKey)
	}
	credentialHeading, headingOK := view.AccessByRole(ui.RoleHeading, "凭据")
	if !headingOK || credentialHeading.Offscreen || getKey.Bounds.Y > field.Bounds.Y ||
		getKey.Bounds.Y+getKey.Bounds.H > field.Bounds.Y ||
		getKey.Bounds.Y+getKey.Bounds.H/2 < credentialHeading.Bounds.Y+credentialHeading.Bounds.H/2-1 ||
		getKey.Bounds.Y+getKey.Bounds.H/2 > credentialHeading.Bounds.Y+credentialHeading.Bounds.H/2+1 {
		t.Fatalf("API key link is not on the credential group heading: heading=%+v link=%+v field=%+v", credentialHeading, getKey, field)
	}
	x, y := reveal.Bounds.X+reveal.Bounds.W/2, reveal.Bounds.Y+reveal.Bounds.H/2
	symbolPixel := func() color.RGBA { return view.Image().RGBAAt(int(x), int(y)) }
	if got := symbolPixel(); got != idle {
		t.Errorf("normal visibility symbol pixel = %v, want %v", got, idle)
	}
	view.Move(x, y)
	if got := symbolPixel(); got != hover {
		t.Errorf("hovered visibility symbol pixel = %v, want %v", got, hover)
	}
	view.Press(x, y)
	if got := symbolPixel(); got != pressed {
		t.Errorf("pressed visibility symbol pixel = %v, want %v", got, pressed)
	}
	draft.setProbeResult(nil, time.Millisecond)
	view.Release(x, y)
	if !draft.revealSecret {
		t.Fatal("API key reveal button did not expose its state")
	}
	if draft.probeStatus != "连接成功 · 1 ms" {
		t.Fatal("revealing a credential reset the connection result without changing the draft")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "隐藏 API 密钥"); !ok {
		t.Fatal("revealed API key button did not update its accessibility label")
	}
	host.settingsModalID = "cloud/" + openAIProvider.key
	host.closeSettingsModal()
	if host.openAISpeechDraft != nil {
		t.Fatal("closing the cloud modal retained the secret draft")
	}
}

func TestSeedAccessTokenUsesSharedInlineVisibilityControl(t *testing.T) {
	legacy := volcasr.Config{AuthMode: volcasr.AuthLegacy}
	settings := cloudSpeechSettings{Provider: seedProvider.key, Seed: &legacy}
	selection, err := settings.selection(t.TempDir(), seedProvider)
	if err != nil {
		t.Fatal(err)
	}
	draft := &openAISpeechSettingsDraft{settings: settings, original: selection, editing: selection, providerLocked: true}
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}, openAISpeechDraft: draft}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		host.openAISpeechProviderSettings(c, a, tool, &seedProvider)
	}, int(modalWidth-2*settingsPaneInset), 520)
	token, tokenOK := view.AccessByRole(ui.RoleTextField, "Access Token")
	reveal, revealOK := view.AccessByRole(ui.RoleButton, "显示 Access Token")
	getKey, linkOK := view.AccessByRole(ui.RoleLink, "获取密钥")
	if !tokenOK || !revealOK || !linkOK || token.Offscreen || reveal.Offscreen || getKey.Offscreen ||
		reveal.Bounds.X < token.Bounds.X || reveal.Bounds.X+reveal.Bounds.W > token.Bounds.X+token.Bounds.W || getKey.Bounds.Y >= token.Bounds.Y {
		t.Fatalf("Seed Access Token does not share the inline credential treatment: token=%+v reveal=%+v link=%+v", token, reveal, getKey)
	}
	if err := view.Click("显示 Access Token"); err != nil {
		t.Fatal(err)
	}
	if !draft.revealSecret {
		t.Fatal("Access Token visibility toggle did not reveal the draft")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "隐藏 Access Token"); !ok {
		t.Fatal("revealed Access Token button did not update its accessibility label")
	}
}

func TestCloudSpeechBatchProvidersSendOnlyAfterRelease(t *testing.T) {
	for _, provider := range []speechProvider{openAIProvider, groqProvider, siliconProvider, deepgramProvider, elevenLabsProvider, customProvider} {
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
				} else if provider == elevenLabsProvider {
					if r.URL.Path != "/v1/speech-to-text" || r.Header.Get("xi-api-key") != "test-key" || r.Header.Get("Authorization") != "" ||
						r.FormValue("model_id") != "scribe_v2" || r.FormValue("language_code") != "zh" || r.FormValue("model") != "" ||
						r.FormValue("language") != "" || r.FormValue("prompt") != "" || r.FormValue("tag_audio_events") != "false" ||
						r.FormValue("timestamps_granularity") != "none" {
						t.Errorf("unexpected ElevenLabs request: %s", r.URL.Path)
					}
					file, header, err := r.FormFile("file")
					if err != nil {
						t.Error(err)
						return
					}
					defer file.Close()
					wav, err := io.ReadAll(file)
					if err != nil || header.Header.Get("Content-Type") != "audio/wav" || len(wav) != 50 || string(wav[:4]) != "RIFF" ||
						string(wav[8:12]) != "WAVE" || !slices.Equal(wav[44:], []byte{1, 0, 2, 0, 3, 0}) {
						t.Errorf("invalid ElevenLabs WAV: %v", err)
					}
					io.WriteString(w, `{"text":"final","language_code":"zho","words":[]}`)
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
			if provider == elevenLabsProvider {
				cfg.Language, cfg.Prompt = "zh", "not forwarded to ElevenLabs"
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

func TestCloudSpeechModelAndAuthDraftsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	seed, _ := (volcasr.Config{}).Normalize()
	selection := cloudSpeechSelection{provider: seedProvider, seed: seed}
	draft := &openAISpeechSettingsDraft{path: path, editing: selection, original: selection}
	host := &shell{openAISpeechDraft: draft}
	host.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", size: accessoryIconSize}: nil}
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	view := ui.NewTester(func(c *ui.Context) { host.openAISpeechSettings(c, appAppearance(false, 0), tool) }, 460, 700)
	choose := func(menu, label string) {
		t.Helper()
		if err := view.Click(menu); err != nil {
			t.Fatal(err)
		}
		if err := view.ChooseMenuItem(label); err != nil {
			t.Fatal(err)
		}
	}
	choose("选择计费资源", "并发版")
	if draft.editing.seed.ResourceID != "volc.seedasr.sauc.concurrent" || draft.destinationChanged() {
		t.Fatal("resource choice changed the credential account or used the wrong resource")
	}
	if !view.HasText("豆包流式 2.0") {
		t.Fatalf("missing compact Seed label: %v", view.Texts())
	}
	if err := view.Click("选择识别模型"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"豆包流式语音识别模型 2.0", "豆包流式语音识别模型 1.0", "自定义资源"}; !slices.Equal(view.Menu(), want) {
		t.Fatalf("model menu = %v, want %v", view.Menu(), want)
	}
	if err := view.ChooseMenuItem("豆包流式语音识别模型 1.0"); err != nil {
		t.Fatal(err)
	}
	if draft.editing.seed.ResourceID != "volc.bigasr.sauc.concurrent" || !view.HasText("豆包流式 1.0") {
		t.Fatal("switching versions lost the supported billing choice")
	}
	choose("选择识别模型", "自定义资源")
	if _, ok := view.AccessByRole(ui.RoleTextField, "Resource ID"); !ok || !view.HasText("自定义资源") {
		t.Fatal("custom resource is not editable")
	}
	draft.editing.seed.ResourceID = "existing-custom-resource"
	if err := view.Click("选择鉴权方式"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"新版 API Key", "旧版应用凭据"}; !slices.Equal(view.Menu(), want) {
		t.Fatalf("authentication menu = %v, want %v", view.Menu(), want)
	}
	if err := view.ChooseMenuItem("新版 API Key"); err != nil {
		t.Fatal(err)
	}
	if _, ok := view.AccessByRole(ui.RoleTextField, "App ID"); ok {
		t.Fatal("legacy credentials can still be edited in API Key mode")
	}
	field, ok := view.AccessByRole(ui.RoleTextField, "API 密钥")
	if !ok || field.Offscreen {
		t.Fatal("API Key input is missing")
	}
	draft.credentials.APIKey = "synthetic-volc-key"
	settings, selected, account, value, err := draft.prepareSave()
	secrets := speechTestSecrets{}
	if err != nil || value != draft.credentials.APIKey || account == volcASRAccount(seed) || !draft.destinationChanged() {
		t.Fatal("API Key draft did not produce a distinct credential account")
	}
	if err := saveCloudSpeechConfiguration(path, settings, secrets, account, value); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), value) {
		t.Fatal("configuration is unreadable or contains the credential")
	}
	settings, err = loadCloudSpeechSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := settings.selection(dir, settings.provider())
	if err != nil || reloaded != selected || reloaded.seed.ResourceID != "existing-custom-resource" || reloaded.seed.AuthMode != volcasr.AuthAPIKey {
		t.Fatal("custom resource or authentication mode changed on reload")
	}
	seedKey, err := readVolcASRCredentials(secrets, reloaded.seed)
	if err != nil || seedKey.APIKey != value {
		t.Fatal("reloaded settings cannot read the corresponding credential entry")
	}
}

func TestAlibabaModelsShareVendorAndKeepSeparateRegionalSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	settings := cloudSpeechSettings{Provider: qwenProvider.key, Batch: map[string]openaispeech.Config{
		qwenProvider.key: {BaseURL: "https://fixture.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", Language: "yue"},
	}}
	selected, err := settings.selection(dir, settings.provider())
	if err != nil {
		t.Fatal(err)
	}
	host := &shell{openAISpeechDraft: &openAISpeechSettingsDraft{path: path, settings: settings, original: selected, editing: selected}}
	host.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", size: accessoryIconSize}: nil}
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	view := ui.NewTester(func(c *ui.Context) { host.openAISpeechSettings(c, appAppearance(false, 0), tool) }, 420, 700)
	if err := view.Click("选择识别模型"); err != nil {
		t.Fatal(err)
	}
	if err := view.ChooseMenuItem("Fun-ASR-Flash（2026-06-15）"); err != nil {
		t.Fatal(err)
	}
	draft := host.openAISpeechDraft
	current := draft.editing.batch
	if draft.original != selected || draft.editing.provider != funASRProvider || current.Model != openaispeech.FunASRDefaultModel ||
		current.Protocol != openaispeech.ProtocolFunASR || current.Language != "" ||
		current.BaseURL != "https://fixture.ap-southeast-1.maas.aliyuncs.com/api/v1" {
		t.Fatalf("Fun-ASR selection used the wrong settings: %q, %q, %q", current.Model, current.Language, current.BaseURL)
	}
	for _, label := range []string{"阿里云百炼", "松键后转写", "新加坡", "多语，含中文方言和英语"} {
		if !slices.Contains(view.Texts(), label) {
			t.Errorf("missing %q", label)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("model switch wrote settings before saving")
	}
	draft.key = "mock-dashscope-key"
	data, _, account, value, err := draft.prepareSave()
	if err != nil {
		t.Fatal(err)
	}
	keys := speechTestSecrets{openAISpeechAccount(selected.batch): "mock-qwen-key"}
	if err := saveCloudSpeechConfiguration(path, data, keys, account, value); err != nil {
		t.Fatal(err)
	}
	saved, err := loadCloudSpeechSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	fun, err := saved.selection(dir, saved.provider())
	if err != nil {
		t.Fatal(err)
	}
	qwen, err := saved.selection(dir, qwenProvider)
	if err != nil || qwen != selected || fun.provider != funASRProvider || account == openAISpeechAccount(qwen.batch) ||
		keys[account] != "mock-dashscope-key" || keys[openAISpeechAccount(qwen.batch)] != "mock-qwen-key" {
		t.Fatal("reopen changed the other model, region, language or credential")
	}
}

func TestCloudSpeechLanguageFieldFollowsSavedProviderAndModel(t *testing.T) {
	for _, tc := range []struct {
		name, model, language, wantField string
		provider                         speechProvider
	}{
		{name: "OpenAI current model", model: "gpt-transcribe", language: "zh", wantField: "languages[]", provider: openAIProvider},
		{name: "OpenAI automatic detection", model: "gpt-transcribe", provider: openAIProvider},
		{name: "OpenAI explicit legacy model", model: "gpt-4o-transcribe", language: "zh", wantField: "language", provider: openAIProvider},
		{name: "compatible endpoint with identical model ID", model: "gpt-transcribe", language: "zh", wantField: "language", provider: customProvider},
		{name: "Groq", model: groqProvider.model, language: "zh", wantField: "language", provider: groqProvider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Errorf("invalid form: %v", err)
					return
				}
				if r.URL.Path != "/v1/audio/transcriptions" || r.FormValue("model") != tc.model || r.FormValue("prompt") != "dictation context" {
					t.Error("wrong transcription URL, model or prompt")
				}
				for _, field := range []string{"language", "languages", "languages[]"} {
					var want []string
					if field == tc.wantField {
						want = []string{tc.language}
					}
					if got := r.MultipartForm.Value[field]; !slices.Equal(got, want) {
						t.Errorf("%s = %q, want %q", field, got, want)
					}
				}
				io.WriteString(w, `{"text":"测试","languages":[{"code":"zh"}]}`)
			}))
			defer server.Close()
			dir := t.TempDir()
			path := filepath.Join(dir, cloudSpeechSettingsFilename)
			batch := tc.provider.batchConfig(openaispeech.Config{})
			batch.BaseURL, batch.Model, batch.Language, batch.Prompt = server.URL+"/v1", tc.model, tc.language, "dictation context"
			draft := openAISpeechSettingsDraft{editing: cloudSpeechSelection{provider: tc.provider, batch: batch}, key: "synthetic-key"}
			settings, _, account, value, err := draft.prepareSave()
			if err != nil {
				t.Fatal(err)
			}
			keys := speechTestSecrets{}
			if err := saveCloudSpeechConfiguration(path, settings, keys, account, value); err != nil {
				t.Fatal(err)
			}
			saved, err := loadCloudSpeechSettings(path)
			if err != nil {
				t.Fatal(err)
			}
			selection, err := saved.selection(dir, saved.provider())
			if err != nil {
				t.Fatal(err)
			}
			sink, err := selection.open(t.Context(), keys)
			if err != nil {
				t.Fatal(err)
			}
			defer sink.Close()
			if err := sink.TryWrite([]int16{1, 2, 3}); err != nil || requests.Load() != 0 {
				t.Fatalf("invalid PCM or early cloud request: %v", err)
			}
			if err := sink.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if result, err := sink.FinalText(); err != nil || result != "测试" || requests.Load() != 1 {
				t.Fatalf("unexpected transcription result: %q, %v", result, err)
			}
		})
	}
}

func TestCloudSpeechModelMenuFitsAtLargeTextSize(t *testing.T) {
	const columnWidth = 328
	icon := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 12, 12)))
	a := appAppearance(false, 1)
	tool := &voiceTool{id: openAISpeechToolID, active: true}
	for _, provider := range speechProviders {
		for _, model := range provider.models() {
			selection := cloudSpeechSelection{provider: provider}
			if provider == seedProvider {
				selection.seed = volcasr.Config{Endpoint: volcasr.DefaultEndpoint, ResourceID: model.id}
			} else {
				selection.batch = provider.batchConfig(openaispeech.Config{})
				selection.batch.Model = model.id
			}
			host := &shell{openAISpeechDraft: &openAISpeechSettingsDraft{original: selection, editing: selection}}
			host.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", size: accessoryIconSize}: icon}
			label := model.compactLabel
			if label == "" {
				label = model.label
			}
			var textWidth float32
			view := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(&a.theme)
				textWidth, _ = c.MeasureText(0, ui.Span{Text: label, Font: a.theme.Font, Size: a.fonts.body})
				ui.Column(c).FillWidth().Children(func() { host.openAISpeechSettings(c, a, tool) })
			}, columnWidth, 680)
			control, ok := view.AccessByRole(ui.RoleMenuButton, "选择识别模型")
			if !ok || control.Offscreen || control.Bounds.X+control.Bounds.W > columnWidth-settingsRowInset {
				t.Errorf("%s model %q extends beyond the settings column: %+v", provider.name, model.label, control.Bounds)
			}
			if !slices.Contains(view.Texts(), label) || control.Bounds.W < textWidth+controlHeight+spaceXS {
				t.Errorf("%s model %q closed label %q needs %.1f pt, got %.1f", provider.name, model.id, label, textWidth+controlHeight+spaceXS, control.Bounds.W)
			}
			if provider == elevenLabsProvider {
				language, ok := view.AccessByRole(ui.RoleTextField, "语言")
				if !ok || language.Placeholder != "自动检测，如 zh、en" {
					t.Errorf("Scribe language placeholder = %q", language.Placeholder)
				}
				credential, ok := view.AccessByRole(ui.RoleTextField, "API 密钥")
				if !ok || credential.Placeholder != "需语音转文字权限" {
					t.Errorf("Scribe API key placeholder = %q", credential.Placeholder)
				}
			}
			if err := view.Click("选择识别模型"); err != nil || !slices.Contains(view.Menu(), model.label) {
				t.Errorf("%s model %q is missing its full menu label", provider.name, model.label)
			}
			if provider == openAIProvider && model.id != provider.model && !slices.Contains(view.Menu(), selection.modelLabels().full+"（旧版）") {
				t.Errorf("missing legacy marker for %q in %v", model.id, view.Menu())
			}
		}
	}
}

func TestCloudSpeechFallbackSelectionIsIndependentOfCurrentProvider(t *testing.T) {
	dir := t.TempDir()
	qwen := qwenProvider.batchConfig(openaispeech.Config{})
	qwen.BaseURL = "https://configured-qwen.example/v1"
	qwen.UseForDictationFallback = true
	groq := groqProvider.batchConfig(openaispeech.Config{})
	groq.BaseURL = "https://configured-groq.example/v1"
	groq.UseForDictationFallback = true
	settings := cloudSpeechSettings{Provider: groqProvider.key, Batch: map[string]openaispeech.Config{
		qwenProvider.key: qwen,
		groqProvider.key: groq,
	}}
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	settings, err := readCloudSpeechSettings(path)
	if err != nil {
		t.Fatalf("existing cloud-speech.json fallback format was not read: %v", err)
	}

	selection, ok := settings.fallbackSelection(dir)
	if !ok || selection.provider != groqProvider || selection.batch.BaseURL != groq.BaseURL || !selection.batch.UseForDictationFallback {
		t.Fatalf("current provider's fallback was not preferred: %+v, %t", selection, ok)
	}

	settings.Provider = seedProvider.key
	selection, ok = settings.fallbackSelection(dir)
	if !ok || selection.provider != qwenProvider || selection.batch.BaseURL != qwen.BaseURL || !selection.batch.UseForDictationFallback {
		t.Fatalf("fixed provider order was not used for an independent fallback: %+v, %t", selection, ok)
	}
}

func TestCloudSpeechFallbackRequiresSelectedProviderAndMatchingSampleRate(t *testing.T) {
	dir := t.TempDir()
	qwen := qwenProvider.batchConfig(openaispeech.Config{})
	qwen.UseForDictationFallback = true
	settings := cloudSpeechSettings{Provider: seedProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: qwen}}

	selection, ok := settings.fallbackSelectionForDictation(dir, openaispeech.SampleRate)
	if !ok || selection.provider != qwenProvider {
		t.Fatalf("matching-rate explicit fallback was not selected: %+v, %t", selection, ok)
	}
	if selection, ok := settings.fallbackSelectionForDictation(dir, openaispeech.SampleRate/2); ok {
		t.Fatalf("mismatched sample rate selected cloud fallback: %+v", selection)
	}
	settings.Batch[qwenProvider.key] = qwenProvider.batchConfig(openaispeech.Config{})
	if selection, ok := settings.fallbackSelectionForDictation(dir, openaispeech.SampleRate); ok {
		t.Fatalf("unselected provider was used as fallback: %+v", selection)
	}
}

func TestConfiguredCloudSpeechFallbackProvidersRequireConfigAndCredential(t *testing.T) {
	dir := t.TempDir()
	qwen := qwenProvider.batchConfig(openaispeech.Config{})
	deepgram := deepgramProvider.batchConfig(openaispeech.Config{})
	invalid := siliconProvider.batchConfig(openaispeech.Config{})
	invalid.BaseURL = "file:///invalid"
	groq := groqProvider.batchConfig(openaispeech.Config{})
	settings := cloudSpeechSettings{Provider: seedProvider.key, Batch: map[string]openaispeech.Config{
		qwenProvider.key:     qwen,
		deepgramProvider.key: deepgram,
		siliconProvider.key:  invalid,
		groqProvider.key:     groq,
		seedProvider.key:     {},
	}}
	secrets := speechTestSecrets{
		openAISpeechAccount(qwen):     "qwen-key",
		openAISpeechAccount(deepgram): "deepgram-key",
		openAISpeechAccount(invalid):  "invalid-config-key",
		openAISpeechAccount(groq):     "   ",
	}

	got := settings.configuredFallbackProviders(dir, secrets, nil)
	want := []speechProvider{qwenProvider, deepgramProvider}
	if !slices.Equal(got, want) {
		t.Fatalf("configured fallback providers = %v, want %v", got, want)
	}
}

func TestSetCloudSpeechFallbackProviderNormalizesSingleSelection(t *testing.T) {
	path := filepath.Join(t.TempDir(), cloudSpeechSettingsFilename)
	qwen := qwenProvider.batchConfig(openaispeech.Config{})
	qwen.UseForDictationFallback = true
	groq := groqProvider.batchConfig(openaispeech.Config{})
	groq.UseForDictationFallback = true
	custom := openaispeech.Config{BaseURL: "https://custom.example/v1", Model: "custom-model"}
	original := cloudSpeechSettings{Provider: seedProvider.key, Batch: map[string]openaispeech.Config{
		qwenProvider.key:   qwen,
		groqProvider.key:   groq,
		customProvider.key: custom,
	}}
	if err := original.save(path); err != nil {
		t.Fatal(err)
	}

	got, err := setCloudSpeechFallbackProvider(path, openAIProvider.key)
	if err != nil {
		t.Fatal(err)
	}
	got, err = readCloudSpeechSettings(path)
	if err != nil {
		t.Fatalf("saved fallback selection did not preserve cloud-speech.json format: %v", err)
	}
	if got.Provider != original.Provider || got.Batch[openAIProvider.key].BaseURL != openAIProvider.endpoint ||
		!got.Batch[openAIProvider.key].UseForDictationFallback {
		t.Fatalf("selected fallback settings = %+v", got)
	}
	for _, provider := range speechProviders {
		if provider == openAIProvider || provider == seedProvider {
			continue
		}
		if got.Batch[provider.key].UseForDictationFallback {
			t.Fatalf("selection remained enabled for %s", provider.key)
		}
	}
	if got.Batch[customProvider.key].BaseURL != custom.BaseURL || got.Batch[customProvider.key].Model != custom.Model {
		t.Fatal("changing fallback selection damaged an unselected provider's configuration")
	}

	cleared, err := setCloudSpeechFallbackProvider(path, "")
	if err != nil {
		t.Fatal(err)
	}
	for key, cfg := range cleared.Batch {
		if cfg.UseForDictationFallback {
			t.Fatalf("fallback remained enabled for %s after clearing", key)
		}
	}
	if cleared.Batch[customProvider.key].BaseURL != custom.BaseURL || cleared.Batch[customProvider.key].Model != custom.Model {
		t.Fatal("clearing fallback changed another provider's configuration")
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setCloudSpeechFallbackProvider(path, "not-a-provider"); err == nil {
		t.Fatal("unknown fallback provider was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("unknown provider changed cloud-speech.json: %v", err)
	}
}

func TestSetCloudSpeechFallbackCanClearMissingSettingsWithoutWritingInvalidJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), cloudSpeechSettingsFilename)
	if _, err := setCloudSpeechFallbackProvider(path, ""); err != nil {
		t.Fatal(err)
	}
	settings, err := readCloudSpeechSettings(path)
	if err != nil || settings.provider() == (speechProvider{}) {
		t.Fatalf("clearing a missing setting wrote unreadable cloud-speech.json: %+v, %v", settings, err)
	}
}

func TestCloudFallbackConsentUsesSavedChoiceAndExactDestination(t *testing.T) {
	const endpoint = "https://example.test/v1"
	authorized := openaispeech.Config{BaseURL: endpoint, UseForDictationFallback: true}
	for _, tc := range []struct {
		name            string
		draft, saved    openaispeech.Config
		changedProvider string
		want            bool
	}{
		{name: "revoked after opening", draft: authorized, saved: openaispeech.Config{BaseURL: endpoint}},
		{name: "selected after opening", draft: openaispeech.Config{BaseURL: endpoint}, saved: authorized, want: true},
		{name: "endpoint changed", draft: openaispeech.Config{BaseURL: "https://new.example.test/v1"}, saved: authorized},
		{name: "credential replaced", draft: authorized, saved: authorized, changedProvider: "custom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := cloudSpeechSettings{Batch: map[string]openaispeech.Config{"custom": tc.draft}}
			saved := cloudSpeechSettings{Batch: map[string]openaispeech.Config{"custom": tc.saved}}
			refreshCloudFallbackConsent(&draft, saved, tc.changedProvider)
			if got := draft.Batch["custom"].UseForDictationFallback; got != tc.want {
				t.Fatalf("cloud fallback consent = %t, want %t", got, tc.want)
			}
		})
	}
}
