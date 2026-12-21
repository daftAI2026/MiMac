// [INPUT] Plugin and device configuration views backed by the current shell state.
// [OUTPUT] Centered in-window dialog with a scrollable body and fixed footer actions and feedback.
// [POS] Shared plugin and device modal shell. Update CLAUDE.md with this contract.
package main

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/voicetools"
)

const deviceConnectionModalID = "device-connection"
const keyboardSettingsModalID = "keyboard-settings"

type settingsModalView struct {
	scroll     *ui.ScrollState
	title      string
	artwork    string
	fallback   string
	monochrome bool
	websiteURL string
	tool       *voiceTool
	body       func()
	footer     func() settingsModalFooter
}

type settingsModalFooter struct {
	testConnection    func()
	testDisabled      bool
	status            string
	statusFailed      bool
	statusSucceeded   bool
	auxiliaryLabel    string
	auxiliaryDisabled bool
	auxiliary         func()
	cancelLabel       string
	cancelDisabled    bool
	cancel            func()
	primaryLabel      string
	primaryDisabled   bool
	primary           func()
}

func (s *shell) settingsModal(c *ui.Context, a appearance, view settingsModalView, dismiss func()) {
	open := true
	dialog := ui.DialogBase(c, &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, modalBackdropOpacity))
		panel.Width(modalWidth).MaxHeight(windowHeight-contentHeaderHeight-settingsPaneInset).Padding(settingsPaneInset).
			Gap(spaceMD).Radius(settingsGroupRadius).Background(a.theme.Background).Border(lineWidth, a.theme.Border).
			Role(ui.RoleDialog).Label(view.title)
		panel.Children(func() {
			c.OnWindowShortcut(ui.Cmd, ui.KeyW, dismiss)
			ui.Row(c).FillWidth().MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				s.pluginArtwork(c, a, view.artwork, view.fallback, view.monochrome, view.tool)
				ui.Text(c, view.title).FontSize(a.fonts.title).FontWeight(600).TextColor(a.theme.Text).
					Grow(1).MinWidth(0).Role(ui.RoleHeading).Level(2)
				if view.websiteURL != "" {
					s.settingsExternalLinkButton(c, a, "settings-modal-website", "官网", view.websiteURL)
				}
			})
			ui.Scroll(c).Key("settings-modal-scroll").TrackScroll(view.scroll).FillWidth().Grow(1).MinHeight(0).Children(func() {
				ui.Column(c).FillWidth().MinWidth(0).Gap(sectionGap).Children(view.body)
			})
			footer := settingsModalFooter{}
			if view.footer != nil {
				footer = view.footer()
			}
			if footer.primaryLabel == "" && footer.cancelLabel == "" {
				footer.primaryLabel = "关闭"
				footer.primary = dismiss
			}
			if s.settingsModalID != licensesModalID && s.toolError != "" {
				ui.Text(c, s.toolError).FillWidth().MinWidth(0).FontSize(a.fonts.caption).
					TextColor(a.theme.Danger).Role(ui.RoleStatus)
			}
			sectionLine(c, a)
			ui.Row(c).FillWidth().MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Row(c).Grow(1).Basis(0).MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
					if footer.testConnection != nil {
						modalFooterButton(c, a, "测试连接", footer.testDisabled, footer.testConnection, false)
					}
					ui.Row(c).Grow(1).Basis(0).MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
						if footer.statusSucceeded {
							s.settingsReadyMark(c, a, "")
						}
						if footer.status != "" {
							color := a.theme.TextMuted
							if footer.statusFailed {
								color = a.theme.Danger
							}
							status := ui.Text(c, footer.status).FontSize(a.fonts.caption).TextColor(color).
								Shrink(1).MinWidth(0).SingleLine().Role(ui.RoleStatus)
							if footer.statusFailed {
								status.Tooltip(footer.status)
							}
						}
					})
					if footer.auxiliaryLabel != "" {
						modalFooterButton(c, a, footer.auxiliaryLabel, footer.auxiliaryDisabled, footer.auxiliary, false)
					}
				})
				ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
					if footer.cancelLabel != "" {
						modalFooterButton(c, a, footer.cancelLabel, footer.cancelDisabled, footer.cancel, false)
					}
					if footer.primaryLabel != "" {
						modalFooterButton(c, a, footer.primaryLabel, footer.primaryDisabled, footer.primary, footer.primaryLabel == "关闭")
					}
				})
			})
		})
	})
	if dialog.Dismissed() {
		dismiss()
	}
}

func (s *shell) settingsExternalLinkButton(c *ui.Context, a appearance, key, label, url string) ui.Element {
	button := ui.ButtonBase(c).Key(key).Role(ui.RoleLink).Label(label).
		Shrink(0).MinHeight(controlHeight).Padding(0, spaceXS).Gap(spaceXS).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).FocusRing(false)
	if button.FocusVisible() {
		button.Border(lineWidth, a.theme.Focus)
	}
	color := a.theme.TextMuted
	if button.Hovered() || button.Pressed() {
		color = a.theme.Text
	}
	button.Children(func() {
		ui.Text(c, label).SingleLine().FontSize(a.fonts.caption).TextColor(color)
		var symbol *ui.Bitmap
		if s.window != nil {
			symbol = s.systemSymbol("arrow.up.right", a.theme.Dark, accessoryIconSize)
		} else if s.navigationSymbols != nil {
			symbol = s.navigationSymbols[symbolKey{name: "arrow.up.right", dark: a.theme.Dark, size: accessoryIconSize}]
		}
		if symbol != nil {
			ui.Image(c, symbol).Width(accessoryIconSize).Height(accessoryIconSize).Fit(ui.Contain).Shrink(0)
		} else {
			ui.Text(c, "↗").FontSize(a.fonts.caption).TextColor(color).Shrink(0)
		}
	})
	if button.Clicked() {
		_ = mygo.Shell.OpenExternal(url)
		c.Invalidate()
	}
	return button
}

func modalFooterButton(c *ui.Context, a appearance, label string, disabled bool, action func(), close bool) {
	button := appButton(c, a, label, disabled).Padding(controlInset, spaceSM).Shrink(0).Label(label)
	if close {
		button.Label("关闭弹窗")
	}
	if button.Clicked() && !disabled {
		if action != nil {
			action()
		}
		c.Invalidate()
	}
}

func (s *shell) openSettingsModal(id string) {
	if id == "" || s.closing {
		return
	}
	if s.settingsModalID != id {
		s.clearOpenAISpeechDraft()
	}
	s.closePreferencesForm()
	s.offlineFilesExpanded = false
	s.licenses = nil
	if id == licensesModalID {
		resources, _ := mygo.App.Path(mygo.PathResources)
		s.licenses = newLicenseModal(resources)
	}
	s.settingsModalID = id
	if s.window != nil {
		s.window.Invalidate()
	}
}

func (s *shell) openKeyboardSettings() { s.openKeyboardSettingsFor(false) }

func (s *shell) openKeyboardSettingsFor(onboarding bool) {
	if s.closing {
		return
	}
	s.endShortcutRecording()
	s.keyboardModal.sequence++
	sequence := s.keyboardModal.sequence
	s.toolError = ""
	s.keyboardModal = keyboardSettingsModalSnapshot{sequence: sequence, onboarding: onboarding, loading: s.window != nil || s.onboarding.window != nil}
	s.openSettingsModal(keyboardSettingsModalID)
	s.invalidateOnboardingWindow()
	if s.keyboardModal.loading {
		s.readKeyboardSettingsModal(sequence)
	}
}

func (s *shell) closeSettingsModal() {
	if s.settingsModalID == "" {
		return
	}
	modalID := s.settingsModalID
	if modalID == keyboardSettingsModalID {
		s.toolError = ""
		s.keyboardModal = keyboardSettingsModalSnapshot{sequence: s.keyboardModal.sequence + 1}
		s.invalidateOnboardingWindow()
	}
	s.licenses = nil
	s.settingsModalID = ""
	s.deviceConnectionModalProfileID = ""
	if strings.HasPrefix(modalID, "cloud/") {
		s.clearOpenAISpeechDraft()
	}
	if s.window != nil {
		s.window.Invalidate()
	}
	if s.page == pageGeneral {
		s.syncPreferencesForm()
	}
}

func (s *shell) voiceToolByID(id string) *voiceTool {
	for _, tool := range s.tools {
		if tool != nil && tool.id == id {
			return tool
		}
	}
	return nil
}

func (s *shell) modalVoiceTool(id string) *voiceTool {
	tool := s.selectedVoiceTool()
	if tool == nil || !tool.active {
		return nil
	}
	switch tool.id {
	case openAISpeechToolID:
		if !strings.HasPrefix(id, "cloud/") || id != "cloud/"+s.currentCloudProvider().vendor().key {
			return nil
		}
	case localASRToolID:
		if tool.snapshot.ModelID == "" || id != "offline/"+tool.snapshot.ModelID {
			return nil
		}
	case appleSpeechToolID:
		if id != "apple-speech" {
			return nil
		}
	default:
		if id != "tool/"+tool.id {
			return nil
		}
	}
	return tool
}

func (s *shell) renderSettingsModal(c *ui.Context, a appearance) {
	id := s.settingsModalID
	if id == "" {
		return
	}
	view := s.settingsModalContent(c, a, id)
	if view.title == "" || view.body == nil {
		s.settingsModalID = ""
		return
	}
	if tool := s.modalVoiceTool(id); tool != nil {
		body := view.body
		view.body = func() {
			body()
			busy := s.speechConfigurationBusy() || s.cloudSpeechSaving || s.toolLoadFailed || tool.busy
			catalogAction(c, a, "停用语音", "停用语音", busy, func() {
				if err := s.setVoiceToolEnabled(tool, false); err != nil {
					s.toolError = "无法停用语音"
					return
				}
				s.closeSettingsModal()
				if tool.id == localASRToolID {
					s.inspectOfflineModels()
				}
			})
		}
	}
	s.settingsModal(c, a, view, s.closeSettingsModal)
}

func (s *shell) settingsModalContent(c *ui.Context, a appearance, id string) settingsModalView {
	switch {
	case id == licensesModalID:
		if s.licenses == nil {
			return settingsModalView{}
		}
		return settingsModalView{
			title: licensesTitle, fallback: "doc.text", scroll: &s.licenses.scroll,
			body: func() { s.licenseDetails(c, a) },
		}
	case id == deviceConnectionModalID:
		profileID := s.deviceConnectionModalProfileID
		artwork := ""
		for _, plugin := range s.deviceProfiles {
			if plugin.Profile.ID == profileID {
				artwork = plugin.BrandArtwork
				break
			}
		}
		return settingsModalView{
			title: "设备连接指引", artwork: artwork, fallback: "waveform",
			body: func() { s.deviceSettingsForProfile(c, a, profileID) },
		}
	case id == keyboardSettingsModalID:
		return settingsModalView{
			title: "键盘设置", artwork: "keyboard-i2.svg", monochrome: true, fallback: "keyboard",
			body: func() { s.keyboardSettingsDetails(c, a) },
		}
	case strings.HasPrefix(id, "cloud/"):
		provider, ok := speechProviderByKey(strings.TrimPrefix(id, "cloud/"))
		if !ok {
			return settingsModalView{}
		}
		tool := s.cloudSpeechTool()
		return settingsModalView{
			title: provider.vendorLabel(), artwork: cloudProviderArtworkAsset(provider), fallback: "waveform",
			monochrome: provider == openAIProvider || provider == groqProvider || provider == elevenLabsProvider || provider == deepgramProvider,
			websiteURL: provider.websiteURL, body: func() {
				s.cloudProviderSettings(c, a, tool, provider)
			}, footer: func() settingsModalFooter {
				return s.openAISpeechSettingsFooter(tool, &provider)
			},
		}
	case id == "apple-speech":
		tool := s.voiceToolByID(appleSpeechToolID)
		return settingsModalView{
			title: "Apple 语音识别", fallback: "apple.logo", tool: tool,
			body: func() { s.appleSpeechSettings(c, a, tool) },
		}
	case strings.HasPrefix(id, "offline/"):
		modelID := strings.TrimPrefix(id, "offline/")
		tool := s.voiceToolByID(localASRToolID)
		model := voicetoolModelChoice(tool, modelID)
		asset := localASRModelArtworkAsset(model)
		title := model.Name
		if title == "" {
			title = modelID
		}
		return settingsModalView{
			title: title, artwork: asset, fallback: "waveform", monochrome: asset == "openai.svg", tool: tool,
			body: func() { s.localASRModelSettings(c, a, tool, modelID) },
		}
	case strings.HasPrefix(id, "tool/"):
		tool := s.voiceToolByID(strings.TrimPrefix(id, "tool/"))
		if tool == nil {
			return settingsModalView{}
		}
		return settingsModalView{
			title: tool.name + " 详情", tool: tool,
			body: func() { s.externalToolDetails(c, a, tool) },
		}
	default:
		return settingsModalView{}
	}
}

func voicetoolModelChoice(tool *voiceTool, id string) voicetools.ModelChoice {
	if tool != nil {
		for _, model := range tool.snapshot.Models {
			if model.ID == id {
				return model
			}
		}
	}
	if recommendation, ok := localasr.RecommendedModel(id); ok {
		return voicetools.ModelChoice{ID: recommendation.ID, Name: recommendation.Name}
	}
	return voicetools.ModelChoice{ID: id, Name: id}
}

func (s *shell) openAISpeechSettingsFooter(tool *voiceTool, requested *speechProvider) settingsModalFooter {
	draft := s.openAISpeechDraft
	if tool == nil || draft == nil {
		return settingsModalFooter{}
	}
	busy := tool.busy || s.toolLoadFailed || s.speechConfigurationBusy() || s.cloudSpeechSaving
	testing := draft.probe != nil
	changed := draft.editing != draft.original
	credentialEdited := draft.key != "" || draft.credentials != (volcasr.Credentials{})
	stored := cloudSpeechCredentialStored(tool, draft, requested != nil, s.cloudProviderStatuses)
	status, failed, succeeded := draft.probeFeedback(stored)
	footer := settingsModalFooter{
		testDisabled: testing || busy, testConnection: func() { s.testCloudSpeechConnection(draft) },
		status: status, statusFailed: failed, statusSucceeded: succeeded,
		cancelLabel: "取消", cancel: func() {
			s.clearOpenAISpeechDraft()
			s.toolError = ""
			s.closeSettingsModal()
		},
		primaryLabel: "保存", primaryDisabled: busy || testing || (!changed && !credentialEdited),
		primary: func() { s.updateCloudSpeech(tool, draft, false) },
	}
	if stored {
		footer.auxiliaryLabel = "移除凭据"
		footer.auxiliaryDisabled = busy || testing || changed || credentialEdited
		footer.auxiliary = func() { s.updateCloudSpeech(tool, draft, true) }
	}
	return footer
}

func (s *shell) settingsModalError(c *ui.Context, a appearance, message string) {
	if message != "" {
		ui.Text(c, message).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
	}
}
