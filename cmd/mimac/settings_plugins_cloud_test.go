// [INPUT] Cloud provider configurations and credential fixtures.
// [OUTPUT] Regression coverage for vendor cards and concrete configured provider choices.
// [POS] Plugin cloud settings tests. Update CLAUDE.md with this contract.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/voicetools"
)

func TestCloudRecognitionHasOneCardPerProviderVendor(t *testing.T) {
	var got []string
	for _, provider := range cloudProviderCards() {
		got = append(got, cloudProviderDisplayName(provider))
		if provider != provider.vendor() {
			t.Errorf("provider card %q is not an atomic vendor choice", provider.key)
		}
	}
	want := []string{"火山引擎", "阿里云百炼", "硅基流动", "ElevenLabs", "Deepgram", "OpenAI", "Groq", "自定义 OpenAI 兼容"}
	if !slices.Equal(got, want) {
		t.Fatalf("cloud provider cards = %q, want %q", got, want)
	}
}

func TestConfiguredCloudChoicesKeepEachConcreteDashScopeProvider(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	qwen := qwenProvider.batchConfig(openaispeech.Config{})
	funASR := funASRProvider.batchConfig(openaispeech.Config{})
	groq := groqProvider.batchConfig(openaispeech.Config{})
	settings := cloudSpeechSettings{Provider: qwenProvider.key, Batch: map[string]openaispeech.Config{
		qwenProvider.key: qwen, funASRProvider.key: funASR, groqProvider.key: groq,
	}}
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	keys := speechTestSecrets{
		openAISpeechAccount(qwen):   "qwen-fixture-key",
		openAISpeechAccount(funASR): "fun-fixture-key",
		openAISpeechAccount(groq):   "",
	}
	got := configuredCloudSpeechProvidersUsingStores(path, speechTestSecrets{}, keys)
	want := []speechProvider{qwenProvider, funASRProvider}
	if !slices.Equal(got, want) {
		t.Fatalf("configured cloud choices = %v, want both concrete DashScope providers %v", got, want)
	}
}

func TestCloudSpeechMigratesLegacySelectionAndKeepsEndpointAccount(t *testing.T) {
	for _, pair := range []struct {
		name, current, expectedCurrent, expectedProvider string
		enabled                                          []string
	}{
		{"seed selected", volcASRToolID, openAISpeechToolID, seedProvider.key, []string{volcASRToolID, openAISpeechToolID}},
		{"seed enabled", "", "", seedProvider.key, []string{volcASRToolID}},
		{"batch selected", openAISpeechToolID, openAISpeechToolID, groqProvider.key, []string{volcASRToolID, openAISpeechToolID}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			dir := t.TempDir()
			toolsPath := filepath.Join(dir, "tools.json")
			prior := toolPreferences{Version: 1, Enabled: pair.enabled, Current: pair.current}
			if err := saveToolPreferences(toolsPath, prior); err != nil {
				t.Fatal(err)
			}
			cfg := volcasr.Config{Endpoint: "wss://seed.example.test/transcription", ResourceID: "legacy-resource"}
			if err := saveVolcASRConfig(filepath.Join(dir, volcASRSettingsFilename), cfg); err != nil {
				t.Fatal(err)
			}
			legacyBatch := groqProvider.batchConfig(openaispeech.Config{})
			if err := saveOpenAISpeechConfig(filepath.Join(dir, openAISpeechSettingsFilename), legacyBatch); err != nil {
				t.Fatal(err)
			}
			keys := speechTestSecrets{}
			credentials := volcasr.Credentials{AppID: "legacy-app", AccessToken: "legacy-token"}
			if err := writeVolcASRCredentials(keys, cfg, credentials); err != nil {
				t.Fatal(err)
			}
			got, err := migrateCloudSpeechToolPreferences(toolsPath, prior)
			if err != nil || !slices.Equal(got.Enabled, []string{openAISpeechToolID}) || got.Current != pair.expectedCurrent {
				t.Fatalf("migration failed: %+v, %v", got, err)
			}
			stored, err := readToolPreferences(toolsPath)
			if err != nil || !slices.Equal(stored.Enabled, got.Enabled) || stored.Current != got.Current {
				t.Fatalf("saved preferences differ: %+v, %v", stored, err)
			}
			settings, err := loadCloudSpeechSettings(filepath.Join(dir, cloudSpeechSettingsFilename))
			if err != nil || settings.Provider != pair.expectedProvider {
				t.Fatalf("provider after migration = %q, %v", settings.Provider, err)
			}
			seed, err := settings.seedConfig(dir)
			if err != nil || seed != cfg {
				t.Fatalf("legacy Seed endpoint or resource ID changed: %v", err)
			}
			gotKey, err := readVolcASRCredentials(keys, seed)
			if err != nil || gotKey != credentials {
				t.Fatalf("legacy account was no longer usable: %v", err)
			}
			retried, err := migrateCloudSpeechToolPreferences(toolsPath, prior)
			if err != nil || !slices.Equal(retried.Enabled, got.Enabled) || retried.Current != got.Current {
				t.Fatalf("retry was not idempotent: %+v, %v", retried, err)
			}
		})
	}
}

func TestCloudSpeechSaveRestoresKeychainIfSettingsWriteFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	keys := speechTestSecrets{"existing": "original"}
	settings := cloudSpeechSettings{Provider: openAIProvider.key}
	for _, account := range []string{"existing", "new"} {
		if err := saveCloudSpeechConfiguration(path, settings, keys, account, "replacement"); err == nil {
			t.Fatal("settings save unexpectedly succeeded")
		}
		if len(keys) != 1 || keys["existing"] != "original" {
			t.Fatal("credential write was not rolled back")
		}
	}
	if err := saveCloudSpeechConfiguration(filepath.Join(dir, "cloud.json"), settings, keys, "existing", "replacement"); err != nil ||
		keys["existing"] != "replacement" {
		t.Fatalf("one save did not commit settings and credentials: %v", err)
	}
}

func TestCloudProviderCatalogUsesEqualTwoColumnCardsWithoutInlineForms(t *testing.T) {
	tools := builtInVoiceTools()
	for _, tool := range tools {
		tool.active = true
		tool.snapshot.State = voicetools.Ready
	}
	host := &shell{
		settingsState: settingsState{
			pageHistoryStack:            pageHistoryStack{page: pagePlugins},
			pluginFilter:                pluginCategoryCloud,
			cloudProviderStatusesLoaded: true,
			cloudProviderStatuses: map[string]bool{
				seedProvider.key: false, qwenProvider.key: true, siliconProvider.key: false,
				elevenLabsProvider.key: false, deepgramProvider.key: false, openAIProvider.key: true,
				groqProvider.key: false, customProvider.key: false,
			},
		},
		voiceToolsState: voiceToolsState{
			tools: tools, currentVoiceTool: openAISpeechToolID,
		},
	}
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				a := appAppearance(dark, size)
				host.preferencesState.value.TextSize = size
				host.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
				view := ui.NewTesterWith(host.settings, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
				group := func(label string) ui.Rect {
					t.Helper()
					card, ok := view.AccessByRole(ui.RoleGroup, label)
					if !ok || card.Offscreen {
						t.Fatalf("card %q missing or offscreen", label)
					}
					return card.Bounds
				}
				left := group("火山引擎")
				right := group("阿里云百炼")
				if left.Y != right.Y || left.X+left.W+spaceLG != right.X || left.W != right.W || left.H != right.H {
					t.Fatalf("first provider row is not an equal two-column pair: left=%v right=%v", left, right)
				}
				if left.H > 84 {
					t.Fatalf("provider card exceeds the compact two-row height: %v", left)
				}
				if _, ok := view.AccessByRole(ui.RoleSwitch, "启用火山引擎"); ok {
					t.Fatal("a cloud destination must not expose an enable switch")
				}
				if _, ok := view.AccessByRole(ui.RoleButton, "配置火山引擎"); !ok {
					t.Fatal("provider card has no compact configuration gear")
				}
				if _, ok := view.AccessByRole(ui.RoleButton, "配置阿里云百炼"); !ok || !view.HasText("配置…") {
					t.Fatal("provider card does not use the semantic gear symbol")
				}
				if view.HasText("API 密钥") || view.HasText("Endpoint") {
					t.Fatal("provider credentials were expanded inside a catalog card")
				}
			})
		}
	}
}

func TestConfiguredCloudProviderShowsReadyMarkAndKeepsUseAction(t *testing.T) {
	tool := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", kind: voiceRecognition}
	host := &shell{
		voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}},
		settingsState:   settingsState{cloudProviderStatuses: map[string]bool{groqProvider.key: true}},
	}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { host.cloudProviderCard(c, a, groqProvider, seedProvider, "已配置") },
		int(modalWidth), int(pluginCardHeight+settingsRowHeight))
	if _, ok := view.AccessByRole(ui.RoleImage, "已就绪"); !ok {
		t.Fatal("configured provider has no readiness checkmark")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "使用Groq"); !ok {
		t.Fatal("ready but inactive provider has no Use action")
	}
	if view.HasText("当前") {
		t.Fatal("inactive provider is labeled as the current engine")
	}
}

func TestUnconfiguredCloudProviderConfiguresWithoutSelecting(t *testing.T) {
	tool := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", kind: voiceRecognition}
	s := &shell{
		voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}},
		settingsState: settingsState{
			pluginFilter: pluginCategoryCloud, cloudProviderStatusesLoaded: true,
			cloudProviderStatuses: map[string]bool{seedProvider.key: false},
		},
	}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.pluginSettings(c, a)
		s.renderSettingsModal(c, a)
	}, windowMinWidth, windowMinHeight)
	if err := view.Click("配置火山引擎"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if s.settingsModalID != "cloud/"+seedProvider.key || s.currentVoiceTool != "" {
		t.Fatalf("configuration opened modal=%q and selected=%q", s.settingsModalID, s.currentVoiceTool)
	}
}

func TestSingleProviderModalUsesItsOwnCredentialStatus(t *testing.T) {
	for _, tc := range []struct {
		name              string
		configured        bool
		changeDestination bool
		wantStored        bool
	}{
		{name: "active provider snapshot does not leak into modal"},
		{name: "changed endpoint uses its own credential status", configured: true, changeDestination: true},
		{name: "saved endpoint shows its credential status", configured: true, wantStored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := cloudSpeechSettings{
				Provider: seedProvider.key,
				Batch:    map[string]openaispeech.Config{openAIProvider.key: openAIProvider.batchConfig(openaispeech.Config{})},
			}
			selection, err := settings.selection(t.TempDir(), openAIProvider)
			if err != nil {
				t.Fatal(err)
			}
			tool := &voiceTool{
				id: openAISpeechToolID, name: "云端语音供应商", kind: voiceRecognition, active: true,
				snapshot: voicetools.Snapshot{State: voicetools.Ready, Source: openAISpeechKeySaved},
			}
			draft := &openAISpeechSettingsDraft{
				settings: settings, original: selection, editing: selection, providerLocked: true,
			}
			if tc.changeDestination {
				draft.editing.batch.BaseURL = "https://changed.example.test/v1"
			}
			host := &shell{
				voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}},
				settingsState: settingsState{
					cloudProviderStatuses: map[string]bool{openAIProvider.key: tc.configured},
					settingsModalID:       "cloud/" + openAIProvider.key,
				},
				openAISpeechDraft: draft,
			}
			a := appAppearance(false, 0)
			host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
			view := ui.NewTester(func(c *ui.Context) { host.renderSettingsModal(c, a) }, 620, 640)
			if view.HasText("已存入钥匙串") != tc.wantStored || view.HasText("尚未存入钥匙串") || view.HasText("保存后检查钥匙串") {
				t.Fatalf("unexpected credential status for this endpoint: %v", view.Texts())
			}
			if view.HasText("移除凭据") != tc.wantStored {
				t.Fatal("credential removal did not follow the endpoint's stored state")
			}
		})
	}
}

func TestSingleProviderSettingsOmitTheLeadingRule(t *testing.T) {
	if cloudSettingsShowLeadingLine(&openAISpeechSettingsDraft{providerLocked: true}) {
		t.Fatal("single-provider modal retained the line above its first setting")
	}
	if !cloudSettingsShowLeadingLine(&openAISpeechSettingsDraft{}) {
		t.Fatal("general cloud settings lost the line after its provider selector")
	}
}

func TestInactiveCloudSavePersistsWithoutChangingTheCurrentProvider(t *testing.T) {
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	settings := cloudSpeechSettings{
		Provider: seedProvider.key,
		Batch:    map[string]openaispeech.Config{openAIProvider.key: openAIProvider.batchConfig(openaispeech.Config{})},
	}
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	selection, err := settings.selection(dir, openAIProvider)
	if err != nil {
		t.Fatal(err)
	}
	draft := &openAISpeechSettingsDraft{
		path: path, settings: settings, original: selection, editing: selection, providerLocked: true,
	}
	draft.editing.batch.Prompt = "fallback transcription"
	tool := &voiceTool{id: openAISpeechToolID, active: false}
	host := &shell{
		voiceToolsState:   voiceToolsState{tools: []*voiceTool{tool}},
		settingsState:     settingsState{cloudProviderStatusesLoaded: true},
		openAISpeechDraft: draft,
	}
	done := make(chan struct{})
	host.updateCloudSpeechWithDispatch(tool, draft, false, func(callback func()) {
		callback()
		close(done)
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("inactive cloud settings save did not complete")
	}
	got, err := loadCloudSpeechSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != seedProvider.key {
		t.Fatalf("saving a fallback changed the active provider from %q to %q", seedProvider.key, got.Provider)
	}
	if got.Batch[openAIProvider.key].Prompt != "fallback transcription" {
		t.Fatalf("fallback settings were not persisted: %+v", got.Batch[openAIProvider.key])
	}
	if tool.active || host.cloudProviderStatusesLoaded || host.cloudProviderStatuses != nil {
		t.Fatalf("inactive save unexpectedly enabled the tool or retained stale statuses: active=%t loaded=%t statuses=%v", tool.active, host.cloudProviderStatusesLoaded, host.cloudProviderStatuses)
	}
}
