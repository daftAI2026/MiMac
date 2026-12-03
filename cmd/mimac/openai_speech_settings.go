package main

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/voicetools"
)

type openAISpeechSettingsDraft struct {
	saved, config openaispeech.Config
	key           string
	selectOnSave  bool
}

func (s *shell) openAISpeechSettings(c *ui.Context, a appearance, tool *voiceTool) {
	sectionLine(c, a)
	if s.openAISpeechDraft == nil {
		config, err := currentOpenAISpeechConfig()
		if err != nil {
			ui.Text(c, "无法读取转写设置，原文件已保留").FontSize(a.fonts.caption).
				TextColor(a.theme.Danger).Role(ui.RoleStatus)
			return
		}
		s.openAISpeechDraft = &openAISpeechSettingsDraft{saved: config, config: config}
	}
	draft := s.openAISpeechDraft
	busy := tool.busy || s.speechConfigurationBusy()
	provider := batchSpeechProvider(draft.config)
	s.speechProviderMenu(c, a, provider, busy)
	renderOpenAISpeechFields(c, a, draft, provider, busy)
	destinationChanged := draft.config.BaseURL != draft.saved.BaseURL || draft.config.Protocol != draft.saved.Protocol
	ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
		ui.Text(c, "用于输入法故障兜底").FontSize(a.fonts.body).Grow(1)
		ui.Switch(c, &draft.config.UseForDictationFallback).Label("用于输入法故障兜底").Disabled(busy || destinationChanged).Shrink(0)
	})
	ui.Text(c, "启用后，确认输入法提前停读或编辑器未收到提交时，完整录音会发送到所填接口。").
		FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
	changed := draft.config != draft.saved
	if appButton(c, a, "保存转写设置", busy || !changed).Clicked() {
		s.saveOpenAISpeechSettings(tool, draft)
		c.Invalidate()
	}

	sectionLine(c, a)
	status := "未保存密钥"
	switch tool.snapshot.Source {
	case openAISpeechKeySaved:
		status = "已存入钥匙串"
	case openAISpeechKeyUnavailable:
		status = "钥匙串不可用"
	}
	settingsValueRow(c, &a.theme, a.fonts.body, "API 密钥", status)
	if changed {
		draft.key = ""
	}
	ui.TextInput(c, &draft.key).Label("新 API 密钥").Placeholder("输入新密钥").
		Password().MaxLength(4096).FontSize(a.fonts.body).MinHeight(controlHeight).
		FillWidth().Disabled(busy || changed)
	ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
		if appButton(c, a, "存入钥匙串", busy || changed || draft.key == "").Clicked() {
			s.changeOpenAISpeechCredential(tool, draft.saved, draft.key)
			draft.key = ""
			c.Invalidate()
		}
		if tool.snapshot.Source == openAISpeechKeySaved && appButton(c, a, "移除密钥", busy || changed).Clicked() {
			s.changeOpenAISpeechCredential(tool, draft.saved, "")
			draft.key = ""
			c.Invalidate()
		}
	})
	ui.Text(c, "松开语音键后，录音会发送到所填接口。").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
}

func renderOpenAISpeechFields(c *ui.Context, a appearance, draft *openAISpeechSettingsDraft, provider speechProvider, disabled bool) {
	for _, field := range []struct {
		label, placeholder string
		value              *string
		maxLength          int
		hide               bool
	}{
		{"接口地址", "输入 Base URL", &draft.config.BaseURL, 2048, false},
		{"模型", "输入模型名称", &draft.config.Model, 256, false},
		{"语言", "自动检测", &draft.config.Language, 32, provider == siliconProvider},
		{"提示词", "可选", &draft.config.Prompt, 1024, provider == siliconProvider || provider == deepgramProvider},
	} {
		if field.hide {
			continue
		}
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceXS).Children(func() {
			ui.Text(c, field.label).FontSize(a.fonts.body)
			ui.TextInput(c, field.value).Label(field.label).Placeholder(field.placeholder).
				MaxLength(field.maxLength).FontSize(a.fonts.body).MinHeight(controlHeight).
				FillWidth().Disabled(disabled)
		})
	}
}

func (s *shell) saveOpenAISpeechSettings(tool *voiceTool, draft *openAISpeechSettingsDraft) {
	config, err := draft.config.Normalize()
	if err != nil || strings.TrimSpace(draft.config.BaseURL) == "" || strings.TrimSpace(draft.config.Model) == "" {
		s.toolError = "请检查接口地址、模型、语言和提示词。接口须使用 HTTPS 或本机 HTTP。"
		return
	}
	if config.BaseURL != draft.saved.BaseURL || config.Protocol != draft.saved.Protocol {
		config.UseForDictationFallback = false
	}
	if batchSpeechProvider(config) == siliconProvider {
		config.Language, config.Prompt = "", ""
	}
	path, err := hostDataPath(openAISpeechSettingsFilename)
	if err != nil || saveOpenAISpeechConfig(path, config) != nil {
		s.toolError = "无法保存转写设置"
		return
	}
	draft.saved, draft.config, draft.key = config, config, ""
	s.toolError = ""
	if s.liveAudio.connection != nil && s.liveAudio.toolID == openAISpeechToolID {
		s.retireLiveAudio()
	}
	if draft.selectOnSave && !tool.active {
		if s.setVoiceToolEnabled(tool, true) != nil {
			return
		}
	} else {
		s.refreshVoiceTool(tool)
	}
	if draft.selectOnSave {
		draft.selectOnSave = false
		_ = s.selectVoiceTool(tool)
	}
}

func (s *shell) changeOpenAISpeechCredential(tool *voiceTool, cfg openaispeech.Config, value string) {
	s.toolError = ""
	s.refreshVoiceToolUsing(tool, func(ctx context.Context, locator voicetools.Locator) voicetools.Snapshot {
		if ctx.Err() != nil {
			return voicetools.Snapshot{}
		}
		store, err := openAISpeechSecretStore()
		if err != nil || writeOpenAISpeechCredential(store, cfg, value) != nil {
			return voicetools.Snapshot{State: voicetools.ReadError, Source: openAISpeechKeyWriteFailed}
		}
		return discoverOpenAISpeech(ctx, locator)
	})
}

func (s *shell) clearOpenAISpeechDraft() {
	if s.openAISpeechDraft != nil {
		s.openAISpeechDraft.key = ""
		s.openAISpeechDraft = nil
	}
}
