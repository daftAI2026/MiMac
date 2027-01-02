// [INPUT] Plugin and device configuration views backed by the current shell state.
// [OUTPUT] Shared sheet content with a fixed glass header and footer.
// [POS] Shared settings dialog and per-opening state. Update CLAUDE.md with this contract.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
const vocabularyModalID = "personal-vocabulary"
const offlineComponentsModalID = "offline-components"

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
	testLabel         string
	testHint          string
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
	scroll := view.scroll
	if scroll == nil {
		if s.modalScroll == nil {
			s.modalScroll = &ui.ScrollState{}
		}
		scroll = s.modalScroll
	}
	s.settingsSheetView(c, a, view, scroll, dismiss)
}

// Align free-standing explanations with the labels inside adjacent groups.
func settingsSheetNote(c *ui.Context, a appearance, text string) {
	ui.Column(c).FillWidth().MinWidth(0).Padding(0, settingsRowInset).Children(func() {
		ui.Text(c, text).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).FillWidth().MinWidth(0)
	})
}

func (s *shell) settingsSheetView(c *ui.Context, a appearance, view settingsModalView, scroll *ui.ScrollState, dismiss func()) {
	c.OnWindowShortcut(ui.Cmd, ui.KeyW, dismiss)
	c.OnWindowShortcut(0, ui.KeyEscape, dismiss)
	panel := ui.Column(c).Width(modalWidth).Background(a.theme.Background).Role(ui.RoleDialog).Label(view.title)
	if s.sheet != nil {
		panel.FillHeight()
	} else {
		// A layout-only host can render the sheet independently of the parent frame.
		panel.Absolute().Top(0).Left(0).MaxHeight(windowHeight - contentHeaderHeight - settingsPaneInset)
	}
	panel.Children(func() {
		ui.Scroll(c).Grow(1).Key("settings-modal-scroll").TrackScroll(scroll).FillWidth().MinHeight(0).Shrink(1).
			Padding(modalHeaderHeight, settingsPaneInset, spaceLG).ScrollbarInsets(modalHeaderHeight, 0, 0).Children(func() {
			ui.Column(c).FillWidth().MinWidth(0).Gap(sectionGap).Children(view.body)
		})
		scrollingHeader(c, scroll, modalHeaderHeight, 0)
		header := ui.Row(c).Absolute().Left(0).Right(0).Top(0).Height(modalHeaderHeight).
			Padding(0, settingsPaneInset).AlignItems(ui.Center).Gap(spaceSM)
		header.Clicked() // Block clicks on rows scrolled behind the title.
		header.Children(func() {
			// The title's painted centre sits one point below its line box.
			ui.Box(c).Shrink(0).Translate(0, 1).Children(func() {
				s.pluginArtwork(c, a, view.artwork, view.fallback, view.monochrome, view.tool)
			})
			ui.Text(c, view.title).FontSize(a.fonts.title).FontWeight(600).TextColor(a.theme.Text).
				Grow(1).MinWidth(0).Role(ui.RoleHeading).Level(2)
			if view.websiteURL != "" {
				s.settingsExternalLinkButton(c, a, "settings-modal-website", "官网", view.websiteURL)
			}
		})
		sectionLine(c, a)
		ui.Column(c).FillWidth().Shrink(0).Padding(modalFooterInset, settingsPaneInset).Gap(spaceSM).Children(func() {
			s.modalActions(c, a, view, dismiss)
		})
	})
}

func (s *shell) modalActions(c *ui.Context, a appearance, view settingsModalView, dismiss func()) {
	footer := settingsModalFooter{}
	if view.footer != nil {
		footer = view.footer()
	}
	if footer.primaryLabel == "" && footer.cancelLabel == "" {
		footer.primaryLabel = "关闭"
		footer.primary = dismiss
	}
	if s.settingsModalID != licensesModalID && s.settingsModalID != privacyModalID && s.toolError != "" {
		ui.Text(c, s.toolError).FillWidth().MinWidth(0).FontSize(a.fonts.caption).
			TextColor(a.theme.Danger).Role(ui.RoleStatus)
	}
	ui.Row(c).FillWidth().MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
		ui.Row(c).Grow(1).Basis(0).MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
			if footer.testConnection != nil {
				label := footer.testLabel
				if label == "" {
					label = "测试连接"
				}
				test := modalFooterButton(c, a, label, footer.testDisabled, footer.testConnection, false)
				if footer.testHint != "" {
					test.Tooltip(footer.testHint)
				}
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

func modalFooterButton(c *ui.Context, a appearance, label string, disabled bool, action func(), close bool) ui.Element {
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
	return button
}

func (s *shell) openSettingsModal(id string) {
	s.beginSettingsModal(id, false, "")
}

func (s *shell) beginSettingsModal(id string, onboarding bool, profile string) {
	if id == "" || s.closing || s.modalSaving() || s.permissionGuideVisible() {
		return
	}
	if s.sheet != nil && s.settingsModalID == id && s.settingsModalFromOnboarding == onboarding && s.deviceConnectionModalProfileID == profile {
		return
	}
	s.closeSettingsModal()
	s.clearOpenAISpeechDraft()
	s.settingsModalID = id
	s.settingsModalFromOnboarding = onboarding
	if !onboarding && !generalSpeechSheet(id) {
		s.closePreferencesForm()
	}
	if id == deviceConnectionModalID {
		s.deviceConnectionModalProfileID = profile
	}
	if id == keyboardSettingsModalID {
		s.endShortcutRecording()
		s.toolError = ""
		s.keyboardModal = keyboardSettingsModalSnapshot{sequence: s.keyboardModal.sequence + 1}
		s.keyboardModal.loading = s.settingsModalParent(id) != nil
	}
	if id == vocabularyModalID {
		s.openVocabularyEditor()
	}
	s.beginLanguageSheet(id)
	switch id {
	case privacyModalID:
		resources, _ := mygo.App.Path(mygo.PathResources)
		s.privacy = readPrivacy(resources)
	case licensesModalID:
		resources, _ := mygo.App.Path(mygo.PathResources)
		s.licenses = newLicenseModal(resources)
	}
	s.queueSettingsSheet()
	if id == deviceConnectionModalID && s.sheet != nil {
		s.refreshBatteryForVisiblePage()
	}
	s.invalidateSettingsModal()
}

func (s *shell) openKeyboardSettings() { s.openKeyboardSettingsFor(false) }
func (s *shell) openKeyboardSettingsFor(onboarding bool) {
	s.beginSettingsModal(keyboardSettingsModalID, onboarding, "")
}

func (s *shell) releaseModalContent() {
	id := s.settingsModalID
	if id == "" {
		return
	}
	onboarding := s.settingsModalFromOnboarding
	s.settingsModalID = ""
	if id == vocabularyModalID {
		s.resetVocabularyEditor()
	}
	if strings.HasPrefix(id, languageModalPrefix) && s.languageModels != nil {
		s.languageModels.cancelProbe()
		s.languageModels.resetCatalog()
		s.languageModels.receipt = languageTestReceipt{}
		s.languageModels.connection = languageConnection{}
		s.languageModels.editing = languageProvider{}
		s.languageModels.draft, s.languageModels.model, s.toolError = "", "", ""
	}
	s.licenses = nil
	s.privacy = nil
	s.modalScroll = nil
	s.offlineFilesExpanded = false
	s.deviceConnectionModalProfileID = ""
	s.settingsModalFromOnboarding = false
	if id == keyboardSettingsModalID {
		s.toolError = ""
		s.keyboardModal = keyboardSettingsModalSnapshot{sequence: s.keyboardModal.sequence + 1}
	}
	if onboarding {
		s.invalidateOnboardingWindow()
	}
	if strings.HasPrefix(id, "cloud/") {
		s.clearOpenAISpeechDraft()
		s.toolError = ""
	}
	s.invalidateSettingsModal()
	if !onboarding && s.page == pageGeneral && s.window != nil && !s.window.IsDestroyed() && s.window.IsVisible() {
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
		s.closeSettingsModal()
		return
	}
	if tool := s.modalVoiceTool(id); tool != nil {
		stop := func() {
			if err := s.setVoiceToolEnabled(tool, false); err != nil {
				s.toolError = "无法停用语音"
				return
			}
			s.closeSettingsModal()
			if tool.id == localASRToolID {
				s.inspectOfflineModels()
			}
		}
		busy := s.speechConfigurationBusy() || s.cloudSpeechSaving || s.toolLoadFailed || tool.busy
		if tool.id == localASRToolID {
			view.footer = func() settingsModalFooter {
				return settingsModalFooter{auxiliaryLabel: "停用语音", auxiliaryDisabled: busy, auxiliary: stop}
			}
		} else {
			body := view.body
			view.body = func() { body(); catalogAction(c, a, "停用语音", "停用语音", busy, stop) }
		}
	}
	s.settingsModal(c, a, view, s.dismissSettingsModal)
}

func (s *shell) settingsModalContent(c *ui.Context, a appearance, id string) settingsModalView {
	switch {
	case s.languageModels != nil && s.languageModels.editing.id != "" && id == s.languageModels.editing.modal():
		return s.polishPluginSettings(c, a)
	case id == vocabularyModalID:
		return settingsModalView{title: "个人热词", fallback: "text.book.closed", body: func() { s.vocabularySettings(c, a) }, footer: s.vocabularyFooter}
	case id == offlineComponentsModalID:
		return settingsModalView{title: "识别组件", fallback: "waveform", body: func() { s.offlineComponents(c, a) }}
	case id == privacyModalID:
		return settingsModalView{title: privacyTitle, fallback: "hand.raised", body: func() { s.privacyDetails(c, a) }}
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
		cancelLabel: "取消", cancelDisabled: s.cloudSpeechSaving, cancel: s.dismissSettingsModal,
		primaryLabel: "保存", primaryDisabled: busy || testing || (!changed && !credentialEdited),
		primary: func() { s.updateCloudSpeech(tool, draft, false) },
	}
	if draft.editing.provider.qwenStream() {
		footer.testHint = "只测试 WebSocket 握手，不发送录音或热词。"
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
