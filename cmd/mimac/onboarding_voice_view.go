// [INPUT] Installed input methods, model catalog, memory hints, pending jobs and configured providers.
// [OUTPUT] Fixed-stage tool cards with shared pill actions and keyboard-accessible detail.
// [POS] First-use presentation. Selection belongs to the existing plugin catalog.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

const (
	setupVoicePanelHeight = onboardingStageHeight - navigationHeight
	setupVoiceMore        = "more"
	setupVoiceInputs      = "inputs"
	setupVoiceCloud       = openAISpeechToolID
	setupModelPrefix      = "model/"
	setupSmallModel       = "qwen3-asr-0-6b"
	setupLargeModel       = "qwen3-asr-1-7b"
)

// The panel key controls only what is shown. Returning to the list never
// commits or undoes a tool selection.
func (s *shell) showOnboardingVoicePanel(key string) {
	s.onboarding.voice.panel = key
	s.onboarding.errorText = ""
	s.invalidateOnboardingWindow()
}

func (s *shell) onboardingInputMethods() []*voiceTool {
	var installed []*voiceTool
	for _, id := range []string{"voice-wetype", "voice-doubao"} {
		t := s.voiceToolByID(id)
		if t == nil || !t.releaseReady {
			continue
		}
		state := s.onboarding.toolLocations[id]
		if t.active && t.snapshot.State != "" {
			state = t.snapshot.State
		}
		if state == voicetools.Ready || state == voicetools.ConfigMissing || t.active && t.snapshot.AppPath != "" && state != voicetools.NotFound {
			installed = append(installed, t)
		}
	}
	return installed
}

func (s *shell) onboardingVoiceContent(c *ui.Context, a appearance) {
	if s.toolLoadFailed {
		ui.Column(c).FillWidth().AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			ui.Text(c, "无法读取工具设置，请在插件中重试").FontSize(onboardingBodySize).TextColor(a.theme.Danger).Role(ui.RoleStatus)
			s.onboardingPluginSettingsButton(c, a)
		})
		return
	}
	key := s.onboarding.voice.panel
	if intent := s.onboarding.voice.intent; intent != nil {
		key = setupModelPrefix + intent.modelID
	}
	var inputs []*voiceTool
	if key == "" {
		inputs = s.onboardingInputMethods()
	}
	panel := ui.Column(c).Key("voice-panel/" + key).FillWidth().Height(setupVoicePanelHeight).MinWidth(0).Shrink(0)
	if !c.Preferences().ReduceMotion {
		panel.Transition(ui.ElementTransition{Duration: 145 * time.Millisecond, Enter: &ui.Motion{}, Exit: &ui.Motion{}})
	}
	panel.Children(func() {
		switch key {
		case "":
			s.onboardingVoiceList(c, a, inputs)
		case setupVoiceMore:
			s.onboardingVoiceDirectory(c, a)
		case setupVoiceCloud:
			s.onboardingVoiceProviders(c, a)
		case setupVoiceInputs:
			s.onboardingInputChoices(c, a)
		default:
			if id, ok := strings.CutPrefix(key, setupModelPrefix); ok {
				s.onboardingModelCard(c, a, s.onboardingModel(id), true)
			} else if t := s.voiceToolByID(key); t != nil {
				s.onboardingToolCard(c, a, t, true)
			}
		}
	})
	ui.Row(c).FillWidth().Height(navigationHeight).AlignItems(ui.Center).Justify(ui.Center).Gap(spaceMD).Children(func() {
		if s.onboardingVoiceStepBusy() {
			return
		}
		link := func(title, key string) {
			if ui.ButtonBase(c).Key(title).Label(title).Padding(spaceXS, spaceSM).Cursor(ui.CursorPointer).Children(func() {
				ui.Text(c, title).MaxWidth(325).SingleLine().FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
			}).Clicked() {
				s.showOnboardingVoicePanel(key)
				c.Invalidate()
			}
		}
		if key != "" {
			link("更换其他工具", "")
		} else if title, panel := s.onboardingOtherChoice(len(inputs) > 0); panel != "" {
			link(title, panel)
		} else if title != "" {
			ui.Text(c, title).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
		}
		if key != setupVoiceMore {
			link("更多语音工具…", setupVoiceMore)
		}
	})
}

// An off-list selection stays reachable without a fourth card. Read the
// existing inventory only. The list never starts a new folder scan.
func (s *shell) onboardingOtherChoice(hasInputs bool) (string, string) {
	visible := func(id string) bool { return id == setupSmallModel || !hasInputs && id == setupLargeModel }
	if t := s.selectedVoiceTool(); s.onboardingToolSelected(t) {
		switch t.id {
		case localASRToolID:
			if id := t.snapshot.ModelID; id != "" && !visible(id) {
				return "已选用 " + s.voiceToolSummary(t), setupModelPrefix + id
			}
		case appleSpeechToolID, hexStreamToolID:
			return "已选用 " + t.name, t.id
		}
	}
	available := 0
	for _, model := range s.onboardingModels() {
		if model.Ready && !visible(model.ID) {
			available++
		}
	}
	if available > 0 {
		return fmt.Sprintf("另有 %d 款本机模型可用", available), ""
	}
	return "", ""
}

func (s *shell) onboardingVoiceList(c *ui.Context, a appearance, inputs []*voiceTool) {
	ui.Column(c).Fill().Gap(8).Children(func() {
		switch len(inputs) {
		case 0:
			s.onboardingModelCard(c, a, s.onboardingModel(setupSmallModel), false)
			s.onboardingModelCard(c, a, s.onboardingModel(setupLargeModel), false)
		case 1:
			s.onboardingToolCard(c, a, inputs[0], false)
		default:
			label := "微信输入法、豆包输入法 · 由输入法听写"
			for _, t := range inputs {
				if s.onboardingToolSelected(t) {
					label = "已选用 " + t.name
					if s.onboardingKeyboardConflict(t) {
						label = "需要更换触发键"
					}
				}
			}
			s.onboardingVoiceCard(c, a, false, func() {
				s.pluginArtwork(c, a, "keyboard-i2.svg", "keyboard", true, nil)
				onboardingVoiceTitle(c, a, "已安装的输入法", label)
				onboardingAction(c, a, "选择…", "选择已安装的输入法", false, func() { s.showOnboardingVoicePanel(setupVoiceInputs) })
			})
		}
		if len(inputs) > 0 {
			s.onboardingModelCard(c, a, s.onboardingModel(setupSmallModel), false)
		}
		s.onboardingCloudCard(c, a)
	})
}

func (s *shell) onboardingVoiceCard(c *ui.Context, a appearance, expanded bool, content func()) {
	onboardingGroup(c, a, func() {
		if expanded {
			ui.Column(c).FillWidth().Height(setupVoicePanelHeight).Padding(spaceMD).
				Gap(spaceSM).AlignItems(ui.Center).Justify(ui.Center).Children(content)
		} else {
			// Reserve the directory heading and its gap before dividing the
			// viewport into three rows. The navigation strip stays outside it.
			available := setupVoicePanelHeight - 2*spaceSM
			if s.onboarding.voice.panel == setupVoiceMore {
				available -= onboardingLineHeight + spaceSM
			}
			ui.Row(c).FillWidth().Height(available/3).MinWidth(0).Padding(0, spaceSM).AlignItems(ui.Center).Gap(spaceMD).Children(content)
		}
	})
}
func onboardingVoiceTitle(c *ui.Context, a appearance, title, hint string) {
	ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(spaceXS).Children(func() {
		ui.Text(c, title).SingleLine().FontSize(onboardingBodySize).FontWeight(600)
		ui.Text(c, hint).SingleLine().FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
	})
}

func (s *shell) onboardingVoiceDirectory(c *ui.Context, a appearance) {
	ui.Scroll(c).Key("onboarding-directory").Fill().MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Padding(0, spaceXS).Children(func() {
			heading := func(name string) {
				ui.Text(c, name).Height(onboardingLineHeight).FontSize(onboardingCaptionSize).FontWeight(600).TextColor(a.theme.TextMuted).Role(ui.RoleHeading).Level(2)
			}
			heading("本机识别")
			if t := s.voiceToolByID(appleSpeechToolID); t != nil && t.releaseReady {
				s.onboardingToolCard(c, a, t, false)
			}
			for _, model := range s.onboardingModels() {
				s.onboardingModelCard(c, a, model, false)
			}
			heading("输入法与其他工具")
			for _, id := range []string{"voice-wetype", "voice-doubao", hexStreamToolID} {
				if t := s.voiceToolByID(id); t != nil && t.releaseReady {
					s.onboardingToolCard(c, a, t, false)
				}
			}
			heading("云端语音服务")
			s.onboardingCloudCard(c, a)
		})
	})
}

func (s *shell) onboardingModels() []voicetools.ModelChoice {
	if t := s.voiceToolByID(localASRToolID); t != nil && len(t.snapshot.Models) > 0 {
		return t.snapshot.Models
	}
	return initialLocalModels
}

func (s *shell) onboardingModel(id string) voicetools.ModelChoice {
	for _, m := range s.onboardingModels() {
		if m.ID == id {
			return m
		}
	}
	for _, m := range initialLocalModels {
		if m.ID == id {
			return m
		}
	}
	return voicetools.ModelChoice{ID: id, Name: id}
}

func onboardingModelHint(m voicetools.ModelChoice, expanded bool) string {
	if expanded && m.Ready {
		if m.ID == setupSmallModel || m.ID == setupLargeModel {
			return "本机离线 · 普通话、粤语和英语 · 语音不会上传"
		}
		return "本机离线 · 语音不会上传"
	}
	if m.Ready {
		return "已在本机 · 无需下载"
	}
	if m.Imported {
		return "本机导入 · 请检查模型配置"
	}
	r, ok := localasr.RecommendedModel(m.ID)
	if !ok {
		return "本机离线"
	}
	var use string
	switch m.ID {
	case setupSmallModel:
		use = "轻量均衡"
	case setupLargeModel:
		use = "更高精度"
	default:
		return r.Use + " · 本机离线 · " + r.Size
	}
	return use + " · 本机离线 · GGUF · " + r.Size
}

func (s *shell) onboardingModelCard(c *ui.Context, a appearance, m voicetools.ModelChoice, expanded bool) {
	t := s.voiceToolByID(localASRToolID)
	panel := setupModelPrefix + m.ID
	state := &s.onboarding.voice
	job := s.modelTransfers[m.ID]
	selected := s.onboardingToolSelected(t) && t.snapshot.ModelID == m.ID && m.Ready
	hint := t.offlineSummary(m, onboardingModelHint(m, expanded))
	if memory := catalogMemoryHint(m, s.modelMemoryBytes); memory != "" && job == nil {
		hint += "  " + memory
	}
	if job != nil && !job.failed && !expanded {
		hint = job.status()
	}
	s.onboardingVoiceCard(c, a, expanded, func() {
		if asset := localASRModelArtworkAsset(m); asset != "" {
			s.pluginArtwork(c, a, asset, "app", asset == "openai.svg", nil)
		} else if !expanded {
			ui.Box(c).Size(settingsIconSize, settingsIconSize).Shrink(0).PassThrough()
		}
		if expanded {
			ui.Text(c, m.Name).FontSize(18).FontWeight(600).SingleLine()
			if intent := state.intent; intent != nil && intent.modelID == m.ID {
				s.onboardingModelProgress(c, a, intent)
				return
			}
			if r, ok := localasr.RecommendedModel(m.ID); ok && m.ID != setupSmallModel && m.ID != setupLargeModel {
				ui.Text(c, r.Languages).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).SingleLine()
			}
			ui.Text(c, hint).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		} else {
			onboardingVoiceTitle(c, a, m.Name, hint)
		}
		busy := s.toolLoadFailed || t == nil || t.busy || s.speechConfigurationBusy()
		switch {
		case job != nil && !job.failed:
			status := job.status()
			onboardingPill(c, a, status, status, true)
		case selected:
			s.successBadge(c, a, "已选用")
		case m.Ready:
			onboardingAction(c, a, "使用", "使用"+m.Name, busy, func() { s.showOnboardingVoicePanel(panel); s.selectOnboardingLocalModel(m.ID) })
		case m.Imported || !localasr.DownloadSupported(m.ID):
			onboardingAction(c, a, "配置…", "配置"+m.Name, busy, func() { s.showOnboardingVoicePanel(panel); s.beginSettingsModal("offline/"+m.ID, true, "") })
		default:
			action := "下载"
			if m.NeedsManifest {
				action = "校验文件"
			}
			if job != nil && job.failed {
				action = "重试"
			}
			onboardingAction(c, a, action, action+m.Name, busy, func() { s.showOnboardingVoicePanel(panel); s.startOnboardingModelDownload(m.ID) })
		}
	})
}

func (s *shell) onboardingModelProgress(c *ui.Context, a appearance, intent *onboardingVoiceIntent) {
	text := "正在选用模型"
	value := float64(1)
	job := intent.transfer
	if intent.phase == onboardingVoiceChecking {
		text = "100% · 正在完成安装"
	}
	if intent.phase == onboardingVoiceDownloading && job != nil {
		text = job.status()
		value = float64(job.percent) / 100
		if !job.cancelling && job.percent >= 100 {
			text = "100% · 正在完成安装"
		} else if !job.cancelling && job.totalBytes > 0 {
			text = fmt.Sprintf("%.1f / %.1f MB · %d%%", float64(job.downloadedBytes)/1e6, float64(job.totalBytes)/1e6, max(0, job.percent))
		}
	}
	ui.Progress(c, value).FillWidth().TextColor(a.theme.Text).Label("模型下载进度")
	ui.Text(c, text).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
	if intent.phase == onboardingVoiceDownloading && job != nil {
		ui.Text(c, "校验通过后自动选用此模型").FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
		onboardingAction(c, a, "取消", "取消下载", job.cancelling, func() {
			s.cancelOnboardingModelDownload(intent.modelID)
			s.showOnboardingVoicePanel("")
		})
	}
}

func (s *shell) onboardingToolSelected(t *voiceTool) bool {
	return t != nil && t.active && !t.busy && s.currentVoiceTool == t.id && t.snapshot.State == voicetools.Ready
}

func (s *shell) onboardingInputChoices(c *ui.Context, a appearance) {
	s.onboardingVoiceCard(c, a, true, func() {
		ui.Text(c, "已安装的输入法").FontSize(onboardingBodySize).FontWeight(600)
		for _, t := range s.onboardingInputMethods() {
			s.onboardingToolCard(c, a, t, false)
		}
	})
}

func (s *shell) onboardingToolCard(c *ui.Context, a appearance, t *voiceTool, expanded bool) {
	status, canSelect, installed := s.onboardingVoiceToolStatus(t)
	if !t.active && installed == voicetools.Ready && t.kind == voiceInputMethod {
		status = "由输入法听写，无需下载模型"
	}
	if !t.active && t.id == appleSpeechToolID {
		status = "使用系统语言模型"
	}
	if t.busy {
		status = "正在检查…"
	}
	selected := s.onboardingToolSelected(t)
	conflict := s.onboardingKeyboardConflict(t)
	if conflict {
		status = "需要更换触发键"
	}
	s.onboardingVoiceCard(c, a, expanded, func() {
		s.voiceToolArtwork(c, a, t)
		if expanded {
			ui.Text(c, t.name).FontSize(18).FontWeight(600)
			ui.Text(c, status).FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			if conflict {
				s.onboardingConflictPicker(c, a, t)
				return
			}
		} else {
			onboardingVoiceTitle(c, a, t.name, status)
		}
		focus := func() { s.showOnboardingVoicePanel(t.id) }
		busy := s.toolLoadFailed || s.speechConfigurationBusy()
		switch {
		case t.busy && t.preparingAssets:
			onboardingAction(c, a, "取消", "取消准备"+t.name, t.cancelRequested, func() { t.requestCancel(); s.invalidateOnboardingWindow() })
		case t.busy:
			onboardingPill(c, a, "检查中", "检查中", true)
		case conflict:
			onboardingAction(c, a, "更换触发键", "更换触发键", false, focus)
		case selected:
			s.successBadge(c, a, "已选用")
		case s.onboardingVoiceToolNeedsRetry(t):
			onboardingAction(c, a, "重试", "重试"+t.name, busy, func() {
				focus()
				if t.active {
					s.refreshVoiceTool(t)
				} else {
					s.refreshOnboardingVoiceLocations()
				}
			})
		case installed == voicetools.NotFound && t.installURL != "":
			onboardingAction(c, a, "下载安装…", "下载安装"+t.name, false, func() { focus(); s.openOnboardingVoiceDownload(t, mygo.Shell.OpenExternal) })
		case t.id == appleSpeechToolID && t.active && t.snapshot.State == voicetools.ConfigMissing && t.prepareAssets != nil:
			onboardingAction(c, a, "下载中文模型", "下载中文模型", busy, func() { focus(); s.refreshVoiceToolAssetsUsing(t, t.prepareAssets) })
		case s.onboardingVoiceToolNeedsSettings(t):
			if expanded {
				ui.Text(c, "请在工具中完成设置，然后重新检查").FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
				ui.Row(c).Gap(spaceSM).Children(func() {
					s.onboardingPluginSettingsButton(c, a)
					onboardingAction(c, a, "重新检查", "重新检查"+t.name, busy, func() {
						if t.active {
							s.refreshVoiceTool(t)
						} else {
							s.refreshOnboardingVoiceLocations()
						}
					})
				})
			} else {
				onboardingAction(c, a, "查看…", "查看"+t.name, false, focus)
			}
		default:
			onboardingAction(c, a, "使用", "使用"+t.name, !canSelect || busy, func() {
				focus()
				s.toolError = ""
				s.selectOrEnableVoiceTool(t)
				if p := s.pendingCatalogUse; p != nil && p.tool == t {
					s.onboarding.voice.use = p
				}
				if s.toolError != "" {
					s.onboarding.errorText = s.toolError
				}
			})
		}
	})
}

func (s *shell) onboardingConflictPicker(c *ui.Context, a appearance, t *voiceTool) {
	ui.Row(c).AlignItems(ui.Center).Gap(spaceMD).Children(func() {
		k := s.keyboardSettings()
		ui.Text(c, "与"+t.name+"的语音快捷键重叠").FontSize(onboardingCaptionSize)
		b := settingsAccessoryButton(c, a, keyboard.Label(k.Trigger, runtime.GOOS), "更换触发键", s.mappingLoadFailed, keyboardSettingsIndicator(s, a))
		b.Menu(func(menu *ui.Menu) {
			for _, trigger := range keyboardTriggerPresets {
				if menu.Item(keyboard.Label(trigger, runtime.GOOS)).Checked(k.Trigger == trigger).Chosen() && trigger != k.Trigger {
					k.Trigger = trigger
					if err := s.saveKeyboardSettings(k); err != nil {
						s.onboarding.errorText = "无法保存触发键，请稍后重试"
					} else {
						s.onboarding.errorText = ""
					}
					s.invalidateOnboardingWindow()
				}
			}
		})
	})
}

func (s *shell) onboardingCloudCard(c *ui.Context, a appearance) {
	var configured speechProvider
	tool := s.cloudSpeechTool()
	if len(s.cloudSpeechConfiguredChoices) > 0 {
		configured = s.cloudSpeechConfiguredChoices[0]
	}
	if s.onboardingToolSelected(tool) && tool.recognitionConfig.cloud.provider.key != "" {
		configured = tool.recognitionConfig.cloud.provider
	}
	s.onboardingVoiceCard(c, a, false, func() {
		if configured.key == "" {
			if tool != nil {
				s.voiceToolArtwork(c, a, tool)
			}
			onboardingVoiceTitle(c, a, "云端语音服务", "火山引擎、阿里云百炼、OpenAI 等 · 自备密钥")
			onboardingAction(c, a, "配置…", "配置云端语音服务", false, func() { s.showOnboardingVoicePanel(setupVoiceCloud) })
		} else {
			s.onboardingProvider(c, a, configured, true)
			onboardingAction(c, a, "更多…", "其他云端语音服务", false, func() { s.showOnboardingVoicePanel(setupVoiceCloud) })
		}
	})
}

func (s *shell) onboardingVoiceProviders(c *ui.Context, a appearance) {
	s.onboardingVoiceCard(c, a, true, func() {
		title := "云端语音服务 · 自备密钥"
		if current := s.selectedVoiceTool(); current != nil && current.active {
			title = "当前使用 " + s.voiceToolSummary(current)
		}
		ui.Text(c, title).SingleLine().FontSize(onboardingCaptionSize).TextColor(a.theme.TextMuted)
		for _, vendor := range []speechProvider{seedProvider, qwenProvider, openAIProvider} {
			provider := vendor
			for _, configured := range s.cloudSpeechConfiguredChoices {
				if configured.vendor() == vendor {
					provider = configured
					break
				}
			}
			ui.Row(c).FillWidth().Height(40).AlignItems(ui.Center).Gap(spaceMD).Children(func() {
				s.onboardingProvider(c, a, provider, s.cloudProviderStatuses[vendor.key])
			})
		}
	})
}

func (s *shell) onboardingProvider(c *ui.Context, a appearance, p speechProvider, configured bool) {
	t := s.cloudSpeechTool()
	name := p.vendorLabel()
	selected := s.onboardingToolSelected(t) && t.recognitionConfig.cloud.provider == p
	s.pluginArtwork(c, a, cloudProviderArtworkAsset(p), "app", p == openAIProvider, t)
	ui.Text(c, name).SingleLine().FontSize(onboardingBodySize).FontWeight(600).Grow(1).MinWidth(0)
	busy := s.cloudProviderStatusesBusy || s.toolLoadFailed || s.speechConfigurationBusy() || s.cloudSpeechSaving || t == nil || t.busy
	if selected {
		s.successBadge(c, a, "已选用")
	} else if configured {
		onboardingAction(c, a, "使用", "使用"+name, busy, func() {
			s.showOnboardingVoicePanel(setupVoiceCloud)
			if err := s.selectCloudSpeechProvider(p); err != nil {
				s.onboarding.errorText = "无法选用云端语音服务，请检查配置"
			}
		})
	} else {
		onboardingAction(c, a, "配置…", "配置"+name, busy, func() { s.beginSettingsModal("cloud/"+p.vendor().key, true, "") })
	}
}

func onboardingAction(c *ui.Context, a appearance, title, label string, disabled bool, action func()) {
	if onboardingPill(c, a, title, label, disabled).Clicked() && !disabled {
		action()
		c.Invalidate()
	}
}
