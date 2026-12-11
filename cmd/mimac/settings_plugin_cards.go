package main

import (
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	providerart "mimac.local/mimac/Assets/Providers"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/platform/statuscolor"
	"mimac.local/mimac/internal/voicetools"
)

var providerArtworkCache = struct {
	sync.Mutex
	icons map[string]*ui.SVG
}{icons: make(map[string]*ui.SVG)}

func providerArtwork(asset string) *ui.SVG {
	if asset == "" {
		return nil
	}
	providerArtworkCache.Lock()
	defer providerArtworkCache.Unlock()
	if icon := providerArtworkCache.icons[asset]; icon != nil {
		return icon
	}
	data, err := providerart.Files.ReadFile(asset)
	if err != nil {
		return nil
	}
	icon, err := ui.ParseSVG(data)
	if err != nil {
		return nil
	}
	providerArtworkCache.icons[asset] = icon
	return icon
}

func cloudProviderArtworkAsset(provider speechProvider) string {
	switch provider.vendor() {
	case seedProvider:
		return "volcengine-color.svg"
	case qwenProvider:
		return "bailian-color.svg"
	case siliconProvider:
		return "siliconcloud-color.svg"
	case openAIProvider:
		return "openai.svg"
	case groqProvider:
		return "groq.svg"
	case elevenLabsProvider:
		return "elevenlabs.svg"
	case deepgramProvider:
		return "deepgram.svg"
	default:
		return ""
	}
}

func localASRModelArtworkAsset(model voicetools.ModelChoice) string {
	if model.Imported {
		return ""
	}
	recommendation, ok := localasr.RecommendedModel(model.ID)
	if !ok {
		return ""
	}
	switch recommendation.Family {
	case localasr.FamilyQwen:
		return "qwen-color.svg"
	case localasr.FamilyWhisper:
		return "openai.svg"
	case localasr.FamilyParakeet:
		return "nvidia-color.svg"
	case localasr.FamilyOther:
		switch recommendation.ID {
		case "sherpa-sensevoice-small", "sherpa-paraformer-zh":
			return "alibabacloud-color.svg"
		}
	}
	return ""
}

func (s *shell) pluginArtwork(c *ui.Context, a appearance, asset, fallback string, monochrome bool, tool *voiceTool) {
	slot := ui.Box(c).Width(settingsIconSize).Height(settingsIconSize).Shrink(0).AlignItems(ui.Center).Justify(ui.Center)
	slot.Children(func() {
		if icon := providerArtwork(asset); icon != nil {
			if monochrome {
				ui.Icon(c, icon).FontSize(settingsIconSize).TextColor(a.theme.Text)
			} else {
				ui.Image(c, icon).Width(settingsIconSize).Height(settingsIconSize).Fit(ui.Contain)
			}
			return
		}
		if tool != nil {
			s.voiceToolArtwork(c, a, tool)
			return
		}
		if symbol := s.systemSymbol(fallback, a.theme.Dark, settingsIconSize); symbol != nil {
			ui.Image(c, symbol).Width(settingsIconSize).Height(settingsIconSize).Fit(ui.Contain)
		}
	})
}

func (s *shell) compactPluginCard(
	c *ui.Context,
	a appearance,
	name, status, roleLabel, configLabel, configKey string,
	asset, fallback string,
	monochrome, recommended, ready, current, canUse bool,
	tool *voiceTool,
	control func(), configure, use func(),
) {
	settingsGroup(c, a, func() {
		ui.Column(c).FillWidth().MinWidth(0).Height(pluginCardHeight).MinHeight(pluginCardHeight).
			Justify(ui.Center).Gap(spaceXS).Children(func() {
			ui.Row(c).FillWidth().MinWidth(0).MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				s.pluginArtwork(c, a, asset, fallback, monochrome, tool)
				ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
					ui.Text(c, name).FontSize(a.fonts.body).FontWeight(600).MinWidth(0).Shrink(1).SingleLine()
					if ready {
						s.pluginReadyMark(c, a)
					}
					if recommended {
						ui.Text(c, "推荐").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).
							Border(lineWidth, a.theme.Border).Radius(controlRadius).Padding(0, spaceXS).Shrink(0)
					}
				})
				s.pluginConfigButton(c, a, configLabel, configKey, configure)
				control()
			})
			ui.Row(c).FillWidth().MinWidth(0).MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, status).Grow(1).MinWidth(0).Shrink(1).SingleLine().FontSize(a.fonts.caption).
					TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
				if current {
					ui.Text(c, "当前").FontSize(a.fonts.caption).FontWeight(600).TextColor(a.theme.Text).Shrink(0).Role(ui.RoleStatus)
				} else if canUse {
					button := appButton(c, a, "使用", false).Padding(controlInset, spaceSM).Shrink(0).Label("使用" + name)
					if button.Clicked() {
						use()
						c.Invalidate()
					}
				}
			})
		})
	}).Role(ui.RoleGroup).Label(roleLabel)
}

func (s *shell) pluginReadyMark(c *ui.Context, a appearance) {
	green := a.theme.Success
	var icon *ui.Bitmap
	if s.window != nil {
		if systemGreen, err := statuscolor.SystemGreen(a.theme.Dark); err == nil {
			green = systemGreen
		}
		icon = s.symbolBitmap(symbolKey{name: "checkmark.circle", dark: a.theme.Dark, size: accessoryIconSize, tint: green})
	}
	if icon != nil {
		ui.Image(c, icon).Width(accessoryIconSize).Height(accessoryIconSize).Fit(ui.Contain).Label("已就绪")
		return
	}
	ui.Text(c, "✓").FontSize(accessoryIconSize).TextColor(green).Role(ui.RoleImage).Label("已就绪")
}

func (s *shell) pluginConfigButton(c *ui.Context, a appearance, label, key string, action func()) {
	button := styleAppButton(ui.ButtonBase(c).Key("plugin-config/"+key).Role(ui.RoleButton).Label(label), a, false).
		Width(controlHeight).MinWidth(controlHeight).Height(controlHeight).MinHeight(controlHeight).
		Padding(0).Shrink(0).Justify(ui.Center).AlignItems(ui.Center)
	button.Children(func() {
		name := "gearshape"
		if strings.HasPrefix(label, "查看") {
			name = "info.circle"
		}
		var symbol *ui.Bitmap
		if s.window != nil {
			symbol = s.systemSymbol(name, a.theme.Dark, accessoryIconSize)
		} else if s.navigationSymbols != nil {
			symbol = s.navigationSymbols[symbolKey{name: name, dark: a.theme.Dark, size: accessoryIconSize}]
		}
		if symbol != nil {
			ui.Image(c, symbol).Width(accessoryIconSize).Height(accessoryIconSize).Fit(ui.Contain)
		} else {
			fallback := "⚙"
			if name == "info.circle" {
				fallback = "ⓘ"
			}
			ui.Text(c, fallback).FontSize(accessoryIconSize).TextColor(a.theme.Text)
		}
	})
	if button.Clicked() {
		action()
		c.Invalidate()
	}
}

func catalogSwitch(c *ui.Context, id, label string, enabled *bool, disabled bool, changed func(bool)) {
	if ui.Switch(c.Key("plugin-switch/"+id), enabled).Label(label).Disabled(disabled).Shrink(0).Changed() && !disabled {
		changed(*enabled)
	}
}

func (s *shell) cloudProviderCard(c *ui.Context, a appearance, provider, current speechProvider, status string) {
	name := cloudProviderDisplayName(provider)
	configured := s.cloudProviderStatuses[provider.key]
	action := cloudProviderCardAction(provider, current, configured)
	tool := s.cloudSpeechTool()
	selected := tool != nil && tool.active && action == cloudProviderCurrent
	selectProvider := func() {
		selectedProvider := provider
		if key := s.cloudProviderChoices[provider.key]; key != "" {
			if resolved, ok := speechProviderByKey(key); ok {
				selectedProvider = resolved
			}
		}
		if err := s.selectCloudSpeechProvider(selectedProvider); err != nil {
			s.toolError = "无法切换云端语音供应商"
		}
	}
	switchControl := func() {
		enabled := configured && selected
		catalogSwitch(c, "cloud/"+provider.key, "启用"+name, &enabled,
			s.cloudProviderStatusesBusy || s.toolLoadFailed || s.speechConfigurationBusy(), func(next bool) {
				if next {
					if action == cloudProviderConfigure {
						s.cloudProviderSelectAfterSave = provider.key
						s.openSettingsModal("cloud/" + provider.key)
					} else {
						selectProvider()
					}
				} else if selected && tool != nil {
					if err := s.setVoiceToolEnabled(tool, false); err != nil {
						s.toolError = "无法停用云端语音供应商"
					}
				}
			})
	}
	s.compactPluginCard(c, a, name, status, name, "配置"+name, "cloud/"+provider.key,
		cloudProviderArtworkAsset(provider), "waveform", provider == openAIProvider || provider == groqProvider ||
			provider == elevenLabsProvider || provider == deepgramProvider, false,
		configured, selected, configured && !selected && !s.toolLoadFailed && !s.speechConfigurationBusy(), nil, switchControl,
		func() {
			s.cloudProviderSelectAfterSave = ""
			s.openSettingsModal("cloud/" + provider.key)
		}, selectProvider)
}

func (s *shell) localASRModelCard(c *ui.Context, a appearance, tool *voiceTool, model voicetools.ModelChoice) {
	recommendation, recommended := localasr.RecommendedModel(model.ID)
	selected := tool != nil && tool.active && tool.snapshot.ModelID == model.ID && s.currentVoiceTool == localASRToolID
	status := localASRModelStatus(model)
	ready := model.Ready
	switchControl := func() {
		enabled := selected
		disabled := s.toolLoadFailed || s.speechConfigurationBusy() || tool != nil && tool.busy
		catalogSwitch(c, "offline/"+model.ID, "启用"+model.Name, &enabled, disabled, func(next bool) {
			if next && !model.Ready {
				s.openSettingsModal("offline/" + model.ID)
			} else if next {
				if err := s.selectLocalASRModelFromCatalog(tool, model); err != nil {
					s.toolError = "无法选择离线模型"
				}
			} else if selected && tool != nil {
				if err := s.setVoiceToolEnabled(tool, false); err != nil {
					s.toolError = "无法停用本机识别"
				}
			}
		})
	}
	s.compactPluginCard(c, a, model.Name, status, model.Name, "配置"+model.Name, "offline/"+model.ID,
		localASRModelArtworkAsset(model), "waveform", localASRModelArtworkAsset(model) == "openai.svg",
		recommended && recommendation.RecommendedFor != "", ready, selected,
		ready && !selected && !s.toolLoadFailed, tool, switchControl,
		func() { s.openSettingsModal("offline/" + model.ID) }, func() {
			if err := s.selectLocalASRModelFromCatalog(tool, model); err != nil {
				s.toolError = "无法选择离线模型"
			}
		})
}

func (s *shell) appleSpeechCard(c *ui.Context, a appearance) {
	tool := s.voiceToolByID(appleSpeechToolID)
	if tool == nil {
		return
	}
	selected := tool.active && s.currentVoiceTool == tool.id
	status := "未启用"
	if tool.active {
		status = voiceToolStatus(tool)
	}
	ready := tool.active && !tool.busy && tool.snapshot.State == voicetools.Ready
	switchControl := func() {
		enabled := tool.active
		catalogSwitch(c, tool.id, "启用"+tool.name, &enabled, s.toolLoadFailed || tool.busy, func(next bool) {
			if err := s.setVoiceToolEnabled(tool, next); err != nil {
				s.toolError = "插件状态更改失败"
			}
		})
	}
	s.compactPluginCard(c, a, tool.name, status, tool.name, "配置"+tool.name, "apple-speech",
		"", "apple.logo", false, false, ready, selected, ready && !selected && !s.toolLoadFailed, tool, switchControl,
		func() { s.openSettingsModal("apple-speech") }, func() { s.selectOrEnableVoiceTool(tool) })
}

func (s *shell) externalToolCatalog(c *ui.Context, a appearance) {
	cards := make([]func(), 0, len(s.tools))
	for _, candidate := range s.tools {
		tool := candidate
		if !s.voicePluginVisible(tool) || !isExternalVoiceTool(tool) {
			continue
		}
		cards = append(cards, func() { s.externalToolCard(c, a, tool) })
	}
	if len(cards) > 0 {
		settingsSection(c, a, string(pluginCategoryVoiceInputMethod), s.pluginFilter == pluginCategoryVoiceInputMethod, cards...)
	}
}

func (s *shell) externalToolCard(c *ui.Context, a appearance, tool *voiceTool) {
	if tool == nil {
		return
	}
	selected := tool.active && tool.id == s.currentVoiceTool
	status := voiceToolStatus(tool)
	ready := tool.active && !tool.busy && tool.snapshot.State == voicetools.Ready
	if !tool.active {
		status = "未启用"
	} else if ready && (status == "已启用" || status == "") {
		status = "已读取配置"
	}
	download := tool.snapshot.State == voicetools.NotFound && !tool.busy && tool.installURL != ""
	switchControl := func() {
		if download {
			button := appButton(c, a, "下载…", false).Padding(controlInset, spaceXS).Shrink(0).Label("下载" + tool.name)
			if button.Clicked() {
				s.toolError = ""
				if err := mygo.Shell.OpenExternal(tool.installURL); err != nil {
					s.toolError = "无法打开下载页面，请重试"
				}
				c.Invalidate()
			}
			return
		}
		enabled := tool.active
		catalogSwitch(c, tool.id, "启用"+tool.name, &enabled, s.toolLoadFailed || tool.busy, func(next bool) {
			if err := s.setVoiceToolEnabled(tool, next); err != nil {
				s.toolError = "插件状态更改失败"
			}
		})
	}
	s.compactPluginCard(c, a, tool.name, status, tool.name, "查看"+tool.name+"详情", "tool/"+tool.id,
		"", "", false, false, ready, selected, ready && !selected && !s.toolLoadFailed, tool, switchControl,
		func() { s.openSettingsModal("tool/" + tool.id) }, func() { s.selectOrEnableVoiceTool(tool) })
}

func (s *shell) deviceCatalog(c *ui.Context, a appearance) {
	cards := make([]func(), 0, len(s.deviceProfiles))
	for _, candidate := range s.deviceProfiles {
		plugin := candidate
		if plugin.Profile.ID == "" {
			continue
		}
		cards = append(cards, func() { s.deviceCard(c, a, plugin) })
	}
	if len(cards) != 0 {
		settingsSection(c, a, "设备", s.pluginFilter == pluginCategoryDevice, cards...)
	}
}

func (s *shell) deviceCard(c *ui.Context, a appearance, plugin devicePlugin) {
	profileID := plugin.Profile.ID
	name := strings.TrimSpace(plugin.Profile.Name)
	if name == "" {
		name = profileID
	}
	selected := s.activeProfile().ID == profileID
	status := "未启用"
	if selected {
		status = s.remoteLabel()
	}
	ready := selected && s.remoteEnabled() && s.remoteTone() == toneActive
	status = deviceCatalogStatus(status, ready, selected && s.battery.available, s.battery.percent)
	control := func() {
		action := s.remoteButtonLabel()
		if action == toggleRecoveryLabel || action == "重试清理" {
			button := appButton(c, a, action, s.remoteButtonDisabled()).Padding(controlInset, spaceXS).Shrink(0).Label(action)
			if button.Clicked() && !s.remoteButtonDisabled() {
				s.toggleRemote()
			}
			return
		}
		enabled := selected && (s.remoteEnabled() || s.powerState.resumeRemote)
		disabled := s.remoteButtonDisabled()
		catalogSwitch(c, "device/"+profileID, "启用"+name, &enabled, disabled, func(next bool) {
			if next {
				if !selected {
					if err := s.selectDeviceProfile(profileID); err != nil {
						s.toolError = "请先停用当前设备，再切换遥控器"
						return
					}
				}
				if !s.remoteEnabled() {
					s.toggleRemote()
				}
			} else if selected && (s.remoteEnabled() || s.powerState.resumeRemote) {
				s.toggleRemote()
			}
		})
	}
	s.compactPluginCard(c, a, name, status, name, "查看"+name+"连接指引", "device/"+profileID,
		plugin.BrandArtwork, deviceIconSymbol, false, false, ready, false, false, nil, control,
		func() {
			s.deviceConnectionModalProfileID = profileID
			s.openSettingsModal(deviceConnectionModalID)
		}, func() {})
}

func deviceCatalogStatus(status string, ready, batteryAvailable bool, batteryPercent int) string {
	if ready && (status == "已启用" || status == "") {
		status = "已连接"
	}
	if ready && batteryAvailable {
		status += " · " + strconv.Itoa(batteryPercent) + "%"
	}
	return status
}
