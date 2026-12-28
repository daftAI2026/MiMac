// [INPUT] Plugin catalog state, cloud credential readiness and discovered offline models.
// [OUTPUT] Coalesced provider inventory and concrete ready-model selection choices.
// [POS] Plugin catalog and mapping target discovery. Update CLAUDE.md with this contract.
package main

import (
	"errors"
	"maps"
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
	pluginCategoryLanguage         pluginCategory = "语言模型"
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

// The card action and subtitle must resolve the same concrete model when
// several protocols share one vendor. Prefer the selected family when ready.
func (s *shell) cloudCardProvider(vendor speechProvider) speechProvider {
	if vendor != qwenProvider {
		return vendor
	}
	current := s.currentCloudProvider()
	if current.vendor() == vendor && slices.Contains(s.cloudSpeechConfiguredChoices, current) {
		return current
	}
	for _, provider := range s.cloudSpeechConfiguredChoices {
		if provider.vendor() == vendor {
			return provider
		}
	}
	// Preserve the current family when editing a card with missing credentials.
	if current.vendor() == vendor {
		return current
	}
	return vendor
}

type cloudProviderAction string

const (
	cloudProviderCurrent   cloudProviderAction = "current"
	cloudProviderConfigure cloudProviderAction = "configure"
	cloudProviderSelect    cloudProviderAction = "select"
)

func cloudProviderCardAction(provider, current speechProvider, configured bool) cloudProviderAction {
	if provider == current {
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
	ui.Column(c).FillWidth().MinWidth(0).Gap(settingsSectionGap).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(navigationHeight).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
			filter := func(category pluginCategory) {
				pluginCategoryButton(c, a, category, s.pluginFilter, func() {
					s.pluginFilter = category
					c.Invalidate()
				})
			}
			for _, category := range pluginCategories {
				filter(category)
			}
			if s.languageModels != nil {
				filter(pluginCategoryLanguage)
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
			s.loadCloudProviderStatuses()
			currentProvider := speechProvider{}
			if selected := s.selectedVoiceTool(); selected != nil && selected.active && selected.id == openAISpeechToolID {
				currentProvider = s.currentCloudProvider()
			}
			fallbackProvider := s.cloudSpeechDisplay().fallback
			cards := make([]func(), 0, 8)
			for _, vendor := range cloudProviderCards() {
				provider := s.cloudCardProvider(vendor)
				configured := s.cloudProviderStatuses[vendor.key]
				isFallback := configured && fallbackProvider == provider.key
				status := cloudProviderCardStatus(provider, currentProvider, configured, isFallback)
				if model := s.cloudModelLabels(provider).full; configured && model != "" {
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
		if s.languageModels != nil && (s.pluginFilter == pluginCategoryAll || s.pluginFilter == pluginCategoryLanguage) {
			cards := make([]func(), 0, len(languageProviders))
			for _, p := range languageProviders {
				cards = append(cards, func() { s.languagePluginCard(c, a, p) })
			}
			settingsSection(c, a, string(pluginCategoryLanguage), s.pluginFilter == pluginCategoryLanguage, cards...)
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

func (s *shell) loadCloudProviderStatuses() {
	s.refreshCloudProviderStatuses("")
}

func (s *shell) invalidateCloudInventory() {
	s.cloudProviderStatusSequence++
	s.cloudProviderStatusesLoaded = false
	s.cloudProviderStatusesBusy = false
	s.cloudProviderRefreshPending = false
}

// A redraw can reuse a running scan. An explicit credential refresh makes
// its baseline stale, so coalesce all such changes into one full rescan.
func (s *shell) beginCloudInventory(only string) (string, bool) {
	if s.closing {
		return "", false
	}
	if s.cloudProviderStatusesBusy {
		if only != "" {
			s.cloudProviderRefreshPending = true
		}
		return "", false
	}
	if !s.cloudProviderStatusesLoaded {
		only = ""
	} else if only == "" {
		return "", false
	}
	s.cloudProviderStatusesBusy = true
	s.cloudProviderStatusSequence++
	return only, true
}

func (s *shell) finishCloudInventory(sequence uint64) (publish, reload bool) {
	if s.closing || !s.cloudProviderStatusesBusy || sequence != s.cloudProviderStatusSequence {
		return false, false
	}
	if s.cloudProviderRefreshPending {
		s.invalidateCloudInventory()
		return false, true
	}
	s.cloudProviderStatusesBusy = false
	s.cloudProviderStatusesLoaded = true
	return true, false
}

func (s *shell) refreshCloudProviderStatuses(only string) {
	if s.closing {
		return
	}
	if only != "" {
		if d := s.openAISpeechDraft; d != nil && d.editing.provider.key == only {
			d.credentialGen++
			d.resetProbe()
		}
	}
	requested := only
	only, start := s.beginCloudInventory(only)
	var previous cloudProviderInventory
	if start && only != "" {
		previous = cloudProviderInventory{
			configured: slices.Clone(s.cloudSpeechConfiguredChoices), recorded: slices.Clone(s.recordedCloudChoices),
			unavailable: s.recordedCloudUnavailable, labels: maps.Clone(s.cloudProviderLabels),
		}
	}
	if requested != "" {
		s.recordedCloudChoices = replaceRecordedChoice(s.recordedCloudChoices, requested, nil)
		s.publishRecordedProviders()
	}
	if !start {
		return
	}
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		s.cloudProviderStatuses = map[string]bool{}
		s.cloudProviderLabels = nil
		s.cloudDisplay = nil
		s.cloudSpeechConfiguredChoices = nil
		s.recordedCloudChoices = nil
		s.recordedCloudUnavailable = true
		s.cloudProviderStatusesBusy = false
		s.cloudProviderStatusesLoaded = true
		return
	}
	sequence := s.cloudProviderStatusSequence
	go func() {
		statuses := make(map[string]bool, len(speechProviders))
		inventory := configuredCloudSpeechProviders(path, only)
		if only != "" {
			inventory = previous.replacing(only, inventory)
		}
		configuredChoices := inventory.configured
		for _, provider := range configuredChoices {
			statuses[provider.vendor().key] = true
		}
		mygo.RunOnMain(func() {
			publish, reload := s.finishCloudInventory(sequence)
			if reload {
				s.loadCloudProviderStatuses()
			}
			if !publish {
				return
			}
			s.cloudProviderStatuses = statuses
			if d := s.cloudDisplay; d != nil {
				// A missing credential removes a menu item, not the saved model.
				if label, ok := inventory.labels[d.provider.key]; only == d.provider.key || (ok && label != d.labels) {
					s.cloudDisplay = nil
				}
			}
			s.cloudProviderLabels = inventory.labels
			s.cloudSpeechConfiguredChoices = configuredChoices
			s.recordedCloudChoices = inventory.recorded
			s.recordedCloudUnavailable = inventory.unavailable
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
	if labels, ok := fresh.labels[key]; ok {
		if previous.labels == nil {
			previous.labels = make(map[string]speechModelLabels)
		}
		previous.labels[key] = labels
	} else {
		delete(previous.labels, key)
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
	s.cloudDisplay = nil
	tool.setCloudSpeechProvider(provider)
	if err := s.selectVoiceTool(tool); err != nil {
		return err
	}
	s.invalidateCloudInventory()
	s.refreshVoiceTool(tool)
	s.toolError = ""
	return nil
}

// Called once off the UI thread. The result only invalidates presentation.
func (s *shell) readCatalogMemory(read func() (uint64, error), post func(func())) {
	bytes, err := read()
	if err != nil || bytes == 0 {
		return
	}
	post(func() {
		if !s.closing {
			s.modelMemoryBytes = bytes
			s.invalidateSettingsModal()
			s.invalidateOnboardingWindow()
		}
	})
}

func catalogMemoryHint(model voicetools.ModelChoice, bytes uint64) string {
	if bytes == 0 || model.Imported {
		return ""
	}
	const threshold = 16 << 30
	switch model.ID {
	case setupLargeModel:
		if bytes < threshold {
			return "建议使用 16 GB 及以上内存"
		}
		return "内存占用较高"
	case setupSmallModel:
		if bytes < threshold {
			return "推荐轻量版"
		}
		return "内存占用较低"
	case "sherpa-paraformer-zh":
		if bytes < threshold {
			return "轻量备选"
		}
	}
	return ""
}

// Immutable names and IDs for the first frame, before discovery completes.
var initialLocalModels = func() []voicetools.ModelChoice {
	models := make([]voicetools.ModelChoice, 0, localasr.CatalogModelCount())
	for _, r := range localasr.RecommendedModels() {
		models = append(models, voicetools.ModelChoice{ID: r.ID, Name: r.Name})
	}
	sortLocalASRModels(models)
	return models
}()

func (s *shell) localASRCatalog(c *ui.Context, a appearance) {
	tool := s.voiceToolByID(localASRToolID)
	models := initialLocalModels
	if tool != nil {
		if len(tool.snapshot.Models) > 0 {
			models = tool.snapshot.Models
		}
		if !tool.active && !tool.busy && tool.sequence == 0 && s.window != nil && !s.window.IsDestroyed() {
			s.inspectOfflineModels()
		}
	}
	cards := make([]func(), 1, 1+len(models))
	cards[0] = func() { s.appleSpeechCard(c, a) }
	for _, model := range models {
		cards = append(cards, func() { s.localASRModelCard(c, a, tool, model) })
	}
	if len(models) == 0 {
		cards = append(cards, func() {
			ui.Text(c, "尚未发现本机识别模型").FontSize(a.fonts.body).FontWeight(600)
			ui.Text(c, "模型目录准备后会显示推荐模型与本地导入模型。").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
		})
	}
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
