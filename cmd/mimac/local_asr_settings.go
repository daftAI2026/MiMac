package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/voicetools"
)

func (s *shell) localASRSettings(c *ui.Context, a appearance, tool *voiceTool) {
	snapshot := tool.snapshot
	label := "选择模型"
	if len(snapshot.Models) == 0 {
		label = "没有可选模型"
	}
	for _, model := range snapshot.Models {
		if model.ID == snapshot.ModelID {
			label = model.Name
			break
		}
	}
	sectionLine(c, a)
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceXS).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			ui.Text(c, "识别模型").Grow(1).MinWidth(0).FontSize(a.fonts.body)
			if appButton(c, a, "打开模型目录", tool.busy || !filepath.IsAbs(snapshot.SettingsPath)).Clicked() {
				s.toolError = ""
				if err := os.MkdirAll(snapshot.SettingsPath, 0700); err != nil || mygo.Shell.OpenPath(snapshot.SettingsPath) != nil {
					s.toolError = "无法打开模型目录"
				}
				c.Invalidate()
			}
		})
		disabled := len(snapshot.Models) == 0 || tool.busy || s.speechConfigurationBusy()
		icon := s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
		appMenuButton(c, a, label, disabled, icon, func(menu *ui.Menu) {
			for _, model := range snapshot.Models {
				name := model.Name
				if name != model.ID {
					name += " (" + model.ID + ")"
				}
				if menu.Item(name).Checked(model.ID == snapshot.ModelID).Chosen() {
					if err := s.setLocalASRModel(tool, model.ID); err != nil {
						s.toolError = "无法切换离线模型"
					}
					c.Invalidate()
				}
			}
		}).FillWidth().MinWidth(0).Label("选择离线识别模型：" + label)
	})
}

func (s *shell) setLocalASRModel(tool *voiceTool, id string) error {
	if tool == nil || tool.id != localASRToolID || !tool.active || tool.busy ||
		s.selectedVoiceTool() != tool || s.speechConfigurationBusy() {
		return errors.New("local ASR model selection is unavailable")
	}
	snapshot := tool.snapshot
	if !filepath.IsAbs(snapshot.SettingsPath) || !slices.ContainsFunc(snapshot.Models, func(model voicetools.ModelChoice) bool { return model.ID == id }) {
		return errors.New("local ASR model is outside the catalog")
	}
	if id == snapshot.ModelID {
		return nil
	}
	manifest := filepath.Join(snapshot.SettingsPath, id, "plugin.json")
	info, err := os.Stat(manifest)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("local ASR model manifest is no longer available")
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
