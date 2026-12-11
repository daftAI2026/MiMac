package main

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/voicetools"
)

func (s *shell) voiceSettings(c *ui.Context, a appearance, scroll *ui.ScrollState) {
	enabled := make([]*voiceTool, 0, len(s.tools))
	for _, tool := range s.tools {
		if tool.active {
			enabled = append(enabled, tool)
		}
	}

	settingsScroll(c, pageVoice, scroll, func() {
		showError := func() {
			if s.toolError != "" {
				ui.Text(c, s.toolError).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
			}
		}
		if len(enabled) == 0 {
			settingsGroup(c, a, func() {
				ui.Column(c).FillWidth().MinWidth(0).Padding(settingsRowInset, 0).Gap(spaceSM).Children(func() {
					ui.Text(c, "尚未启用语音工具").FontSize(a.fonts.body).Role(ui.RoleStatus)
					button := appButton(c, a, "管理插件", false).Label("管理语音工具插件")
					if button.Clicked() {
						s.navigate(pagePlugins)
						c.Invalidate()
					}
				})
			})
			showError()
			return
		}

		first := true
		for _, kind := range []voiceToolKind{voiceInputMethod, voiceRecognition, voiceApplication} {
			cards := make([]func(), 0, len(enabled))
			expandedRecognition := false
			for _, tool := range enabled {
				if voiceToolSettingsKind(tool) != kind {
					continue
				}
				tool := tool
				selected := tool.id == s.currentVoiceTool
				if selected && (tool.id == openAISpeechToolID || tool.id == localASRToolID) {
					expandedRecognition = true
				}
				cards = append(cards, func() { s.voiceToolChoice(c, a, tool, selected) })
			}
			if len(cards) == 0 {
				continue
			}

			if expandedRecognition {
				settingsSectionContent(c, a, string(kind), first, func() {
					voiceToolColumns(c, string(kind), cards)
				})
			} else {
				settingsSection(c, a, string(kind), first, cards...)
			}
			if first {
				showError()
				first = false
			}
		}
	})
}

// Keep the usual column assignment while the selected card grows. Each
// column stacks independently so neighboring tools stay near the section title.
func voiceToolColumns(c *ui.Context, title string, cards []func()) {
	ui.Row(c).FillWidth().MinWidth(0).Gap(sectionGap).AlignItems(ui.Start).Children(func() {
		for column := range 2 {
			ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(sectionGap).Children(func() {
				for card := column; card < len(cards); card += 2 {
					cards[card]()
				}
			})
		}
	}).Role(ui.RoleGroup).Label(title + "列表")
}

func (s *shell) voiceToolChoice(c *ui.Context, a appearance, tool *voiceTool, selected bool) {
	if tool.id == openAISpeechToolID {
		if selected {
			s.selectedCloudSpeechSettings(c, a, tool)
		} else {
			s.cloudSpeechChoice(c, a, tool, false)
		}
		return
	}
	settingsGroup(c, a, func() {
		ui.Column(c).FillWidth().MinWidth(0).Padding(settingsRowInset, 0).Gap(spaceSM).Children(func() {
			ui.Row(c).FillWidth().MinWidth(0).MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				s.voiceToolArtwork(c, a, tool)
				ui.Text(c, tool.name).FontSize(a.fonts.body).FontWeight(600).Grow(1).MinWidth(0)
				if tool.snapshot.State == voicetools.NotFound && !tool.busy && tool.installURL != "" {
					if appButton(c, a, "下载安装…", false).Label("下载" + tool.name).Clicked() {
						s.toolError = ""
						if err := mygo.Shell.OpenExternal(tool.installURL); err != nil {
							s.toolError = "无法打开下载页面，请重试"
						}
						c.Invalidate()
					}
					return
				}
				label := "使用"
				if selected {
					label = "当前工具"
				}
				button := appButton(c, a, label, (selected && tool.requiredInputSource == nil) || s.toolLoadFailed).Label(label + "：" + tool.name)
				if button.Clicked() && (!selected || tool.requiredInputSource != nil) && !s.toolLoadFailed {
					if err := s.selectVoiceTool(tool); err != nil && s.toolError == "" {
						s.toolError = "无法切换语音工具"
					}
					c.Invalidate()
				}
			})
			ui.Row(c).FillWidth().MinWidth(0).MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, voiceToolStatus(tool)).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus).Grow(1).MinWidth(0)
				label := "重新读取"
				disabled := tool.busy || !tool.active || (tool.id == localASRToolID && s.speechConfigurationBusy())
				if tool.prepareAssets != nil {
					label = "重新检查"
					if tool.snapshot.State == voicetools.ConfigMissing {
						if tool.id == appleSpeechToolID {
							label = "下载并安装此语言模型"
						} else {
							label = "下载中文模型"
						}
					}
					if tool.busy && tool.preparingAssets {
						if tool.cancelRequested {
							label = "正在取消"
							disabled = true
						} else {
							label = "取消模型准备"
							disabled = false
						}
					}
				}
				if tool.busy && !tool.preparingAssets {
					label = "正在准备"
				}
				button := appButton(c, a, label, disabled).Label(label + tool.name)
				if button.Clicked() {
					if tool.preparingAssets && tool.busy {
						tool.requestCancel()
						c.Invalidate()
					} else if !tool.busy {
						if tool.prepareAssets != nil && tool.snapshot.State == voicetools.ConfigMissing {
							s.refreshVoiceToolAssetsUsing(tool, tool.prepareAssets)
						} else {
							s.refreshVoiceTool(tool)
						}
					}
				}
			})
			if selected {
				s.voiceToolDetails(c, a, tool)
			}
		})
	}).Role(ui.RoleGroup).Label(tool.name + "选项")
}

func (s *shell) voiceToolDetails(c *ui.Context, a appearance, tool *voiceTool) {
	if tool.id == appleSpeechToolID {
		s.appleSpeechSettings(c, a, tool)
		return
	}
	if tool.id == localASRToolID {
		s.localASRSettings(c, a, tool)
		return
	}
	if tool.busy || tool.snapshot.State != voicetools.Ready {
		return
	}
	if tool.id == hexStreamToolID {
		ui.Column(c).FillWidth().MinWidth(0).Children(func() {
			sectionLine(c, a)
			settingsValueRow(c, &a.theme, a.fonts.body, "识别模型", "在 Hex 中加载听写模型")
		})
		return
	}
	if len(tool.snapshot.Actions) == 0 {
		sectionLine(c, a)
		ui.Text(c, "未发现可显示的快捷键").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		return
	}
	ui.Column(c).FillWidth().MinWidth(0).Children(func() {
		for _, action := range tool.snapshot.Actions {
			sectionLine(c, a)
			settingsValueRow(c, &a.theme, a.fonts.body, action.Name, toolActionLabel(action))
		}
	})
}

func toolActionLabel(action voicetools.Action) string {
	if action.Disabled {
		return "已关闭快捷键"
	}
	if len(action.Candidates) == 0 {
		return "未设置快捷键"
	}
	values := make([]string, 0, min(4, len(action.Candidates)))
	for _, candidate := range action.Candidates[:min(4, len(action.Candidates))] {
		if candidate.Shortcut != "" {
			label := shortcutLabel(candidate.Shortcut)
			if !candidate.Supported {
				label += "（待验证）"
			}
			values = append(values, label)
		} else {
			values = append(values, "暂不支持此快捷键")
		}
	}
	return strings.Join(values, "\n")
}
