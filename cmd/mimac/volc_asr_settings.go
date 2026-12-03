package main

import (
	"context"
	"strings"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/voicetools"
)

type volcASRSettingsDraft struct {
	saved, config volcasr.Config
	credentials   volcasr.Credentials
}

func (s *shell) volcASRSettings(c *ui.Context, a appearance, tool *voiceTool) {
	sectionLine(c, a)
	if s.volcASRDraft == nil {
		cfg, err := currentVolcASRConfig()
		if err != nil {
			ui.Text(c, "无法读取转写设置").FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
			return
		}
		s.volcASRDraft = &volcASRSettingsDraft{saved: cfg, config: cfg}
	}
	draft := s.volcASRDraft
	busy := tool.busy || s.speechConfigurationBusy()
	s.speechProviderMenu(c, a, seedProvider, busy)
	for _, field := range []struct {
		label, placeholder string
		value              *string
		limit              int
	}{
		{"接口地址", volcasr.DefaultEndpoint, &draft.config.Endpoint, 2048},
		{"资源 ID", volcasr.DefaultResourceID, &draft.config.ResourceID, 256},
	} {
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceXS).Children(func() {
			ui.Text(c, field.label).FontSize(a.fonts.body)
			ui.TextInput(c, field.value).Label(field.label).Placeholder(field.placeholder).MaxLength(field.limit).
				FontSize(a.fonts.body).MinHeight(controlHeight).FillWidth().Disabled(busy)
		})
	}
	changed := draft.config != draft.saved
	if appButton(c, a, "保存接口设置", busy || !changed).Clicked() {
		s.saveVolcASRSettings(tool, draft)
		c.Invalidate()
	}

	sectionLine(c, a)
	if changed {
		draft.credentials = volcasr.Credentials{}
	}
	for _, field := range []struct {
		label string
		value *string
		limit int
	}{
		{"App ID", &draft.credentials.AppID, volcasr.MaxAppIDBytes},
		{"Access Token", &draft.credentials.AccessToken, volcasr.MaxTokenBytes},
	} {
		ui.Column(c).FillWidth().MinWidth(0).Gap(spaceXS).Children(func() {
			ui.Text(c, field.label).FontSize(a.fonts.body)
			ui.TextInput(c, field.value).Label(field.label).Password().MaxLength(field.limit).
				FontSize(a.fonts.body).MinHeight(controlHeight).FillWidth().Disabled(busy || changed)
		})
	}
	ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
		creds := volcasr.Credentials{
			AppID: strings.TrimSpace(draft.credentials.AppID), AccessToken: strings.TrimSpace(draft.credentials.AccessToken),
		}
		if appButton(c, a, "存入钥匙串", busy || changed || !creds.Valid()).Clicked() {
			s.changeVolcASRCredentials(tool, draft.saved, creds)
			draft.credentials = volcasr.Credentials{}
			c.Invalidate()
		}
		if (tool.snapshot.State == voicetools.Ready || tool.snapshot.Source == volcASRKeyError) &&
			appButton(c, a, "移除凭据", busy || changed).Clicked() {
			s.changeVolcASRCredentials(tool, draft.saved, volcasr.Credentials{})
			draft.credentials = volcasr.Credentials{}
			c.Invalidate()
		}
	})
	ui.Text(c, "按住语音键时，音频会实时上传。").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
}

func (s *shell) saveVolcASRSettings(tool *voiceTool, draft *volcASRSettingsDraft) {
	cfg, err := draft.config.Normalize()
	if err != nil {
		s.toolError = "请检查接口地址和资源 ID。接口须使用 WSS 或本机 WS。"
		return
	}
	path, err := hostDataPath(volcASRSettingsFilename)
	if err != nil || saveVolcASRConfig(path, cfg) != nil {
		s.toolError = "无法保存转写设置"
		return
	}
	draft.saved, draft.config, draft.credentials = cfg, cfg, volcasr.Credentials{}
	s.toolError = ""
	if s.liveAudio.connection != nil && s.liveAudio.toolID == volcASRToolID {
		s.retireLiveAudio()
	}
	s.refreshVoiceTool(tool)
}

func (s *shell) changeVolcASRCredentials(tool *voiceTool, cfg volcasr.Config, creds volcasr.Credentials) {
	s.toolError = ""
	s.refreshVoiceToolUsing(tool, func(ctx context.Context, locator voicetools.Locator) voicetools.Snapshot {
		if ctx.Err() != nil {
			return voicetools.Snapshot{}
		}
		store, err := volcASRSecretStore()
		if err != nil || writeVolcASRCredentials(store, cfg, creds) != nil {
			return voicetools.Snapshot{State: voicetools.ReadError, Source: volcASRKeyWrite}
		}
		return discoverVolcASR(ctx, locator)
	})
}

func (s *shell) clearVolcASRDraft() {
	if s.volcASRDraft != nil {
		s.volcASRDraft.credentials = volcasr.Credentials{}
		s.volcASRDraft = nil
	}
}
