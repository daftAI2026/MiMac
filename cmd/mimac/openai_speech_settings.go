// [INPUT] Current cloud settings, temporary credentials and connection test results.
// [OUTPUT] Per-provider model drafts and synchronous request invalidation on edits.
// [POS] Cloud speech configuration draft shared by provider modals. Update CLAUDE.md.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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

type catalogModelDraft struct {
	model  string
	custom bool
}

type openAISpeechSettingsDraft struct {
	editInstance, credentialGen, requestSeq uint64
	models                                  map[string]catalogModelDraft

	path              string
	settings          cloudSpeechSettings
	original, editing cloudSpeechSelection
	key               string
	credentials       volcasr.Credentials
	customModel       bool
	providerLocked    bool
	revealSecret      bool
	probe             *cloudSpeechProbe
	probeStatus       string
	probeFailed       bool
}

func (s *shell) nextCatalogEdit() uint64 {
	s.catalogEditInstance++
	return s.catalogEditInstance
}

func (d *openAISpeechSettingsDraft) catalogModelField() *string {
	if d.editing.provider == seedProvider {
		return &d.editing.seed.ResourceID
	}
	return &d.editing.batch.Model
}

// Keep only model text and mode across provider switches. Credentials and
// endpoint configuration must always come from the new provider's own scope.
func (d *openAISpeechSettingsDraft) switchCatalogProvider(next cloudSpeechSelection) {
	if d.models == nil {
		d.models = make(map[string]catalogModelDraft)
	}
	d.models[d.editing.provider.key] = catalogModelDraft{*d.catalogModelField(), d.customModel}
	d.editing, d.key, d.credentials = next, "", volcasr.Credentials{}
	d.customModel, d.revealSecret = false, false
	if saved, ok := d.models[next.provider.key]; ok {
		*d.catalogModelField(), d.customModel = saved.model, saved.custom
	}
}

func (d *openAISpeechSettingsDraft) catalogEdited(prior cloudSpeechSelection, credentialChanged, modeChanged bool) {
	if credentialChanged || prior.provider != d.editing.provider || prior.seed.AuthMode != d.editing.seed.AuthMode {
		d.credentialGen++
	}
	if prior != d.editing || credentialChanged || modeChanged {
		d.resetProbe()
	}
}

func (s *shell) openAISpeechSettings(c *ui.Context, a appearance, tool *voiceTool) {
	s.openAISpeechProviderSettings(c, a, tool, nil)
}

func (s *shell) openAISpeechProviderSettings(c *ui.Context, a appearance, tool *voiceTool, requested *speechProvider) {
	if tool == nil {
		ui.Text(c, "云端语音插件不可用").FontSize(a.fonts.caption).Role(ui.RoleStatus)
		return
	}
	resetDraft := s.openAISpeechDraft == nil ||
		(requested != nil && (!s.openAISpeechDraft.providerLocked || s.openAISpeechDraft.editing.provider.vendor() != requested.vendor())) ||
		(requested == nil && s.openAISpeechDraft != nil && s.openAISpeechDraft.providerLocked)
	if resetDraft {
		s.clearOpenAISpeechDraft()
		path, err := hostDataPath(cloudSpeechSettingsFilename)
		if err == nil {
			var settings cloudSpeechSettings
			settings, err = loadCloudSpeechSettings(path)
			if err == nil {
				var selection cloudSpeechSelection
				provider := settings.provider()
				if requested != nil {
					provider = s.cloudCardProvider(requested.vendor())
				}
				selection, err = settings.selection(filepath.Dir(path), provider)
				if err == nil {
					s.openAISpeechDraft = &openAISpeechSettingsDraft{
						editInstance: s.nextCatalogEdit(),
						path:         path, settings: settings, original: selection, editing: selection, providerLocked: requested != nil,
					}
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
	prior, priorKey, priorCredentials := draft.editing, draft.key, draft.credentials
	priorCustomModel := draft.customModel
	provider := draft.editing.provider
	seed := provider == seedProvider
	var indicator *ui.Bitmap
	if s.window != nil {
		indicator = s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
	} else if s.navigationSymbols != nil {
		indicator = s.navigationSymbols[symbolKey{name: "chevron.up.chevron.down", dark: a.theme.Dark, size: accessoryIconSize}]
	}
	selectProvider := func(provider speechProvider) {
		selection, err := draft.settings.selection(filepath.Dir(draft.path), provider)
		if err != nil {
			s.toolError = "无法读取供应商设置"
			return
		}
		if _, saved := draft.settings.Batch[provider.key]; !saved && provider.dashScope() && draft.editing.provider.dashScope() {
			selection.batch.BaseURL = provider.dashScopeSwitchEndpoint(draft.editing.batch.BaseURL)
		}
		draft.switchCatalogProvider(selection)
		s.toolError = ""
	}
	transcriptGroup(c, a, "供应商设置", func() {
		if requested == nil {
			transcriptRow(c, a, "供应商", func() {
				speechProviderMenu(c, a, provider, busy, indicator, selectProvider)
			})
		}
		if seed {
			seedResourceSettings(c, a, draft, busy, indicator, cloudSettingsShowLeadingLine(draft))
			transcriptDescription(c, a, "出字时机", "边说边出字")
			transcriptDescription(c, a, "适用语种", provider.languages(draft.editing.seed.ResourceID))
			transcriptField(c, a, "Endpoint", volcasr.DefaultEndpoint, &draft.editing.seed.Endpoint, 2048, false, busy)
		} else {
			cfg := &draft.editing.batch
			transcriptModel(c, a, "识别模型", "模型", "输入模型名称", &cfg.Model, draft, busy, indicator, selectProvider, cloudSettingsShowLeadingLine(draft))
			if provider.qwenStream() {
				transcriptDescription(c, a, "出字时机", "边说边出字")
			} else {
				transcriptDescription(c, a, "出字时机", "松键后转写")
			}
			transcriptDescription(c, a, "适用语种", provider.languages(cfg.Model))
			if provider.dashScope() {
				dashScopeRegionSettings(c, a, provider, &cfg.BaseURL, busy, indicator)
			}
			addressHint := "输入 Base URL"
			if provider.qwenStream() {
				addressHint = "输入 wss:// 服务地址"
			}
			transcriptField(c, a, "接口地址", addressHint, &cfg.BaseURL, 2048, false, busy)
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
		}
	})
	var credentialLink func()
	if provider.apiKeyURL != "" {
		credentialLink = func() {
			s.settingsExternalLinkButton(c, a, "cloud-credentials/get-key", "获取密钥", provider.apiKeyURL)
		}
	}
	transcriptGroupWithAction(c, a, "凭据", credentialLink, func() {
		if seed {
			transcriptRow(c, a, "鉴权方式", func() {
				current := draft.editing.seed.AuthMode
				label := "旧版应用凭据"
				if current == volcasr.AuthAPIKey {
					label = "新版 API Key"
				}
				settingsMenuAccessory(c, a, label, "选择鉴权方式", busy, indicator, func(menu *ui.Menu) {
					for _, choice := range []struct {
						label string
						mode  volcasr.AuthMode
					}{{"新版 API Key", volcasr.AuthAPIKey}, {"旧版应用凭据", volcasr.AuthLegacy}} {
						if menu.Item(choice.label).Checked(choice.mode == current).Chosen() && choice.mode != current && !busy {
							draft.editing.seed.AuthMode = choice.mode
							draft.credentials = volcasr.Credentials{}
							draft.revealSecret = false
							s.toolError = ""
							c.Invalidate()
						}
					}
				})
			})
			if draft.editing.seed.AuthMode == volcasr.AuthAPIKey {
				s.transcriptCredentialRow(c, a, "API 密钥", "豆包语音 API Key", &draft.credentials.APIKey,
					volcasr.MaxTokenBytes, draft.revealSecret, func() { draft.revealSecret = !draft.revealSecret }, busy)
			} else {
				transcriptField(c, a, "App ID", "", &draft.credentials.AppID, volcasr.MaxAppIDBytes, true, busy)
				s.transcriptCredentialRow(c, a, "Access Token", "", &draft.credentials.AccessToken,
					volcasr.MaxTokenBytes, draft.revealSecret, func() { draft.revealSecret = !draft.revealSecret }, busy)
			}
		} else {
			hint := "输入新密钥"
			if provider == elevenLabsProvider {
				hint = "需语音转文字权限"
			} else if provider.dashScope() {
				hint = "与接口地域一致"
			}
			s.transcriptCredentialRow(c, a, "API 密钥", hint, &draft.key, 4096,
				draft.revealSecret, func() { draft.revealSecret = !draft.revealSecret }, busy)
		}
	})
	draft.catalogEdited(prior, priorKey != draft.key || priorCredentials != draft.credentials, priorCustomModel != draft.customModel)
	if provider.dashScope() {
		hint := "百炼 API Key 须与接口同地域。也可填该地域的工作空间地址。"
		if provider.qwenStream() {
			hint = "按下后音频会实时发往所选接口。请使用同地域的 API Key。"
			if qwenHotwordTarget(draft.editing.batch) {
				hint += "在本机 Qwen 的个人热词中逐词授权。"
			}
		}
		ui.Text(c, hint).
			FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Margin(0, settingsRowInset)
	} else if seed {
		hint := "在豆包语音控制台开通所选流式资源。"
		if draft.editing.seed.AuthMode == volcasr.AuthAPIKey {
			hint += "在 API Key 管理中获取密钥。"
		}
		ui.Text(c, hint).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Margin(0, settingsRowInset)
	}
}

func cloudSpeechCredentialStored(tool *voiceTool, draft *openAISpeechSettingsDraft, requested bool, statuses map[string]bool) bool {
	if tool == nil || draft == nil || draft.destinationChanged() {
		return false
	}
	if requested {
		return statuses[draft.editing.provider.key]
	}
	return draft.editing.provider == draft.original.provider &&
		(tool.snapshot.Source == openAISpeechKeySaved || tool.snapshot.Source == volcASRKeySaved)
}

func cloudSettingsShowLeadingLine(draft *openAISpeechSettingsDraft) bool {
	return draft == nil || !draft.providerLocked
}

func transcriptModel(c *ui.Context, a appearance, title, field, placeholder string, value *string, draft *openAISpeechSettingsDraft, busy bool, indicator *ui.Bitmap, selectProvider func(speechProvider), showTopLine bool) {
	provider := draft.editing.provider
	options := provider.models()
	if len(options) == 0 {
		transcriptFieldWithTopLine(c, a, field, placeholder, value, 256, false, busy, showTopLine)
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
	if showTopLine {
		sectionLine(c, a)
	}
	transcriptRow(c, a, title, func() {
		settingsMenuAccessory(c, a, buttonLabel, "选择识别模型", busy, indicator, func(menu *ui.Menu) {
			if provider.dashScope() {
				for _, family := range speechProviders {
					if !family.dashScope() {
						continue
					}
					for _, option := range family.models() {
						if menu.Item(option.label).Checked(provider == family && current.id == option.id).Chosen() && !busy {
							if provider == family {
								*value, draft.customModel = option.id, false
							} else {
								selectProvider(family)
								if draft.editing.provider == family {
									draft.editing.batch.Model, draft.customModel = option.id, false
								}
							}
							c.Invalidate()
						}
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
			if !provider.qwenStream() && menu.Item("自定义").Checked(current.id == "").Chosen() && !busy {
				draft.customModel = true
				c.Invalidate()
			}
		})
	})
	if current.id == "" {
		transcriptField(c, a, field, placeholder, value, 256, false, busy)
	}
}

func transcriptDescription(c *ui.Context, a appearance, label, value string) {
	sectionLine(c, a)
	settingsValueRow(c, &a.theme, a.fonts.body, label, value)
}

func dashScopeRegionSettings(c *ui.Context, a appearance, provider speechProvider, endpoint *string, busy bool, indicator *ui.Bitmap) {
	regions := []string{dashScopeBeijing, dashScopeSingapore}
	if provider == qwenProvider {
		regions = append(regions, dashScopeVirginia)
	}
	region := dashScopeRegion(*endpoint)
	sectionLine(c, a)
	transcriptRow(c, a, "接口地域", func() {
		settingsMenuAccessory(c, a, region, "选择接口地域", busy, indicator, func(menu *ui.Menu) {
			for _, option := range regions {
				if menu.Item(option).Checked(option == region).Chosen() && option != region && !busy {
					*endpoint = provider.dashScopeEndpoint(option)
					c.Invalidate()
				}
			}
		})
	})
}

func transcriptGroup(c *ui.Context, a appearance, title string, render func()) {
	transcriptGroupWithAction(c, a, title, nil, render)
}

func transcriptGroupWithAction(c *ui.Context, a appearance, title string, trailing func(), render func()) {
	settingsModalSection(c, a, title, trailing, func() {
		settingsGroup(c, a, render).Role(ui.RoleGroup).Label(title)
	})
}

func transcriptRow(c *ui.Context, a appearance, label string, control func()) {
	settingsFormRow(c, a, label, control)
}

func transcriptField(c *ui.Context, a appearance, label, placeholder string, value *string, limit int, protected, disabled bool) {
	transcriptFieldWithTopLine(c, a, label, placeholder, value, limit, protected, disabled, true)
}

func transcriptFieldWithTopLine(c *ui.Context, a appearance, label, placeholder string, value *string, limit int, protected, disabled, showTopLine bool) {
	if showTopLine {
		sectionLine(c, a)
	}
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

func (s *shell) transcriptCredentialRow(c *ui.Context, a appearance, label, placeholder string, value *string, limit int, revealed bool, toggle func(), disabled bool) {
	sectionLine(c, a)
	s.credentialInputRow(c, a, label, placeholder, value, limit, revealed, toggle, disabled)
}

func (s *shell) credentialInputRow(c *ui.Context, a appearance, label, placeholder string, value *string, limit int, revealed bool, toggle func(), disabled bool) {
	transcriptRow(c, a, label, func() {
		settingsSecretInput(c, a, label, placeholder, value, limit, revealed, toggle, disabled,
			func(name string, tint ui.Color) *ui.Bitmap {
				if s.window != nil {
					return s.systemSymbol(name, a.theme.Dark, credentialEyeSize, tint)
				}
				return s.navigationSymbols[symbolKey{name: name, dark: a.theme.Dark, size: credentialEyeSize, tint: tint}]
			})
	})
}

func (d *openAISpeechSettingsDraft) destinationChanged() bool {
	return d.editing.provider != d.original.provider ||
		d.editing.batch.BaseURL != d.original.batch.BaseURL || d.editing.batch.Protocol != d.original.batch.Protocol ||
		d.editing.seed.Endpoint != d.original.seed.Endpoint || d.editing.seed.AuthMode != d.original.seed.AuthMode
}

func (d *openAISpeechSettingsDraft) fallbackConsentDestinationChanged() bool {
	return d.destinationChanged() ||
		(d.editing.provider == seedProvider && d.editing.seed.ResourceID != d.original.seed.ResourceID)
}

func (d *openAISpeechSettingsDraft) validatedSelection() (cloudSpeechSelection, string, string, error) {
	selection := d.editing
	if selection.provider == seedProvider {
		cfg, err := selection.seed.Normalize()
		if err != nil {
			return selection, "", "", err
		}
		value := ""
		if d.credentials != (volcasr.Credentials{}) {
			credentials := volcasr.Credentials{AppID: strings.TrimSpace(d.credentials.AppID),
				AccessToken: strings.TrimSpace(d.credentials.AccessToken), APIKey: strings.TrimSpace(d.credentials.APIKey)}
			value, err = volcASRCredentialValue(cfg.AuthMode, credentials)
			if err != nil {
				return selection, "", "", err
			}
		}
		selection.seed = cfg
		return selection, volcASRAccount(cfg), value, nil
	}
	cfg, err := selection.batch.Normalize()
	if err != nil || cfg.Protocol != selection.provider.protocol || strings.TrimSpace(selection.batch.BaseURL) == "" || strings.TrimSpace(selection.batch.Model) == "" {
		return selection, "", "", openaispeech.ErrInvalidConfig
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
		return selection, "", "", errCloudSpeechCredentialWrite
	}
	selection.batch = cfg
	return selection, openAISpeechAccount(cfg), value, nil
}

func (d *openAISpeechSettingsDraft) prepareSave() (cloudSpeechSettings, cloudSpeechSelection, string, string, error) {
	next := d.settings
	selection, account, value, err := d.validatedSelection()
	if err != nil {
		return next, selection, "", "", err
	}
	next.Provider = selection.provider.key
	if selection.provider == seedProvider {
		next.Seed = &selection.seed
	} else {
		next.Batch = maps.Clone(next.Batch)
		if next.Batch == nil {
			next.Batch = make(map[string]openaispeech.Config)
		}
		next.Batch[next.Provider] = selection.batch
	}
	return next, selection, account, value, nil
}

// refreshCloudFallbackConsent reads the General selection at save time.
// A credential or endpoint change requires fresh consent for that provider.
func refreshCloudFallbackConsent(settings *cloudSpeechSettings, saved cloudSpeechSettings, changedProvider string) {
	if settings == nil {
		return
	}
	for key, cfg := range settings.Batch {
		current := saved.Batch[key]
		cfg.UseForDictationFallback = key != changedProvider && current.UseForDictationFallback &&
			cfg.BaseURL == current.BaseURL && cfg.Protocol == current.Protocol
		settings.Batch[key] = cfg
	}
	settings.SeedUseForDictationFallback = changedProvider != seedProvider.key && saved.SeedUseForDictationFallback &&
		matchingSeedFallbackDestination(settings.Seed, saved.Seed)
	if settings.SeedUseForDictationFallback {
		for key, cfg := range settings.Batch {
			cfg.UseForDictationFallback = false
			settings.Batch[key] = cfg
		}
	}
}

func matchingSeedFallbackDestination(left, right *volcasr.Config) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	leftConfig, leftErr := left.Normalize()
	rightConfig, rightErr := right.Normalize()
	return leftErr == nil && rightErr == nil && leftConfig.Endpoint == rightConfig.Endpoint &&
		leftConfig.ResourceID == rightConfig.ResourceID && leftConfig.AuthMode == rightConfig.AuthMode
}

func (s *shell) updateCloudSpeech(tool *voiceTool, draft *openAISpeechSettingsDraft, remove bool) {
	s.updateCloudSpeechWithDispatch(tool, draft, remove, mygo.RunOnMain)
}

func (s *shell) updateCloudSpeechWithDispatch(tool *voiceTool, draft *openAISpeechSettingsDraft, remove bool, dispatch func(func())) {
	if tool == nil || tool.busy || s.cloudSpeechSaving || s.speechConfigurationBusy() {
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
	if draft.providerLocked {
		settings.Provider = draft.settings.Provider
	}
	path := draft.path
	saved, err := loadCloudSpeechSettings(path)
	if err != nil {
		s.toolError = "无法读取云端转写设置"
		return
	}
	changedProvider := ""
	if draft.fallbackConsentDestinationChanged() || remove || value != "" {
		changedProvider = selection.provider.key
	}
	// A streaming-provider draft can still share the loaded batch map.
	settings.Batch = maps.Clone(settings.Batch)
	refreshCloudFallbackConsent(&settings, saved, changedProvider)
	selection.batch = settings.Batch[selection.provider.key]
	s.toolError = ""
	s.cloudSpeechSaving = true
	s.stopAutomaticDictationFallback()
	if s.liveAudio.connection != nil && s.liveAudio.toolID == tool.id {
		s.retireLiveAudio()
	}
	writeConfiguration := func() error {
		if !remove && value == "" {
			return settings.save(path)
		}
		var store secretstore.Store
		var storeErr error
		if selection.provider == seedProvider {
			store, storeErr = volcASRSecretStore()
		} else {
			store, storeErr = openAISpeechSecretStore()
		}
		if storeErr != nil {
			return errCloudSpeechCredentialWrite
		}
		if remove {
			if err := store.Delete(account); err != nil {
				return errCloudSpeechCredentialWrite
			}
			return settings.save(path)
		}
		return saveCloudSpeechConfiguration(path, settings, store, account, value)
	}
	if !tool.active {
		go func() {
			saveErr := writeConfiguration()
			dispatch(func() {
				s.cloudSpeechSaving = false
				s.finishCloudSpeechSave(tool, draft, path, settings, selection, remove, saveErr)
				s.invalidateDeviceView()
			})
		}()
		return
	}
	var saveErr error
	var selected cloudSpeechSelection
	tool.refreshUsing(s.toolLocator, dispatch, func(sequence uint64) {
		s.cloudSpeechSaving = false
		tool.cloud = selected
		s.finishCloudSpeechSave(tool, draft, path, settings, selection, remove, saveErr)
		s.finishVoiceToolDiscovery(tool, sequence)
	}, func(ctx context.Context, locator voicetools.Locator) voicetools.Snapshot {
		saveErr = writeConfiguration()
		if saveErr != nil {
			return voicetools.Snapshot{State: voicetools.ReadError, Source: openAISpeechKeyUnavailable}
		}
		return discoverCloudSelection(ctx, &selected)
	})
}

func (s *shell) finishCloudSpeechSave(tool *voiceTool, draft *openAISpeechSettingsDraft, path string, settings cloudSpeechSettings, selection cloudSpeechSelection, remove bool, saveErr error) {
	if saveErr == nil {
		if tool != nil {
			tool.setCloudSpeechProvider(settings.provider())
		}
		if current := s.openAISpeechDraft; current != nil && (current == draft || current.editing.catalogEndpoint().account == selection.catalogEndpoint().account) {
			current.resetProbe()
			current.credentialGen++
		}
		if !remove && s.openAISpeechDraft == draft {
			*draft = openAISpeechSettingsDraft{
				editInstance: s.nextCatalogEdit(), credentialGen: draft.credentialGen,
				path: path, settings: settings, original: selection, editing: selection, providerLocked: draft.providerLocked,
			}
		}
		s.invalidateCloudInventory()
		s.cloudProviderStatuses = nil
		s.cloudProviderLabels = nil
		s.cloudDisplay = nil
		s.cloudSpeechConfiguredChoices = nil
		if !remove && s.openAISpeechDraft == draft && draft.providerLocked && s.settingsModalID == "cloud/"+selection.provider.vendor().key {
			s.closeSettingsModal()
		}
		return
	}
	if errors.Is(saveErr, errCloudSpeechCredentialWrite) {
		s.toolError = "无法更新钥匙串中的凭据"
	} else {
		s.toolError = "无法保存转写设置"
	}
}

func (s *shell) clearOpenAISpeechDraft() {
	if s.openAISpeechDraft != nil {
		s.openAISpeechDraft.resetProbe()
		s.openAISpeechDraft.editInstance = s.nextCatalogEdit()
		s.openAISpeechDraft.models = nil
		s.openAISpeechDraft.key = ""
		s.openAISpeechDraft.credentials = volcasr.Credentials{}
		s.openAISpeechDraft = nil
	}
}
