// [INPUT] Plugin catalog state, cloud credential readiness and discovered offline models.
// [OUTPUT] Atomic plugin cards plus concrete configured-provider and ready-model selection choices.
// [POS] Plugin catalog and mapping target discovery. Update CLAUDE.md with this contract.
package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

type pluginCategory string

const (
	pluginCategoryAll              pluginCategory = "全部"
	pluginCategoryDevice           pluginCategory = "设备"
	pluginCategoryCloud            pluginCategory = "云端供应商"
	pluginCategoryOffline          pluginCategory = "本机识别"
	pluginCategoryVoiceInputMethod pluginCategory = "语音输入法"
)

var pluginCategories = []pluginCategory{
	pluginCategoryAll, pluginCategoryDevice, pluginCategoryCloud, pluginCategoryOffline, pluginCategoryVoiceInputMethod,
}

func cloudProviderCards() []speechProvider {
	providers := make([]speechProvider, 0, 8)
	for _, provider := range speechProviders {
		if provider == provider.vendor() {
			providers = append(providers, provider)
		}
	}
	return providers
}

func cloudProviderDisplayName(provider speechProvider) string {
	switch provider {
	case seedProvider:
		return "火山引擎"
	case qwenProvider, funASRProvider:
		return "阿里云百炼"
	case siliconProvider:
		return "硅基流动"
	case elevenLabsProvider, deepgramProvider, openAIProvider, groqProvider, customProvider:
		return provider.name
	default:
		return provider.vendorLabel()
	}
}

func (s *shell) cloudProviderSelectionLabel(provider speechProvider) string {
	switch provider {
	case seedProvider:
		return "豆包 Seed-ASR"
	case qwenProvider:
		return "阿里云百炼 · Qwen3-ASR-Flash"
	case funASRProvider:
		return "阿里云百炼 · Fun-ASR-Flash"
	default:
		return provider.name
	}
}

func speechProviderByKey(key string) (speechProvider, bool) {
	for _, provider := range speechProviders {
		if provider.key == key {
			return provider, true
		}
	}
	return speechProvider{}, false
}

func (s *shell) cloudProviderSettings(c *ui.Context, a appearance, tool *voiceTool, provider speechProvider) {
	s.openAISpeechProviderSettings(c, a, tool, &provider)
}

func cloudProviderCardStatus(provider, current speechProvider, configured, fallback bool) string {
	if !configured {
		return "未配置"
	}
	if fallback {
		return "兜底"
	}
	return "已配置"
}

func (s *shell) cloudProviderModelStatus(provider speechProvider) string {
	selected := provider
	if key := s.cloudProviderChoices[provider.key]; key != "" {
		if choice, ok := speechProviderByKey(key); ok {
			selected = choice
		}
	}
	if selected == seedProvider {
		return "豆包 2.0"
	}
	if path, err := hostDataPath(cloudSpeechSettingsFilename); err == nil {
		if settings, err := loadCloudSpeechSettings(path); err == nil {
			if selection, err := settings.selection(filepath.Dir(path), selected); err == nil && selection.batch.Model != "" {
				return selection.batch.Model
			}
		}
	}
	return selected.model
}

type cloudProviderAction string

const (
	cloudProviderCurrent   cloudProviderAction = "current"
	cloudProviderConfigure cloudProviderAction = "configure"
	cloudProviderSelect    cloudProviderAction = "select"
)

func cloudProviderCardAction(provider, current speechProvider, configured bool) cloudProviderAction {
	if provider.vendor() == current.vendor() {
		return cloudProviderCurrent
	}
	if !configured {
		return cloudProviderConfigure
	}
	return cloudProviderSelect
}

func (s *shell) pluginSettings(c *ui.Context, a appearance) {
	if s.pluginFilter == "" {
		s.pluginFilter = pluginCategoryAll
	}
	s.loadCloudProviderStatuses()
	currentProvider := speechProvider{}
	if selected := s.selectedVoiceTool(); selected != nil && selected.active && selected.id == openAISpeechToolID {
		currentProvider = currentCloudSpeechProvider()
	}
	fallbackProvider := s.currentCloudFallbackProvider()

	ui.Column(c).FillWidth().MinWidth(0).Gap(settingsSectionGap).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(navigationHeight).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
			for _, category := range pluginCategories {
				pluginCategoryButton(c, a, category, s.pluginFilter, func() {
					s.pluginFilter = category
					c.Invalidate()
				})
			}
			if s.pluginFilter == pluginCategoryOffline {
				ui.Box(c).Grow(1).MinWidth(0)
				if appButton(c, a, "打开模型目录", !s.localASRSettingsPathAvailable()).Shrink(0).Clicked() {
					s.openLocalASRModelDirectory(c)
				}
			}
		})
		if s.pluginFilter == pluginCategoryAll || s.pluginFilter == pluginCategoryDevice {
			s.deviceCatalog(c, a)
		}
		if s.pluginFilter == pluginCategoryAll || s.pluginFilter == pluginCategoryCloud {
			cards := make([]func(), 0, 8)
			fallback, fallbackOK := speechProviderByKey(fallbackProvider)
			for _, provider := range cloudProviderCards() {
				provider := provider
				configured := s.cloudProviderStatuses[provider.key]
				isFallback := fallbackOK && provider.vendor() == fallback.vendor()
				status := cloudProviderCardStatus(provider, currentProvider, configured, isFallback)
				if configured {
					model := s.cloudProviderModelStatus(provider)
					if isFallback {
						status = "兜底 · " + model
					} else {
						status = model
					}
				}
				if s.cloudProviderStatusesBusy && !configured && status == "未配置" {
					status = "正在检查"
				}
				cards = append(cards, func() { s.cloudProviderCard(c, a, provider, currentProvider, status) })
			}
			settingsSection(c, a, "云端供应商", s.pluginFilter == pluginCategoryCloud, cards...)
		}
		if s.pluginFilter == pluginCategoryAll || s.pluginFilter == pluginCategoryOffline {
			s.localASRCatalog(c, a)
		}
		if s.pluginFilter == pluginCategoryAll || s.pluginFilter == pluginCategoryVoiceInputMethod {
			s.externalToolCatalog(c, a)
		}
		s.settingsModalError(c, a, s.toolError)
	})
}

func pluginCategoryButton(c *ui.Context, a appearance, category, selected pluginCategory, choose func()) {
	button := ui.ButtonBase(c).Key("plugin-filter/"+string(category)).Role(ui.RoleButton).
		Label(string(category)).AccessSelected(category == selected).Padding(spaceXS, spaceSM).
		MinHeight(controlHeight).Radius(controlRadius).Cursor(ui.CursorPointer)
	if category == selected {
		button.Background(a.theme.SurfacePressed)
	} else if button.Hovered() {
		button.Background(a.theme.SurfaceHover)
	}
	if button.Pressed() {
		button.Background(a.theme.SurfacePressed)
	}
	button.Children(func() {
		weight := 400
		if category == selected {
			weight = 600
		}
		ui.Text(c, string(category)).FontSize(a.fonts.caption).FontWeight(weight)
	})
	if button.Clicked() {
		choose()
	}
}

func (s *shell) currentCloudFallbackProvider() string {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return ""
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return ""
	}
	selection, ok := settings.fallbackSelection(filepath.Dir(path))
	if !ok {
		return ""
	}
	return selection.provider.key
}

func (s *shell) loadCloudProviderStatuses() {
	s.refreshCloudProviderStatuses("")
}

func (s *shell) refreshCloudProviderStatuses(only string) {
	if s.cloudProviderStatusesBusy || only == "" && s.cloudProviderStatusesLoaded {
		return
	}
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		s.cloudProviderStatuses = map[string]bool{}
		s.cloudProviderChoices = nil
		s.cloudSpeechConfiguredChoices = nil
		s.recordedCloudChoices = nil
		s.recordedCloudUnavailable = true
		s.cloudProviderStatusesLoaded = true
		return
	}
	s.cloudProviderStatusesBusy = true
	s.cloudProviderStatusSequence++
	sequence := s.cloudProviderStatusSequence
	var previous cloudProviderInventory
	if only != "" {
		previous = cloudProviderInventory{configured: slices.Clone(s.cloudSpeechConfiguredChoices), recorded: slices.Clone(s.recordedCloudChoices), unavailable: s.recordedCloudUnavailable}
		s.recordedCloudChoices = replaceRecordedChoice(s.recordedCloudChoices, only, nil)
		s.publishRecordedProviders()
	}
	go func() {
		statuses := make(map[string]bool, len(speechProviders))
		choices := make(map[string]string, len(speechProviders))
		inventory := configuredCloudSpeechProviders(path, only)
		if only != "" {
			inventory = previous.replacing(only, inventory)
		}
		configuredChoices := inventory.configured
		for _, provider := range configuredChoices {
			vendor := provider.vendor()
			statuses[vendor.key] = true
			if choices[vendor.key] == "" {
				choices[vendor.key] = provider.key
			}
		}
		mygo.RunOnMain(func() {
			if s.closing || sequence != s.cloudProviderStatusSequence {
				return
			}
			s.cloudProviderStatuses = statuses
			s.cloudProviderChoices = choices
			s.cloudSpeechConfiguredChoices = configuredChoices
			s.recordedCloudChoices = inventory.recorded
			s.recordedCloudUnavailable = inventory.unavailable
			s.cloudProviderStatusesBusy = false
			s.cloudProviderStatusesLoaded = true
			s.publishRecordedProviders()
			s.invalidateDeviceView()
		})
	}()
}

func (previous cloudProviderInventory) replacing(key string, fresh cloudProviderInventory) cloudProviderInventory {
	// Only previously listed services can be chosen. Keep every other
	// destination in place, including providers sharing a vendor.
	if len(fresh.configured) == 0 {
		previous.configured = slices.DeleteFunc(previous.configured, func(p speechProvider) bool { return p.key == key })
	}
	previous.recorded = replaceRecordedChoice(previous.recorded, key, fresh.recorded)
	previous.unavailable = previous.unavailable || fresh.unavailable
	return previous
}

func configuredCloudSpeechProviders(path, only string) cloudProviderInventory {
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return cloudProviderInventory{unavailable: true}
	}
	var seedStore, batchStore secretstore.Store
	var seedErr, batchErr error
	if only == "" || only == seedProvider.key {
		seedStore, seedErr = volcASRSecretStore()
	}
	if only != seedProvider.key {
		batchStore, batchErr = openAISpeechSecretStore()
	}
	inventory := cloudInventoryFor(filepath.Dir(path), settings, batchStore, seedStore, only)
	inventory.unavailable = inventory.unavailable || seedErr != nil || batchErr != nil
	return inventory
}

func configuredCloudSpeechProvidersUsingStores(path string, seedStore, batchStore secretstore.Store) []speechProvider {
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return nil
	}
	return settings.configuredFallbackProviders(filepath.Dir(path), batchStore, seedStore)
}

func (s *shell) selectCloudSpeechProvider(provider speechProvider) error {
	tool := s.cloudSpeechTool()
	if tool == nil || s.toolLoadFailed || s.speechConfigurationBusy() {
		return os.ErrInvalid
	}
	if !tool.active {
		if err := s.setVoiceToolEnabled(tool, true); err != nil {
			return err
		}
	}
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return err
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return err
	}
	settings.Provider = provider.key
	if err := settings.save(path); err != nil {
		return err
	}
	tool.setCloudSpeechProvider(provider)
	if err := s.selectVoiceTool(tool); err != nil {
		return err
	}
	s.cloudProviderStatusesLoaded = false
	s.refreshVoiceTool(tool)
	s.toolError = ""
	return nil
}

func (s *shell) localASRCatalog(c *ui.Context, a appearance) {
	tool := s.voiceToolByID(localASRToolID)
	cards := make([]func(), 0)
	models := []voicetools.ModelChoice(nil)
	if tool != nil {
		models = slices.Clone(tool.snapshot.Models)
		if !tool.active && !tool.busy && tool.sequence == 0 && s.window != nil && !s.window.IsDestroyed() {
			s.inspectOfflineModels()
		}
	}
	if tool == nil || len(models) == 0 {
		for _, recommendation := range localasr.RecommendedModels() {
			models = append(models, voicetools.ModelChoice{ID: recommendation.ID, Name: recommendation.Name})
		}
	}
	sortLocalASRModels(models)
	for _, model := range models {
		model := model
		cards = append(cards, func() { s.localASRModelCard(c, a, tool, model) })
	}
	if len(cards) == 0 {
		cards = append(cards, func() {
			ui.Text(c, "尚未发现本机识别模型").FontSize(a.fonts.body).FontWeight(600)
			ui.Text(c, "模型目录准备后会显示推荐模型与本地导入模型。").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
		})
	}
	cards = append([]func(){func() { s.appleSpeechCard(c, a) }}, cards...)
	settingsSectionContent(c, a, "本机识别", s.pluginFilter == pluginCategoryOffline, func() {
		settingsColumns(c, cards...).Role(ui.RoleGroup).Label("本机识别列表")
	})
}

func sortLocalASRModels(models []voicetools.ModelChoice) {
	slices.SortStableFunc(models, func(left, right voicetools.ModelChoice) int {
		return strings.Compare(strings.ToLower(left.Name), strings.ToLower(right.Name))
	})
}

func localASRModelStatus(model voicetools.ModelChoice) string {
	if recommendation, ok := localasr.RecommendedModel(model.ID); ok {
		switch {
		case model.Ready && model.Imported:
			return "本地导入"
		case model.Ready:
			return "已就绪 · " + recommendation.Size
		case model.NeedsManifest:
			return "需配置清单 · " + recommendation.Size
		default:
			return "未安装 · " + recommendation.Size
		}
	}
	if model.Ready {
		return "本地导入"
	}
	if model.NeedsManifest {
		return "需配置清单"
	}
	if model.Imported {
		return "需检查清单"
	}
	return "未安装"
}

func (s *shell) selectLocalASRModelFromCatalog(tool *voiceTool, model voicetools.ModelChoice) error {
	if s == nil || tool == nil || tool.id != localASRToolID || s.toolLoadFailed || s.speechConfigurationBusy() || tool.busy {
		return errors.New("local ASR model selection is unavailable")
	}
	if _, recommended := localasr.RecommendedModel(model.ID); !recommended && !model.Imported {
		return errors.New("local ASR model is outside the catalog")
	}
	if !tool.active {
		root, err := localASRSettingsRoot(tool)
		if err != nil {
			return err
		}
		if model.Imported {
			if _, _, ok := readImportedLocalASRManifest(filepath.Join(root, model.ID, "plugin.json"), model.ID); !ok {
				return errors.New("local ASR model manifest is no longer available")
			}
		}
		if err := saveSpeechSettingsFile(filepath.Join(root, "selected"), []byte(model.ID)); err != nil {
			return err
		}
		if err := s.setVoiceToolEnabled(tool, true); err != nil {
			return err
		}
		return s.selectVoiceTool(tool)
	}
	if !slices.ContainsFunc(tool.snapshot.Models, func(choice voicetools.ModelChoice) bool { return choice.ID == model.ID }) {
		return errors.New("local ASR model is outside the catalog")
	}
	if err := s.selectVoiceTool(tool); err != nil {
		return err
	}
	return s.setLocalASRModel(tool, model.ID)
}

func localASRSettingsRoot(tool *voiceTool) (string, error) {
	if tool != nil && filepath.IsAbs(tool.snapshot.SettingsPath) {
		return tool.snapshot.SettingsPath, nil
	}
	if root := os.Getenv("MIMAC_LOCAL_ASR_DIR"); root != "" {
		return root, nil
	}
	return hostDataPath("asr-plugins")
}

// Remember only a user-initiated read. A late discovery must not replace a
// newer choice, and a missing app must leave the previous target intact.
type pendingCatalogUse struct {
	tool     *voiceTool
	sequence uint64
	previous string
}

func (s *shell) finishCatalogUse(tool *voiceTool, sequence uint64) {
	pending := s.pendingCatalogUse
	if pending == nil || pending.tool != tool || sequence < pending.sequence {
		return
	}
	s.pendingCatalogUse = nil
	if s.closing || !tool.active || sequence != pending.sequence || tool.sequence != sequence || s.currentVoiceTool != pending.previous || tool.snapshot.State != voicetools.Ready || s.speechConfigurationBusy() {
		return
	}
	s.useCatalogVoice(tool)
}

func (s *shell) selectOrEnableVoiceTool(tool *voiceTool) {
	if tool == nil || s.toolLoadFailed || s.speechConfigurationBusy() {
		return
	}
	if !tool.active {
		if err := s.setVoiceToolEnabled(tool, true); err != nil {
			s.toolError = "无法启用语音工具"
			return
		}
	}
	if tool.busy {
		s.pendingCatalogUse = &pendingCatalogUse{tool: tool, sequence: tool.sequence, previous: s.currentVoiceTool}
		return
	}
	if tool.snapshot.State == voicetools.Ready {
		s.useCatalogVoice(tool)
	}
}

func (s *shell) useCatalogVoice(tool *voiceTool) {
	if err := s.selectVoiceTool(tool); err != nil && s.toolError == "" {
		s.toolError = "无法切换语音引擎"
	}
}

func isExternalVoiceTool(tool *voiceTool) bool {
	if tool == nil || tool.id == appleSpeechToolID || tool.id == openAISpeechToolID || tool.id == localASRToolID {
		return false
	}
	return voiceToolSettingsKind(tool) == voiceInputMethod || voiceToolSettingsKind(tool) == voiceApplication
}

func (s *shell) externalToolDetails(c *ui.Context, a appearance, tool *voiceTool) {
	if tool == nil {
		s.settingsModalError(c, a, "语音输入法不可用")
		return
	}
	if tool.id == hexStreamToolID {
		ui.Text(c, "识别模型由 Hex 管理。").FontSize(a.fonts.body).TextColor(a.theme.TextMuted)
	}
	if tool.voicePromptSuppressor != nil && s.currentVoiceTool == tool.id {
		ui.Row(c).FillWidth().MinWidth(0).Gap(spaceSM).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "输入法增强设置请在通用中选择").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Grow(1).MinWidth(0)
			if appButton(c, a, "打开通用", false).Clicked() {
				s.closeSettingsModal()
				s.focusWorkspacePage(pageGeneral)
			}
		})
	}
	if !tool.active && tool.locateApplication != nil {
		if appButton(c, a, "重新检查安装状态", false).Clicked() {
			if icon := s.voiceToolIcons[tool.id]; icon != nil && icon.cancel != nil {
				icon.cancel()
			}
			delete(s.voiceToolIcons, tool.id)
			c.Invalidate()
		}
	}
	if !tool.active || tool.busy {
		ui.Text(c, "选择“使用”后读取快捷键。").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		return
	}
	if len(tool.snapshot.Actions) == 0 {
		ui.Text(c, "未发现可显示的快捷键").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
	} else {
		rows := make([]func(), 0, len(tool.snapshot.Actions))
		for _, action := range tool.snapshot.Actions {
			action := action
			rows = append(rows, func() {
				settingsValueRow(c, &a.theme, a.fonts.body, action.Name, toolActionLabel(action))
			})
		}
		settingsListGroup(c, a, rows...)
	}
	if appButton(c, a, "重新读取", tool.busy).Clicked() && !tool.busy {
		s.refreshVoiceTool(tool)
	}
}

func externalToolDetailNeedsDividerBefore(index int) bool { return index > 0 }

func toolActionLabel(action voicetools.Action) string {
	if action.Disabled {
		return "已关闭快捷键"
	}
	if len(action.Candidates) == 0 {
		return "未设置快捷键"
	}
	values := make([]string, 0, min(4, len(action.Candidates)))
	for _, candidate := range action.Candidates[:min(4, len(action.Candidates))] {
		if candidate.Shortcut == "" {
			values = append(values, "暂不支持此快捷键")
			continue
		}
		label := shortcutLabel(candidate.Shortcut)
		if !candidate.Supported {
			label += "（待验证）"
		}
		values = append(values, label)
	}
	return strings.Join(values, "\n")
}
