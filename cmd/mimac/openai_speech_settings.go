package main

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

type openAISpeechSettingsDraft struct {
	path              string
	settings          cloudSpeechSettings
	original, editing cloudSpeechSelection
	key               string
	credentials       volcasr.Credentials
	customModel       bool
}

func (s *shell) openAISpeechSettings(c *ui.Context, a appearance, tool *voiceTool) {
	if s.openAISpeechDraft == nil {
		path, err := hostDataPath(cloudSpeechSettingsFilename)
		if err == nil {
			var settings cloudSpeechSettings
			settings, err = loadCloudSpeechSettings(path)
			if err == nil {
				var selection cloudSpeechSelection
				selection, err = settings.selection(filepath.Dir(path), settings.provider())
				if err == nil {
					s.openAISpeechDraft = &openAISpeechSettingsDraft{path: path, settings: settings, original: selection, editing: selection}
				}
			}
		}
		if err != nil {
			ui.Text(c, "无法读取转写设置").FontSize(a.fonts.caption).Role(ui.RoleStatus)
			return
		}
	}
	draft := s.openAISpeechDraft
	busy := tool.busy || s.toolLoadFailed || s.speechConfigurationBusy()
	provider := draft.editing.provider
	seed := provider == seedProvider
	indicator := s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
	destinationChanged := draft.destinationChanged()
	changed := draft.editing != draft.original
	credentialEdited := draft.key != "" || draft.credentials != (volcasr.Credentials{})
	selectProvider := func(provider speechProvider) {
		selection, err := draft.settings.selection(filepath.Dir(draft.path), provider)
		if err != nil {
			s.toolError = "无法读取供应商设置"
			return
		}
		if _, saved := draft.settings.Batch[provider.key]; !saved && provider.dashScope() && draft.editing.provider.dashScope() {
			selection.batch.BaseURL = provider.dashScopeSwitchEndpoint(draft.editing.batch.BaseURL)
		}
		draft.editing, draft.key, draft.credentials = selection, "", volcasr.Credentials{}
		draft.customModel = false
		s.toolError = ""
	}
	transcriptGroup(c, a, "供应商设置", func() {
		transcriptRow(c, a, "供应商", func() {
			speechProviderMenu(c, a, provider, busy, indicator, selectProvider)
		})
		if seed {
			seedResourceSettings(c, a, draft, busy, indicator)
			transcriptDescription(c, a, "出字时机", "边说边出字")
			transcriptDescription(c, a, "适用语种", provider.languages(draft.editing.seed.ResourceID))
			transcriptField(c, a, "Endpoint", volcasr.DefaultEndpoint, &draft.editing.seed.Endpoint, 2048, false, busy)
		} else {
			cfg := &draft.editing.batch
			transcriptModel(c, a, "识别模型", "模型", "输入模型名称", &cfg.Model, draft, busy, indicator, selectProvider)
			transcriptDescription(c, a, "出字时机", "松键后转写")
			transcriptDescription(c, a, "适用语种", provider.languages(cfg.Model))
			if provider.dashScope() {
				dashScopeRegionSettings(c, a, provider, &cfg.BaseURL, busy, indicator)
			}
			transcriptField(c, a, "接口地址", "输入 Base URL", &cfg.BaseURL, 2048, false, busy)
			if provider != siliconProvider {
				languageHint := "自动检测"
				if provider == elevenLabsProvider || provider.dashScope() {
					languageHint = "自动检测，如 zh、en"
				}
				transcriptField(c, a, "语言", languageHint, &cfg.Language, 32, false, busy)
			}
			if provider.protocol == "" && provider != siliconProvider {
				transcriptField(c, a, "提示词", "可选", &cfg.Prompt, 4096, false, busy)
			}
			sectionLine(c, a)
			ui.Row(c).FillWidth().MinHeight(settingsRowHeight).Gap(spaceSM).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "输入法故障兜底").FontSize(a.fonts.body).Grow(1)
				ui.Switch(c, &cfg.UseForDictationFallback).Label("输入法故障兜底").Disabled(busy || destinationChanged).Shrink(0)
			})
		}
	})
	if !seed && (!destinationChanged || draft.editing.batch.UseForDictationFallback) {
		ui.Text(c, "启用兜底后，输入法异常中断或未提交时，录音将发送到此接口").
			FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Margin(0, settingsRowInset)
	}
	transcriptGroup(c, a, "凭据", func() {
		if seed {
			transcriptRow(c, a, "鉴权方式", func() {
				current := draft.editing.seed.AuthMode
				label := "旧版应用凭据"
				if current == volcasr.AuthAPIKey {
					label = "新版 API Key"
				}
				appMenuButton(c, a, label, busy, indicator, func(menu *ui.Menu) {
					for _, choice := range []struct {
						label string
						mode  volcasr.AuthMode
					}{{"新版 API Key", volcasr.AuthAPIKey}, {"旧版应用凭据", volcasr.AuthLegacy}} {
						if menu.Item(choice.label).Checked(choice.mode == current).Chosen() && choice.mode != current && !busy {
							draft.editing.seed.AuthMode = choice.mode
							draft.credentials = volcasr.Credentials{}
							s.toolError = ""
							c.Invalidate()
						}
					}
				}).Label("选择鉴权方式").FillWidth()
			})
			if draft.editing.seed.AuthMode == volcasr.AuthAPIKey {
				transcriptField(c, a, "API 密钥", "豆包语音 API Key", &draft.credentials.APIKey, volcasr.MaxTokenBytes, true, busy)
			} else {
				transcriptField(c, a, "App ID", "", &draft.credentials.AppID, volcasr.MaxAppIDBytes, true, busy)
				transcriptField(c, a, "Access Token", "", &draft.credentials.AccessToken, volcasr.MaxTokenBytes, true, busy)
			}
		} else {
			hint := "输入新密钥"
			if provider == elevenLabsProvider {
				hint = "需语音转文字权限"
			} else if provider.dashScope() {
				hint = "与接口地域一致"
			}
			transcriptInputRow(c, a, "API 密钥", hint, &draft.key, 4096, true, busy)
		}
	})
	if provider.dashScope() {
		ui.Text(c, "百炼 API Key 须与接口同地域。也可填该地域的工作空间地址。").
			FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Margin(0, settingsRowInset)
	} else if seed {
		hint := "在豆包语音控制台开通所选流式资源。"
		if draft.editing.seed.AuthMode == volcasr.AuthAPIKey {
			hint += "在 API Key 管理中获取密钥。"
		}
		ui.Text(c, hint).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Margin(0, settingsRowInset)
	}
	source := tool.snapshot.Source
	stored := !destinationChanged && (source == openAISpeechKeySaved || source == volcASRKeySaved)
	status := "尚未存入钥匙串"
	switch {
	case tool.busy:
		status = "正在检查钥匙串"
	case stored:
		status = "已存入钥匙串"
	case destinationChanged:
		status = "保存后检查钥匙串"
	case source == openAISpeechKeyUnavailable || source == volcASRKeyError:
		status = "钥匙串不可用"
	}
	ui.Row(c).FillWidth().MinHeight(settingsRowHeight).AlignItems(ui.Center).Gap(spaceSM).Padding(0, settingsRowInset).Children(func() {
		ui.Text(c, status).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus).Grow(1)
		if stored && appButton(c, a, "移除凭据", busy || changed || credentialEdited).Clicked() {
			s.updateCloudSpeech(tool, draft, true)
			c.Invalidate()
		}
		if appButton(c, a, "保存", busy || (!changed && !credentialEdited)).Clicked() {
			s.updateCloudSpeech(tool, draft, false)
			c.Invalidate()
		}
	})
}

func transcriptModel(c *ui.Context, a appearance, title, field, placeholder string, value *string, draft *openAISpeechSettingsDraft, busy bool, indicator *ui.Bitmap, selectProvider func(speechProvider)) {
	provider := draft.editing.provider
	options := provider.models()
	if len(options) == 0 {
		transcriptField(c, a, field, placeholder, value, 256, false, busy)
		return
	}
	current := speechModelOption{label: "自定义"}
	if !draft.customModel {
		for _, option := range options {
			if option.id == *value {
				current = option
				break
			}
		}
	}
	buttonLabel := current.label
	if current.compactLabel != "" {
		buttonLabel = current.compactLabel
	}
	sectionLine(c, a)
	transcriptRow(c, a, title, func() {
		appMenuButton(c, a, buttonLabel, busy, indicator, func(menu *ui.Menu) {
			if provider.dashScope() {
				for _, family := range []speechProvider{qwenProvider, funASRProvider} {
					option := family.models()[0]
					if menu.Item(option.label).Checked(provider == family && current.id == option.id).Chosen() && !busy {
						if provider == family {
							*value, draft.customModel = option.id, false
						} else {
							selectProvider(family)
							if draft.editing.provider == family {
								draft.editing.batch.Model = option.id
							}
						}
						c.Invalidate()
					}
				}
			} else {
				for _, option := range options {
					if menu.Item(option.label).Checked(current.id == option.id).Chosen() && !busy {
						*value, draft.customModel = option.id, false
						c.Invalidate()
					}
				}
			}
			if menu.Item("自定义").Checked(current.id == "").Chosen() && !busy {
				draft.customModel = true
				c.Invalidate()
			}
		}).Label("选择识别模型").FillWidth()
	})
	if current.id == "" {
		transcriptField(c, a, field, placeholder, value, 256, false, busy)
	}
}

func transcriptDescription(c *ui.Context, a appearance, label, value string) {
	sectionLine(c, a)
	transcriptRow(c, a, label, func() {
		ui.Text(c, value).FontSize(a.fonts.body).FillWidth().MinWidth(0)
	})
}

func dashScopeRegionSettings(c *ui.Context, a appearance, provider speechProvider, endpoint *string, busy bool, indicator *ui.Bitmap) {
	regions := []string{dashScopeBeijing, dashScopeSingapore}
	if provider == qwenProvider {
		regions = append(regions, dashScopeVirginia)
	}
	region := dashScopeRegion(*endpoint)
	sectionLine(c, a)
	transcriptRow(c, a, "接口地域", func() {
		appMenuButton(c, a, region, busy, indicator, func(menu *ui.Menu) {
			for _, option := range regions {
				if menu.Item(option).Checked(option == region).Chosen() && option != region && !busy {
					*endpoint = provider.dashScopeEndpoint(option)
					c.Invalidate()
				}
			}
		}).Label("选择接口地域").FillWidth()
	})
}

func transcriptGroup(c *ui.Context, a appearance, title string, render func()) {
	ui.Column(c).FillWidth().Gap(spaceXS).Children(func() {
		ui.Text(c, title).FontSize(a.fonts.body).FontWeight(600).Role(ui.RoleHeading).Level(3).Margin(0, settingsRowInset)
		settingsGroup(c, a, render).Role(ui.RoleGroup).Label(title)
	})
}

func transcriptRow(c *ui.Context, a appearance, label string, control func()) {
	ui.Row(c).FillWidth().MinHeight(settingsRowHeight).AlignItems(ui.Center).Gap(spaceMD).Children(func() {
		ui.Text(c, label).FontSize(a.fonts.body).Width(labelColumnWidth).Shrink(0)
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Padding(spaceXS, 0).Children(control)
	})
}

func transcriptField(c *ui.Context, a appearance, label, placeholder string, value *string, limit int, protected, disabled bool) {
	sectionLine(c, a)
	transcriptInputRow(c, a, label, placeholder, value, limit, protected, disabled)
}

func transcriptInputRow(c *ui.Context, a appearance, label, placeholder string, value *string, limit int, protected, disabled bool) {
	transcriptRow(c, a, label, func() {
		var input ui.Element
		if protected {
			input = ui.TextInput(c.Key(label), value).Password()
		} else {
			input = ui.TextArea(c.Key(label), value).Lines(1, 5).OnTextKey(func(key ui.TextKey) bool {
				return key.Key == ui.KeyEnter
			})
		}
		input.Label(label).Placeholder(placeholder).MaxLength(limit).
			FontSize(a.fonts.body).MinHeight(controlHeight).FillWidth().Disabled(disabled)
	})
}

func (d *openAISpeechSettingsDraft) destinationChanged() bool {
	return d.editing.provider != d.original.provider ||
		d.editing.batch.BaseURL != d.original.batch.BaseURL || d.editing.seed.Endpoint != d.original.seed.Endpoint ||
		d.editing.seed.AuthMode != d.original.seed.AuthMode
}

func (d *openAISpeechSettingsDraft) prepareSave() (cloudSpeechSettings, cloudSpeechSelection, string, string, error) {
	next, selection := d.settings, d.editing
	next.Provider = selection.provider.key
	if selection.provider == seedProvider {
		cfg, err := selection.seed.Normalize()
		if err != nil {
			return next, selection, "", "", err
		}
		value := ""
		if d.credentials != (volcasr.Credentials{}) {
			credentials := volcasr.Credentials{AppID: strings.TrimSpace(d.credentials.AppID),
				AccessToken: strings.TrimSpace(d.credentials.AccessToken), APIKey: strings.TrimSpace(d.credentials.APIKey)}
			value, err = volcASRCredentialValue(cfg.AuthMode, credentials)
			if err != nil {
				return next, selection, "", "", err
			}
		}
		next.Seed, selection.seed = &cfg, cfg
		return next, selection, volcASRAccount(cfg), value, nil
	}
	cfg, err := selection.batch.Normalize()
	if err != nil || strings.TrimSpace(selection.batch.BaseURL) == "" || strings.TrimSpace(selection.batch.Model) == "" {
		return next, selection, "", "", openaispeech.ErrInvalidConfig
	}
	if d.destinationChanged() {
		cfg.UseForDictationFallback = false
	}
	if selection.provider == siliconProvider {
		cfg.Language, cfg.Prompt = "", ""
	}
	if selection.provider.protocol != "" {
		cfg.Prompt = ""
	}
	value := strings.TrimSpace(d.key)
	if d.key != "" && (value == "" || !openaispeech.ValidAPIKey(value)) {
		return next, selection, "", "", errCloudSpeechCredentialWrite
	}
	next.Batch = maps.Clone(next.Batch)
	if next.Batch == nil {
		next.Batch = make(map[string]openaispeech.Config)
	}
	next.Batch[next.Provider], selection.batch = cfg, cfg
	return next, selection, openAISpeechAccount(cfg), value, nil
}

func (s *shell) updateCloudSpeech(tool *voiceTool, draft *openAISpeechSettingsDraft, remove bool) {
	if !tool.active || tool.busy || s.speechConfigurationBusy() {
		return
	}
	settings, selection, account, value, err := draft.prepareSave()
	if err != nil {
		switch {
		case errors.Is(err, volcasr.ErrCredentials):
			if draft.editing.seed.AuthMode == volcasr.AuthAPIKey {
				s.toolError = "请输入有效的豆包语音 API Key"
			} else {
				s.toolError = "请输入有效的 App ID 和 Access Token"
			}
		case errors.Is(err, errCloudSpeechCredentialWrite):
			s.toolError = "请输入有效的 API 密钥"
		default:
			s.toolError = "请检查接口地址和转写设置"
		}
		return
	}
	path := draft.path
	s.toolError = ""
	s.cloudSpeechSaving = true
	if s.liveAudio.connection != nil && s.liveAudio.toolID == tool.id {
		s.retireLiveAudio()
	}
	var saveErr error
	tool.refreshUsing(s.toolLocator, mygo.RunOnMain, func(sequence uint64) {
		s.cloudSpeechSaving = false
		if saveErr == nil {
			tool.setCloudSpeechProvider(selection.provider)
			if !remove && s.openAISpeechDraft == draft {
				*draft = openAISpeechSettingsDraft{path: path, settings: settings, original: selection, editing: selection}
			}
		} else if errors.Is(saveErr, errCloudSpeechCredentialWrite) {
			s.toolError = "无法更新钥匙串中的凭据"
		} else {
			s.toolError = "无法保存转写设置"
		}
		s.finishVoiceToolDiscovery(tool, sequence)
	}, func(ctx context.Context, locator voicetools.Locator) voicetools.Snapshot {
		if remove || value != "" {
			var store secretstore.Store
			if selection.provider == seedProvider {
				store, saveErr = volcASRSecretStore()
			} else {
				store, saveErr = openAISpeechSecretStore()
			}
			switch {
			case saveErr != nil:
				saveErr = errCloudSpeechCredentialWrite
			case remove:
				if store.Delete(account) != nil {
					saveErr = errCloudSpeechCredentialWrite
				}
			default:
				saveErr = saveCloudSpeechConfiguration(path, settings, store, account, value)
			}
		} else {
			saveErr = settings.save(path)
		}
		return discoverOpenAISpeech(ctx, locator)
	})
}

func (s *shell) clearOpenAISpeechDraft() {
	if s.openAISpeechDraft != nil {
		s.openAISpeechDraft.key = ""
		s.openAISpeechDraft.credentials = volcasr.Credentials{}
		s.openAISpeechDraft = nil
	}
}

func (s *shell) selectedCloudSpeechSettings(c *ui.Context, a appearance, tool *voiceTool) {
	ui.Column(c).FillWidth().Gap(spaceMD).Children(func() {
		s.cloudSpeechChoice(c, a, tool, true)
		s.openAISpeechSettings(c, a, tool)
	}).Role(ui.RoleGroup).Label(tool.name + "选项")
}

func (s *shell) cloudSpeechChoice(c *ui.Context, a appearance, tool *voiceTool, selected bool) {
	settingsGroup(c, a, func() {
		ui.Row(c).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).Padding(settingsRowInset, 0).
			AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			s.voiceToolArtwork(c, a, tool)
			ui.Text(c, tool.name).FontSize(a.fonts.body).FontWeight(600).Grow(1).MinWidth(0)
			if selected {
				ui.Text(c, "当前工具").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Shrink(0).Role(ui.RoleStatus)
			} else if appButton(c, a, "使用", s.toolLoadFailed).Label("使用：" + tool.name).Clicked() {
				if err := s.selectVoiceTool(tool); err != nil && s.toolError == "" {
					s.toolError = "无法切换语音工具"
				}
				c.Invalidate()
			}
		})
	}).Role(ui.RoleGroup).Label(tool.name)
}
