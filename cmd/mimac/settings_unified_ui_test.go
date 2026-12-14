// [INPUT] Unified workspace fixtures and UI-only plugin catalog state.
// [OUTPUT] Regression coverage for model download, modal and ready-target presentation.
// [POS] Unified settings UI tests. Update CLAUDE.md with this contract.
package main

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/voicetools"
)

func TestWorkspaceSidebarIsTheFourUnifiedPages(t *testing.T) {
	got := make([]settingsPage, 0, len(sidebarEntries))
	for _, entry := range sidebarEntries {
		got = append(got, entry.page)
	}
	want := []settingsPage{pageHistory, pageMappings, pagePlugins, pageGeneral}
	if !slices.Equal(got, want) {
		t.Fatalf("workspace sidebar = %v, want %v", got, want)
	}
	if got := firstRunSettingsPage(initialSettingsPlan{open: true, firstRun: true}); got != pageMappings {
		t.Fatalf("first page = %q, want %q", got, pageMappings)
	}
}

func TestBrandEntryNavigatesToAbout(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	opened := false
	view := ui.NewTester(func(c *ui.Context) {
		s.settingsEntry(c, a, func() { opened = true })
	}, int(sidebarWidth), int(navigationHeight))
	button, ok := view.AccessByRole(ui.RoleButton, "关于 MiMac")
	if !ok {
		t.Fatal("brand row is not an About navigation button")
	}
	view.ClickAt(button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2)
	if !opened {
		t.Fatal("brand row did not activate About")
	}
}

func TestNativePreferencesFormIsScopedToGeneralWithoutModals(t *testing.T) {
	for _, test := range []struct {
		page      settingsPage
		modalOpen bool
		closing   bool
		want      bool
	}{
		{page: pageGeneral, want: true},
		{page: pageGeneral, modalOpen: true},
		{page: pageAbout},
		{page: pageMappings},
		{page: pageGeneral, closing: true},
	} {
		if got := nativePreferencesFormVisible(test.page, test.modalOpen, test.closing); got != test.want {
			t.Errorf("page=%q modal=%t closing=%t visible=%t, want %t", test.page, test.modalOpen, test.closing, got, test.want)
		}
	}
}

func TestCloudProviderCardsExposeAtomicProviderStateAndSelection(t *testing.T) {
	providers := cloudProviderCards()
	want := []string{"火山引擎", "阿里云百炼", "硅基流动 SenseVoice", "ElevenLabs", "Deepgram", "OpenAI", "Groq", "自定义 OpenAI 兼容"}
	got := make([]string, 0, len(providers))
	for _, provider := range providers {
		got = append(got, provider.vendorLabel())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("cloud provider cards = %q, want %q", got, want)
	}
	if got := cloudProviderCardStatus(seedProvider, seedProvider, true, false); got != "已配置" {
		t.Fatalf("current provider status = %q", got)
	}
	if got := cloudProviderCardStatus(openAIProvider, seedProvider, false, true); got != "未配置" {
		t.Fatalf("fallback provider status = %q", got)
	}
	if got := cloudProviderCardStatus(groqProvider, seedProvider, true, false); got != "已配置" {
		t.Fatalf("configured provider status = %q", got)
	}
	if got := cloudProviderCardStatus(groqProvider, seedProvider, false, false); got != "未配置" {
		t.Fatalf("unconfigured provider status = %q", got)
	}
	for _, test := range []struct {
		name       string
		provider   speechProvider
		current    speechProvider
		configured bool
		want       cloudProviderAction
	}{
		{"current", seedProvider, seedProvider, true, cloudProviderCurrent},
		{"needs credentials", groqProvider, seedProvider, false, cloudProviderConfigure},
		{"configured", groqProvider, seedProvider, true, cloudProviderSelect},
	} {
		if got := cloudProviderCardAction(test.provider, test.current, test.configured); got != test.want {
			t.Errorf("%s action = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestPluginCatalogFilterChangesVisibleAtomicGroups(t *testing.T) {
	tools := []*voiceTool{
		{id: openAISpeechToolID, name: "云端语音供应商", kind: voiceRecognition, systemArtwork: "waveform"},
		{id: appleSpeechToolID, name: "Apple 语音识别", kind: voiceRecognition, systemArtwork: "apple.logo", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}},
		{id: localASRToolID, name: "本机识别", kind: voiceRecognition, systemArtwork: "waveform", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}},
		{id: "fixture-external", name: "语音输入法示例", kind: voiceInputMethod, systemArtwork: "app", releaseReady: true, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}},
	}
	s := &shell{voiceToolsState: voiceToolsState{tools: tools}, settingsState: settingsState{
		cloudProviderStatusesLoaded: true,
		cloudProviderStatuses:       map[string]bool{},
	}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.pluginSettings(c, a)
		s.renderSettingsModal(c, a)
	}, 900, 660)
	if err := view.Click(string(pluginCategoryCloud)); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText("火山引擎") || view.HasText("语音输入法示例") {
		t.Fatalf("cloud filter did not isolate provider cards: %v", view.Texts())
	}
	if err := view.Click(string(pluginCategoryOffline)); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if view.HasText("当前引擎：") || view.HasText("尚未选择语音引擎") {
		t.Fatalf("plugin page still renders the redundant engine summary: %v", view.Texts())
	}
	filter, filterOK := view.Find(string(pluginCategoryOffline))
	openDirectory, directoryOK := view.Find("打开模型目录")
	if !filterOK || !directoryOK || math.Abs(float64(filter.Y+filter.H/2-(openDirectory.Y+openDirectory.H/2))) > float64(spaceXS) {
		t.Fatalf("model directory action is not aligned with the category filter row: filter=%v directory=%v", filter, openDirectory)
	}
	if !view.HasText("Apple 语音识别") || view.HasText("火山引擎") {
		t.Fatalf("offline filter did not isolate Apple and local ASR: %v", view.Texts())
	}
	apple, appleOK := view.AccessByRole(ui.RoleGroup, "Apple 语音识别")
	recommendations := localasr.RecommendedModels()
	if len(recommendations) == 0 {
		t.Fatal("built-in offline model catalog is empty")
	}
	model, modelOK := view.AccessByRole(ui.RoleGroup, recommendations[0].Name)
	if !appleOK || !modelOK || apple.Bounds.H != model.Bounds.H {
		t.Fatalf("offline cards are not equal height: Apple=%v model=%v", apple.Bounds, model.Bounds)
	}
	if err := view.Click(string(pluginCategoryVoiceInputMethod)); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !view.HasText("语音输入法示例") || view.HasText("Apple 语音识别") {
		t.Fatalf("external filter did not isolate external tools: %v", view.Texts())
	}
	if !view.HasText(string(pluginCategoryVoiceInputMethod)) {
		t.Fatalf("voice input methods are not grouped under %q: %v", pluginCategoryVoiceInputMethod, view.Texts())
	}
}

func TestReadyPluginCardSeparatesReadinessFromCurrentSelection(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.compactPluginCard(c, a, "Apple 语音识别", "已读取配置", "Apple 语音识别", "配置Apple 语音识别", "apple-speech",
			"", "apple.logo", false, false, true, true, false, nil,
			func() {}, func() {}, func() {})
	}, int(modalWidth), int(pluginCardHeight+settingsRowHeight))
	if _, ok := view.AccessByRole(ui.RoleImage, "已就绪"); !ok {
		t.Fatal("ready card has no accessible readiness checkmark")
	}
	if _, ok := view.AccessByRole(ui.RoleStatus, "当前"); !ok {
		t.Fatal("ready current card no longer identifies the active engine")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "使用Apple 语音识别"); ok {
		t.Fatal("current card also exposes a redundant Use action")
	}
}

func TestDeviceCardStatusReplacesSwitchRedundancyWithConnectionFacts(t *testing.T) {
	if got := deviceCatalogStatus("已启用", true, true, 82); got != "已连接 · 82%" {
		t.Fatalf("ready device status = %q, want a connection and battery fact", got)
	}
	if got := deviceCatalogStatus("未启用", false, true, 82); got != "未启用" {
		t.Fatalf("disabled device status = %q, want 未启用", got)
	}
	if got := deviceCatalogStatus("等待遥控器", false, false, 0); got != "等待遥控器" {
		t.Fatalf("waiting device status = %q, want actual waiting state", got)
	}
}

func TestReadyRecognitionAndVoiceInputCardsShowReadinessCheckmark(t *testing.T) {
	localModel := voicetools.ModelChoice{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B", Installed: true, Ready: true}
	apple := &voiceTool{id: appleSpeechToolID, name: "Apple 语音识别", kind: voiceRecognition, active: true,
		snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	local := &voiceTool{id: localASRToolID, name: "本机识别", kind: voiceRecognition, active: true,
		snapshot: voicetools.Snapshot{State: voicetools.Ready, ModelID: localModel.ID, Models: []voicetools.ModelChoice{localModel}}}
	input := &voiceTool{id: "fixture-input", name: "语音输入法示例", kind: voiceInputMethod, active: true,
		snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{apple, local, input}, currentVoiceTool: local.id}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		settingsColumns(c,
			func() { s.appleSpeechCard(c, a) },
			func() { s.localASRModelCard(c, a, local, localModel) },
			func() { s.externalToolCard(c, a, input) },
		)
	}, int(modalWidth), int(pluginCardHeight*2+spaceLG))
	readyMarks := 0
	for _, text := range view.Texts() {
		if text == "已就绪" {
			readyMarks++
		}
	}
	if readyMarks != 3 {
		t.Fatalf("ready Apple, local model, and voice input cards expose %d readiness labels: %v", readyMarks, view.Texts())
	}
	if _, ok := view.AccessByRole(ui.RoleStatus, "当前"); !ok {
		t.Fatal("ready current offline model has no separate Current label")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "使用Apple 语音识别"); !ok {
		t.Fatal("ready non-current Apple recognizer has no Use action")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "使用"+input.name); !ok {
		t.Fatal("ready non-current voice input method has no Use action")
	}
}

func TestPluginCatalogCategoriesAndDeviceCards(t *testing.T) {
	wantCategories := []pluginCategory{pluginCategoryAll, pluginCategoryDevice, pluginCategoryCloud, pluginCategoryOffline, pluginCategoryVoiceInputMethod}
	if !slices.Equal(pluginCategories, wantCategories) {
		t.Fatalf("plugin categories = %v, want %v", pluginCategories, wantCategories)
	}
	profiles := []devicePlugin{
		{ModuleID: "device-a", Profile: devices.Profile{ID: "device-a", Name: "遥控器甲"}},
		{ModuleID: "device-b", Profile: devices.Profile{ID: "device-b", Name: "遥控器乙"}},
	}
	s := &shell{
		deviceProfiles:  profiles,
		selectedProfile: "device-a",
		settingsState: settingsState{
			pluginFilter: pluginCategoryDevice, cloudProviderStatusesLoaded: true,
		},
	}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.pluginSettings(c, a)
		s.renderSettingsModal(c, a)
	}, 900, 660)
	for _, category := range wantCategories {
		if _, ok := view.AccessByRole(ui.RoleButton, string(category)); !ok {
			t.Errorf("plugin category %q is missing", category)
		}
	}
	first, firstOK := view.AccessByRole(ui.RoleGroup, "遥控器甲")
	second, secondOK := view.AccessByRole(ui.RoleGroup, "遥控器乙")
	if !firstOK || !secondOK || first.Bounds.Y != second.Bounds.Y || first.Bounds.X+first.Bounds.W+spaceLG != second.Bounds.X || first.Bounds.H != second.Bounds.H {
		t.Fatalf("device profiles are not equal two-column cards: first=%v second=%v", first.Bounds, second.Bounds)
	}
	if _, ok := view.AccessByRole(ui.RoleSwitch, "启用遥控器甲"); !ok {
		t.Fatal("device card has no remote enable switch")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "查看遥控器甲连接指引"); !ok {
		t.Fatal("device card has no compact connection guide action")
	}
	if _, ok := s.navigationSymbols[symbolKey{name: "info.circle", dark: a.theme.Dark, size: accessoryIconSize}]; !ok {
		t.Fatal("device card does not use the semantic information symbol")
	}
	if err := view.Click("查看遥控器甲连接指引"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if s.settingsModalID != deviceConnectionModalID || !view.HasText("首次连接") || !view.HasText("已经配对") || !view.HasText("蓝牙设置") {
		t.Fatalf("device configuration did not open the connection guide: modal=%q text=%v", s.settingsModalID, view.Texts())
	}
}

func TestOfflineCatalogSortsModelsByCaseInsensitiveName(t *testing.T) {
	models := []voicetools.ModelChoice{
		{ID: "whisper-tiny", Name: "Whisper tiny", Imported: true, Ready: true},
		{ID: "sherpa-parakeet-tdt-v3", Name: "Parakeet TDT 0.6B v3", Ready: true},
		{ID: "sherpa-firered-asr2-ctc", Name: "FireRedASR2 CTC"},
		{ID: "qwen3-asr-0-6b", Name: "qwen3-ASR 0.6B"},
		{ID: "whisper-medium", Name: "Whisper medium", Ready: true},
		{ID: "sherpa-paraformer-zh", Name: "paraformer 中文", Imported: true, Installed: true, Ready: true},
		{ID: "qwen3-asr-1-7b", Name: "Qwen3-ASR 1.7B"},
		{ID: "sherpa-sensevoice-small", Name: "SenseVoiceSmall"},
	}
	sortLocalASRModels(models)
	want := []string{
		"sherpa-firered-asr2-ctc", "sherpa-paraformer-zh", "sherpa-parakeet-tdt-v3",
		"qwen3-asr-0-6b", "qwen3-asr-1-7b", "sherpa-sensevoice-small", "whisper-medium", "whisper-tiny",
	}
	got := make([]string, len(models))
	for i, model := range models {
		got[i] = model.ID
	}
	if !slices.Equal(got, want) {
		t.Fatalf("offline model order = %v, want %v", got, want)
	}
}

func TestOfflineModelStatusSeparatesInstallationManifestAndReadiness(t *testing.T) {
	recommendation := localasr.RecommendedModels()[0]
	for _, test := range []struct {
		name, want string
		model      voicetools.ModelChoice
	}{
		{name: "not installed", model: voicetools.ModelChoice{ID: recommendation.ID}, want: "未安装 · " + recommendation.Size},
		{name: "manifest exists but weights are missing", model: voicetools.ModelChoice{ID: recommendation.ID, Imported: true}, want: "未安装 · " + recommendation.Size},
		{name: "manifest required", model: voicetools.ModelChoice{ID: recommendation.ID, Installed: true, NeedsManifest: true}, want: "需配置清单 · " + recommendation.Size},
		{name: "ready", model: voicetools.ModelChoice{ID: recommendation.ID, Installed: true, Ready: true}, want: "已就绪 · " + recommendation.Size},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := localASRModelStatus(test.model); got != test.want {
				t.Fatalf("model status = %q, want %q", got, test.want)
			}
		})
	}
}

func TestPluginCatalogUsesNamedSectionAndCardSpacing(t *testing.T) {
	if settingsSectionGap != 32 || spaceLG != 16 {
		t.Fatalf("plugin spacing tokens = section %gpt, card %gpt; want 32pt and 16pt", settingsSectionGap, spaceLG)
	}
}

func TestBuiltInOfflineModelDetailsRenderWithoutPlugin(t *testing.T) {
	userData := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, userData)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	a := appAppearance(false, 0)
	s := &shell{}
	view := ui.NewTester(func(c *ui.Context) {
		s.localASRModelSettings(c, a, nil, "whisper-tiny")
	}, 620, 520)
	if !view.HasText("Whisper tiny") || !view.HasText("手动安装与文件") || !view.HasText("打开模型来源") {
		t.Fatalf("built-in model details unavailable without active plugin: %v", view.Texts())
	}
}

func TestOfflineModelSeriesMenuRemainsInsideDetailedSettings(t *testing.T) {
	tool := &voiceTool{id: localASRToolID, snapshot: voicetools.Snapshot{
		SettingsPath: t.TempDir(), ModelID: "qwen3-asr-0-6b", State: voicetools.ConfigMissing,
		Models: []voicetools.ModelChoice{
			{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B"},
			{ID: "whisper-tiny", Name: "Whisper tiny"},
			{ID: "imported", Name: "导入模型", Imported: true},
		},
	}}
	s := &shell{voiceToolsState: voiceToolsState{localASRGroup: localasr.FamilyQwen}}
	view := testLocalASRView(s, tool, appAppearance(false, 0))
	if _, ok := view.AccessByRole(ui.RoleMenuButton, "选择模型系列"); !ok {
		t.Fatal("detailed model settings lost the model series selector")
	}
	if view.HasText("offline-filter/") {
		t.Fatal("catalog subfilter pills leaked into the detailed settings body")
	}
}

func TestImportedOfflineModelDetailsReadOnlyItsBoundManifest(t *testing.T) {
	root := t.TempDir()
	manifestPath := root + "/fixture/plugin.json"
	if err := os.MkdirAll(root+"/fixture", 0700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`{"id":"fixture","display_name":"Fixture","transport":"local_http","endpoint":"http://127.0.0.1:8764/v1/audio/transcriptions","sample_rate":16000,"model_files":[{"path":"weights.bin","bytes":32}]}`)
	if err := os.WriteFile(manifestPath, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	got, raw, ok := readImportedLocalASRManifest(manifestPath, "fixture")
	if !ok || got.DisplayName != "Fixture" || len(got.ModelFiles) != 1 || got.ModelFiles[0].Path != "weights.bin" || string(raw) != string(manifest) {
		t.Fatalf("imported manifest = %+v, %q, valid=%t", got, raw, ok)
	}
	if _, _, ok := readImportedLocalASRManifest(manifestPath, "another-model"); ok {
		t.Fatal("manifest for a different model was accepted")
	}
}

func TestSettingsModalEscapesAndClosesAfterSave(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{toolError: "固定错误提示"}
	open, saved := true, false
	view := ui.NewTester(func(c *ui.Context) {
		if open {
			close := func() { open = false }
			s.settingsModal(c, a, settingsModalView{
				title: "供应商配置", artwork: "openai.svg", monochrome: true,
				body: func() {
					ui.Text(c, "供应商设置").FontSize(a.fonts.body)
					ui.Text(c, "凭据").FontSize(a.fonts.body)
					for i := range 24 {
						ui.Text(c, "长正文内容").Key("long-body/" + string(rune('a'+i))).FontSize(a.fonts.body)
					}
				},
				footer: func() settingsModalFooter {
					return settingsModalFooter{
						status:      "凭据状态",
						cancelLabel: "取消", cancel: close,
						primaryLabel: "保存", primary: func() { saved = true; close() },
					}
				},
			}, close)
		}
	}, windowMinWidth, windowMinHeight)
	dialog, ok := view.AccessByRole(ui.RoleDialog, "供应商配置")
	if !ok || dialog.Bounds.W != modalWidth {
		t.Fatalf("modal width = %v, want %v", dialog.Bounds, modalWidth)
	}
	settingsRow, settingsOK := view.Access("供应商设置")
	credentialRow, credentialOK := view.Access("凭据")
	if !settingsOK || !credentialOK || credentialRow.Bounds.Y-settingsRow.Bounds.Y-settingsRow.Bounds.H < sectionGap {
		t.Fatalf("modal content rows are missing the shared gap: settings=%v credentials=%v", settingsRow.Bounds, credentialRow.Bounds)
	}
	if !view.HasText("凭据") {
		t.Fatal("modal body was not rendered")
	}
	save, saveOK := view.AccessByRole(ui.RoleButton, "保存")
	footerStatus, statusOK := view.AccessByRole(ui.RoleStatus, "凭据状态")
	if !saveOK || !statusOK || save.Bounds.Y <= credentialRow.Bounds.Y || !view.HasText("取消") {
		t.Fatalf("modal footer is missing or overlaps its body: save=%v status=%v credential=%v", save.Bounds, footerStatus.Bounds, credentialRow.Bounds)
	}
	errorStatus, errorOK := view.AccessByRole(ui.RoleStatus, "固定错误提示")
	if !errorOK || errorStatus.Bounds.Y <= credentialRow.Bounds.Y {
		t.Fatalf("modal error slot is not fixed below the body: error=%v credential=%v", errorStatus.Bounds, credentialRow.Bounds)
	}
	initialSaveY := save.Bounds.Y
	view.Scroll(320, 300, 0, 600)
	view.Frame()
	save, saveOK = view.AccessByRole(ui.RoleButton, "保存")
	if !saveOK || save.Bounds.Y != initialSaveY {
		t.Fatalf("modal footer moved with the scrolling body: initial y=%v, after scroll=%v", initialSaveY, save.Bounds.Y)
	}
	view.Key(0, ui.KeyEscape)
	view.Frame()
	if open || view.HasText("凭据") {
		t.Fatal("Escape did not close the modal")
	}

	open = true
	view.Frame()
	if err := view.Click("保存"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if !saved || open {
		t.Fatalf("save callback closed=%t, saved=%t", !open, saved)
	}
}

func TestWorkspaceEscapeDismissesModalWithoutClosingSettings(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{
		settingsState: settingsState{
			pageHistoryStack: pageHistoryStack{page: pageAbout},
			settingsModalID:  "apple-speech",
		},
		releaseVersion: "1.0",
	}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	if _, ok := view.AccessByRole(ui.RoleDialog, "Apple 语音识别"); !ok {
		t.Fatal("Apple settings modal was not shown in the workspace")
	}

	view.Key(0, ui.KeyEscape)
	view.Frame()
	if s.settingsModalID != "" {
		t.Fatalf("Escape left modal %q open", s.settingsModalID)
	}
	if _, ok := view.AccessByRole(ui.RoleDialog, "Apple 语音识别"); ok {
		t.Fatal("Escape did not dismiss the modal")
	}
	if !view.HasText("版本 1.0") {
		t.Fatal("Escape closed the settings workspace with the modal")
	}
}

func TestDeviceConnectionGuideOmitsRedundantMappingButton(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{deviceStatus: "未连接"}
	view := ui.NewTester(func(c *ui.Context) { s.deviceSettings(c, a) }, 600, 500)
	if view.HasText("按键映射") {
		t.Fatal("device connection guide still shows the redundant mapping button")
	}
}

func TestOfflineCatalogShowsBuiltInModelsBeforePluginActivation(t *testing.T) {
	userData := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, userData)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	tools := []*voiceTool{
		{id: appleSpeechToolID, name: "Apple 语音识别", kind: voiceRecognition, systemArtwork: "apple.logo"},
		{id: localASRToolID, name: "本机识别", kind: voiceRecognition, snapshot: voicetools.Snapshot{}},
	}
	a := appAppearance(false, 0)
	s := &shell{settingsState: settingsState{pluginFilter: pluginCategoryOffline}, voiceToolsState: voiceToolsState{tools: tools}}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.localASRCatalog(c, a)
		s.renderSettingsModal(c, a)
	}, 620, 800)
	for _, model := range []string{"Qwen3-ASR 0.6B", "Whisper tiny", "Paraformer 中文"} {
		if !view.HasText(model) {
			t.Errorf("inactive local catalog omitted %q", model)
		}
	}
	if view.HasText("尚未发现本机识别模型") {
		t.Fatal("inactive local catalog rendered the empty discovery placeholder")
	}
	if view.HasText(localASRImportedGroup) {
		t.Fatal("offline catalog still renders the nested family and import filter pills")
	}
	appleCard, appleOK := view.AccessByRole(ui.RoleGroup, "Apple 语音识别")
	if !appleOK {
		t.Fatal("Apple recognition card is missing")
	}
	for _, model := range localasr.RecommendedModels() {
		modelCard, modelOK := view.AccessByRole(ui.RoleGroup, model.Name)
		appleBeforeModel := appleCard.Bounds.Y < modelCard.Bounds.Y ||
			appleCard.Bounds.Y == modelCard.Bounds.Y && appleCard.Bounds.X < modelCard.Bounds.X
		if !modelOK || !appleBeforeModel {
			t.Fatalf("Apple was not placed before local recognition model %q: Apple=%v model=%v", model.Name, appleCard.Bounds, modelCard.Bounds)
		}
	}
	if _, ok := view.AccessByRole(ui.RoleSwitch, "启用Qwen3-ASR 0.6B"); ok {
		t.Fatal("a model must not expose an enable switch")
	}
	for _, label := range []string{"下载Qwen3-ASR 0.6B", "下载FireRedASR2 CTC", "下载Paraformer 中文"} {
		if _, ok := view.AccessByRole(ui.RoleButton, label); !ok {
			t.Errorf("missing %s", label)
		}
	}
	if err := view.Click("查看Qwen3-ASR 0.6B详情"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if view.HasText("plugin.json") || !view.HasText("下载") {
		t.Fatal("direct download must not require manual configuration")
	}
	if view.HasText("speech.cpp") || view.HasText("不会自动启动") || view.HasText("需运行") {
		t.Fatal("built-in model details still assign external service startup to the user")
	}
	if err := view.Click("手动安装与文件"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if s.settingsModalID != "offline/qwen3-asr-0-6b" || !view.HasText("打开模型目录") || !view.HasText("重新检查") {
		t.Fatalf("inactive model must support directory and rescan: %v", view.Texts())
	}
	if !view.HasText("Qwen3-ASR 0.6B") || !view.HasText("模型文件") || !view.HasText("plugin.json") {
		t.Fatalf("inactive catalog configuration lacks installation details: %v", view.Texts())
	}
	if !view.HasText("复制 plugin.json 清单") {
		t.Fatal("built-in manual details omitted the manifest copy action")
	}
}

func TestCatalogCardsStayCompactAndNotFoundToolsUseDownloadAction(t *testing.T) {
	apple := &voiceTool{id: appleSpeechToolID, name: "Apple 语音识别", kind: voiceRecognition, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	external := &voiceTool{id: "fixture-external", name: "语音输入法示例", kind: voiceApplication, active: true,
		installURL: "https://example.invalid", snapshot: voicetools.Snapshot{State: voicetools.NotFound}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{apple, external}}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		settingsColumns(c,
			func() { s.appleSpeechCard(c, a) },
			func() { s.externalToolCard(c, a, external) },
		)
	}, 620, 300)
	appleCard, appleOK := view.AccessByRole(ui.RoleGroup, "Apple 语音识别")
	externalCard, externalOK := view.AccessByRole(ui.RoleGroup, external.name)
	if !appleOK || !externalOK || appleCard.Bounds.H != externalCard.Bounds.H {
		t.Fatalf("Apple and external cards have different row heights: Apple=%v external=%v", appleCard.Bounds, externalCard.Bounds)
	}
	if _, ok := view.AccessByRole(ui.RoleSwitch, "启用"+external.name); ok {
		t.Fatal("missing external tool used a switch instead of its download action")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "下载"+external.name); !ok {
		t.Fatal("missing external tool has no download action in the switch slot")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "配置Apple 语音识别"); !ok {
		t.Fatal("Apple configuration gear is missing")
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "查看"+external.name+"详情"); !ok {
		t.Fatal("voice input card has no read-only details action")
	}
	if _, ok := s.navigationSymbols[symbolKey{name: "info.circle", dark: a.theme.Dark, size: accessoryIconSize}]; !ok {
		t.Fatal("voice input card does not use the semantic information symbol")
	}
	if appleCard.Bounds.H > 84 || externalCard.Bounds.H > 84 {
		t.Fatalf("plugin card exceeds the compact two-row height: Apple=%v external=%v", appleCard.Bounds, externalCard.Bounds)
	}
	use, ok := view.AccessByRole(ui.RoleButton, "使用Apple 语音识别")
	if !ok || use.Bounds.W >= appleCard.Bounds.W/2 {
		t.Fatalf("secondary use action occupies half the card: card=%v action=%v", appleCard.Bounds, use.Bounds)
	}
}

func TestInactiveOfflineModelSelectionPersistsBeforePluginActivation(t *testing.T) {
	userData := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, userData)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	root := filepath.Join(userData, "asr-plugins")
	model := voicetools.ModelChoice{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B"}
	tool := &voiceTool{id: localASRToolID, name: "本机识别"}
	startSawSelection := false
	runtime, err := pluginrt.New(pluginrt.Manifest{ID: tool.id, Start: func() (pluginrt.StopFunc, error) {
		selected, readErr := os.ReadFile(filepath.Join(root, "selected"))
		startSawSelection = readErr == nil && strings.TrimSpace(string(selected)) == model.ID
		tool.active = true
		return func() error { tool.stop(); return nil }, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	preferencesPath := filepath.Join(userData, "tools.json")
	s := &shell{
		plugins: runtime,
		voiceToolsState: voiceToolsState{
			tools: []*voiceTool{tool}, toolPreferencesPath: preferencesPath,
			toolPreferences: toolPreferences{Version: 1},
		},
	}
	if err := s.selectLocalASRModelFromCatalog(tool, model); err != nil {
		t.Fatal(err)
	}
	selected, err := os.ReadFile(filepath.Join(root, "selected"))
	if err != nil || strings.TrimSpace(string(selected)) != model.ID {
		t.Fatalf("selected model file = %q, %v", selected, err)
	}
	if !startSawSelection {
		t.Fatal("model selection was not persisted before plugin activation")
	}
	if !tool.active || s.currentVoiceTool != tool.id {
		t.Fatalf("inactive selection was not enabled and selected: active=%t current=%q", tool.active, s.currentVoiceTool)
	}
	preferences, err := readToolPreferences(preferencesPath)
	if err != nil || preferences.Current != tool.id || !slices.Contains(preferences.Enabled, tool.id) {
		t.Fatalf("tool preferences = %+v, %v", preferences, err)
	}
}

func TestExternalToolDetailsSeparateRowsWithoutTrailingDivider(t *testing.T) {
	if externalToolDetailNeedsDividerBefore(0) {
		t.Fatal("first external action has a leading divider")
	}
	if !externalToolDetailNeedsDividerBefore(1) || !externalToolDetailNeedsDividerBefore(2) {
		t.Fatal("external action rows are not separated")
	}
}

func TestSettingsListGroupSkipsNilRowsAndSeparatesAdjacentRows(t *testing.T) {
	a := appAppearance(false, 0)
	var rendered []string
	view := ui.NewTester(func(c *ui.Context) {
		rendered = rendered[:0]
		settingsListGroup(c, a,
			nil,
			func() {
				rendered = append(rendered, "模型")
				settingsValueRow(c, &a.theme, a.fonts.body, "模型", "Qwen3-ASR 0.6B")
			},
			nil,
			func() {
				rendered = append(rendered, "来源")
				settingsValueRow(c, &a.theme, a.fonts.body, "来源", "MiMac 推荐")
			},
			func() {
				rendered = append(rendered, "体积")
				settingsValueRow(c, &a.theme, a.fonts.body, "体积", "842 MB")
			},
			nil,
		)
	}, 480, 320)
	for _, want := range []string{"模型", "来源", "体积", "Qwen3-ASR 0.6B", "MiMac 推荐", "842 MB"} {
		if !view.HasText(want) {
			t.Fatalf("missing grouped row text %q in %v", want, view.Texts())
		}
	}
	if !slices.Equal(rendered, []string{"模型", "来源", "体积"}) {
		t.Fatalf("rendered rows = %v", rendered)
	}
}
