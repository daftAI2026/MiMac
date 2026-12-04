// [INPUT] Local ASR discovery snapshots and the built-in model catalog.
// [OUTPUT] Grouped model choices, installation status and a service manifest template.
// [POS] Offline recognition settings within the voice tools page. Update CLAUDE.md with this contract.
package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

const localASRImportedGroup = "本地导入"

func (s *shell) localASRSettings(c *ui.Context, a appearance, tool *voiceTool) {
	snapshot := tool.snapshot
	disabled := tool.busy || s.speechConfigurationBusy() || !filepath.IsAbs(snapshot.SettingsPath)
	families := []string{localasr.FamilyQwen, localasr.FamilyWhisper, localasr.FamilyParakeet, localasr.FamilyOther, localASRImportedGroup}
	models := make(map[string][]voicetools.ModelChoice, len(families))
	selectedGroup := localasr.FamilyQwen
	var selectedCatalog localasr.Recommendation
	for _, model := range snapshot.Models {
		group := localASRImportedGroup
		var entry localasr.Recommendation
		if !model.Imported {
			entry, _ = localasr.RecommendedModel(model.ID)
			if entry.ID != "" {
				group = entry.Family
			}
		}
		models[group] = append(models[group], model)
		if model.ID == snapshot.ModelID {
			selectedGroup = group
			selectedCatalog = entry
		}
	}
	group := s.localASRGroup
	if len(models[group]) == 0 {
		group = selectedGroup
	}

	ui.Column(c).FillWidth().MinWidth(0).Children(func() {
		sectionLine(c, a)
		localASRSettingsRow(c).Children(func() {
			ui.Text(c, "识别模型").FontSize(a.fonts.body).FontWeight(600).Grow(1).MinWidth(0)
			if appButton(c, a, "打开模型目录", !filepath.IsAbs(snapshot.SettingsPath)).Shrink(0).Clicked() {
				s.toolError = ""
				if err := os.MkdirAll(snapshot.SettingsPath, 0700); err != nil || mygo.Shell.OpenPath(snapshot.SettingsPath) != nil {
					s.toolError = "无法打开模型目录"
				}
				c.Invalidate()
			}
		})
		if len(models) > 1 {
			sectionLine(c, a)
			localASRSettingsRow(c).Children(func() {
				ui.Text(c, "模型系列").FontSize(a.fonts.body).Grow(1).MinWidth(0)
				indicator := s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
				appMenuButton(c, a, group, false, indicator, func(menu *ui.Menu) {
					for _, option := range families {
						if len(models[option]) != 0 && menu.Item(option).Checked(option == group).Chosen() {
							s.localASRGroup = option
							c.Invalidate()
						}
					}
				}).Shrink(0).Label("选择模型系列")
			})
		}
		for _, model := range models[group] {
			var recommendation localasr.Recommendation
			if !model.Imported {
				recommendation, _ = localasr.RecommendedModel(model.ID)
			}
			selected := model.ID == snapshot.ModelID
			sectionLine(c, a)
			localASRSettingsRow(c).Key(model.ID).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
					ui.Row(c).FillWidth().MinWidth(0).Gap(spaceXS).AlignItems(ui.Center).Children(func() {
						ui.Text(c, model.Name).FontSize(a.fonts.body).MinWidth(0).Shrink(1)
						if recommendation.RecommendedFor != "" {
							ui.Text(c, "推荐").Label("推荐："+model.Name).SingleLine().
								FontSize(a.fonts.caption).TextColor(a.theme.Text).
								Background(a.theme.Background).Border(lineWidth, a.theme.Border).
								Radius(controlRadius).Padding(0, spaceXS).Shrink(0)
						}
					})
					if recommendation.ID != "" {
						localASRCaption(c, a, recommendation.Languages)
						localASRCaption(c, a, strings.Join([]string{recommendation.Size, recommendation.Use}, "  "))
						if recommendation.RecommendedFor != "" {
							localASRCaption(c, a, recommendation.RecommendedFor)
						}
					}
				})
				label := "选择"
				if selected {
					label = "已选"
				}
				if appButton(c, a, label, selected || disabled).Shrink(0).Label(label + "：" + model.Name).Clicked() {
					if err := s.setLocalASRModel(tool, model.ID); err != nil {
						s.toolError = "无法切换离线模型"
					}
					c.Invalidate()
				}
			})
		}
		if selectedCatalog.ID != "" && selectedCatalog.Family == group {
			s.localASRInstallation(c, a, selectedCatalog, snapshot.State == voicetools.Ready && !tool.busy)
		} else if snapshot.ModelID == "" && !tool.busy && snapshot.State != voicetools.Ready {
			sectionLine(c, a)
			ui.Column(c).FillWidth().MinWidth(0).Padding(spaceSM, 0).Children(func() {
				localASRCaption(c, a, "选择模型查看安装方法。已有本机服务时，可将模型文件和 plugin.json 放入同名子目录")
			})
		}
	})
}

func localASRSettingsRow(c *ui.Context) ui.Element {
	return ui.Row(c).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).Padding(settingsRowPadding, 0).
		AlignItems(ui.Center).Gap(spaceSM)
}

func localASRCaption(c *ui.Context, a appearance, text string) {
	ui.Text(c, text).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).FillWidth().MinWidth(0)
}

func (s *shell) localASRInstallation(c *ui.Context, a appearance, model localasr.Recommendation, ready bool) {
	sectionLine(c, a)
	localASRSettingsRow(c).Children(func() {
		ui.Text(c, "模型文件").FontSize(a.fonts.body).Grow(1).MinWidth(0)
		if appButton(c, a, "查看来源", false).Shrink(0).Clicked() {
			s.toolError = ""
			if err := mygo.Shell.OpenExternal(model.SourceURL); err != nil {
				s.toolError = "无法打开模型来源"
			}
			c.Invalidate()
		}
	})
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceXS).Padding(0, 0, settingsRowPadding).Children(func() {
		for _, file := range model.Files {
			localASRCaption(c, a, file.Path)
		}
		if ready {
			localASRCaption(c, a, "文件已通过校验，请保持本机转写服务运行")
		} else {
			localASRCaption(c, a, "下载后放入模型目录下的 "+model.ID+" 子目录")
		}
	})
	sectionLine(c, a)
	localASRSettingsRow(c).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
			ui.Text(c, "本机服务").FontSize(a.fonts.body).FillWidth().MinWidth(0)
			localASRCaption(c, a, model.Runtime+"，OpenAI 兼容转写")
		})
		if appButton(c, a, "复制清单", false).Shrink(0).Label("复制模型清单").Clicked() {
			s.toolError = ""
			raw, err := json.MarshalIndent(model.ManifestTemplate(), "", "  ")
			if err != nil || s.writeDictationClipboard(string(raw)+"\n") != nil {
				s.toolError = "无法复制模型清单"
			}
			c.Invalidate()
		}
	})
	if !ready {
		localASRCaption(c, a, model.ServiceHint())
		localASRCaption(c, a, "将清单保存为 plugin.json，填写回环 endpoint，再点「重新读取」")
	}
}

func (s *shell) setLocalASRModel(tool *voiceTool, id string) error {
	if tool == nil || tool.id != localASRToolID || !tool.active || tool.busy ||
		s.selectedVoiceTool() != tool || s.speechConfigurationBusy() {
		return errors.New("local ASR model selection is unavailable")
	}
	snapshot := tool.snapshot
	index := slices.IndexFunc(snapshot.Models, func(model voicetools.ModelChoice) bool { return model.ID == id })
	if !filepath.IsAbs(snapshot.SettingsPath) || index < 0 {
		return errors.New("local ASR model is outside the catalog")
	}
	if id == snapshot.ModelID {
		return nil
	}
	if snapshot.Models[index].Imported {
		manifest := filepath.Join(snapshot.SettingsPath, id, "plugin.json")
		info, err := os.Stat(manifest)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("local ASR model manifest is no longer available")
		}
	}
	if err := saveSpeechSettingsFile(filepath.Join(snapshot.SettingsPath, "selected"), []byte(id)); err != nil {
		return err
	}
	s.toolError = ""
	if s.liveAudio.connection != nil && s.liveAudio.toolID == tool.id {
		s.retireLiveAudio()
	}
	s.refreshVoiceTool(tool)
	return nil
}
