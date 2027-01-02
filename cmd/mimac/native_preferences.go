// [INPUT] MyGo settings state, permission-guide snapshots, and native callbacks.
// [OUTPUT] Native preference snapshots, explicit permission management, and scroll requests.
// [POS] MyGo-to-Swift settings bridge; MyGo owns persistence and page navigation. Update CLAUDE.md.
package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/adapters/applespeech"
	nativeprefs "mimac.local/mimac/internal/platform/preferences"
)

func (s *shell) nativePreferencesState(page nativeprefs.Page, dark bool) nativeprefs.State {
	p := &s.preferencesState
	if page == nativeprefs.General && !p.loginLoaded {
		p.loginEnabled = mygo.App.OpenAtLogin()
		p.loginLoaded = true
	}
	errorText := p.errorText
	if p.loginError != "" {
		errorText = p.loginError
	}
	a := appAppearance(dark, p.value.TextSize)
	tool := s.selectedVoiceTool()
	presentationIndex, _ := voicePresentationIndex(p.value.voicePresentationForTool(tool))
	rows := []nativeprefs.PermissionRow{}
	managePermissionID := int32(0)
	if nativePreferencesPageShowsPermissions(page) {
		permissions := s.snapshot
		if s.guideWindow == nil || !s.guideWindow.IsVisible() {
			permissions = s.readPermissionGuideSnapshot()
		}
		rows = nativePreferencesPermissionRows(page, permissions)
		managePermissionID = preferencesPermissionActionID(permissions)
	}
	liveTextSupported, liveTextStatus := voiceToolLiveTextSetting(tool)
	canSupplement := voiceToolUsesNativeMarkedText(tool)
	if canSupplement && p.value.ShowLiveText && p.value.LocalCaptionFallback && s.audioSession != nil && s.audioSession.toolID == tool.id {
		liveTextStatus = ""
		if last := s.audioSession.localCaption.Load(); last != nil {
			if err := last.reader.Err(); errors.Is(err, applespeech.ErrAssetsUnavailable) || errors.Is(err, applecaptions.ErrLocaleNotInstalled) {
				liveTextStatus = "请在 Apple 语音识别中安装所选语言的模型。"
			} else if err != nil {
				liveTextStatus = "本次本机字幕未能启动。"
			}
		}
	}
	lineOpacity := float64(settingsHeaderLineLight)
	if a.theme.Dark {
		lineOpacity = settingsHeaderLineDark
	}
	fallbackProviders, selectedFallbackProvider := s.nativeFallbackProviderState()
	offlineComponentsAvailable := false
	if page == nativeprefs.General {
		offlineComponentsAvailable = s.hasOfflineComponents()
	}
	canManageVocabulary, canManageOfflineComponents := nativePreferencesRecognitionManagerVisibility(
		page, s.vocabulary != nil, offlineComponentsAvailable,
	)
	model, note, on, busy := s.languageModels.dictationPreference()
	return nativeprefs.State{
		DictationPolishProblem: s.languageModels != nil && s.languageModels.speechError != "",
		DictationPolish:        on, DictationModels: s.languageModels.speechModels(), SelectedDictationModel: model, DictationPolishNote: note, DictationPolishBusy: busy,
		Page:  page,
		Login: p.loginEnabled, Dock: p.value.ShowInDock, VoicePresentation: presentationIndex,
		HasEnabledExternalIME:      s.hasEnabledExternalIME(),
		AutomaticDictationFallback: !p.value.DisableDictationFallback,
		FallbackProviders:          fallbackProviders,
		SelectedFallbackProvider:   selectedFallbackProvider,
		CleanupEnabled:             p.value.CleanupEnabled,
		CleanupSpacing:             p.value.CleanupSpacing,
		CleanupFilenames:           p.value.CleanupFilenames,
		EarlyLocalPieces:           p.value.EarlyLocalPieces,
		CanManageVocabulary:        canManageVocabulary,
		CanManageOfflineComponents: canManageOfflineComponents,
		CanFollowVoiceTool:         canFollowVoiceToolPrompt(tool),
		ShowLiveText:               p.value.ShowLiveText, LiveTextSupported: liveTextSupported, LiveTextStatus: liveTextStatus,
		OnlyShowMiMacVoicePrompt: p.value.OnlyShowMiMacVoicePrompt,
		KeepDictationText:        p.value.KeepDictationText, KeepDictationAudio: p.value.KeepDictationAudio,
		CopyDictationToClipboard: p.value.CopyDictationToClipboard,
		ExperimentalIMECapture:   p.value.ExperimentalIMECapture,
		LocalCaptionFallback:     p.value.LocalCaptionFallback, CanUseLocalCaptions: canSupplement,
		VoicePromptTools: s.voicePromptToolNames(),
		DotAtBottom:      p.value.DotAtBottom,
		Appearance:       string(p.value.Appearance), Dark: dark,
		Disabled: p.loadFailed, Error: errorText, TextSize: p.value.TextSize,
		BodySize: float64(a.fonts.body), CaptionSize: float64(a.fonts.caption), Permissions: rows,
		PermissionScrollRequest: nativePreferencesPermissionScrollRequest(s.permissionScrollRequest, s.permissionScrollApplied),
		ManagePermissionID:      managePermissionID,
		ToolbarHeight:           float64(contentHeaderHeight),
		ToolbarBlurRadius:       settingsHeaderBlurRadius,
		ToolbarBackground:       [3]uint8{a.theme.Background.R, a.theme.Background.G, a.theme.Background.B},
		ToolbarTint:             settingsHeaderTint,
		ToolbarLineWidth:        float64(lineWidth),
		ToolbarLineOpacity:      lineOpacity,
		ToolbarLineFade:         settingsHeaderLineFade,
	}
}

func nativePreferencesRecognitionManagerVisibility(page nativeprefs.Page, hasVocabulary, hasOfflineComponents bool) (bool, bool) {
	if page != nativeprefs.General {
		return false, false
	}
	return hasVocabulary, hasOfflineComponents
}

func (s *shell) hasEnabledExternalIME() bool {
	tool := s.selectedVoiceTool()
	return tool != nil && tool.active && (tool.requiredInputSource != nil || tool.voicePromptSuppressor != nil)
}

// Picker order matches the saved section in the language plugin catalog.
func (d *languagePanel) speechModels() []nativeprefs.DictationModelOption {
	if d == nil || d.loadErr != nil {
		return nil
	}
	choices := make([]nativeprefs.DictationModelOption, 0, len(d.selection.Models))
	counts := map[string]int{}
	add := func(p languageProvider) {
		model := d.selection.Models[p.id]
		if model == "" {
			return
		}
		label := p.label(model)
		if p.connection.ID != "" || !strings.HasPrefix(strings.ToLower(label), strings.ToLower(p.name)) {
			label += "（" + p.name + "）"
		}
		counts[label]++
		if count := counts[label]; count > 1 {
			label += fmt.Sprintf(" %d", count)
		}
		choices = append(choices, nativeprefs.DictationModelOption{Key: p.id, Label: label})
	}
	for _, p := range languageProviders {
		add(p)
	}
	for _, c := range d.selection.Connections {
		add(c.provider())
	}
	return choices
}

func (s *shell) configuredFallbackProviderOptions() []nativeprefs.FallbackProviderOption {
	providers := recordedCloudProviders()
	return nativeFallbackProviderOptions(providers)
}

func (s *shell) nativeFallbackProviderState() ([]nativeprefs.FallbackProviderOption, string) {
	providers := recordedCloudProviders()
	return nativeFallbackProviderOptions(providers), s.selectedFallbackProviderFrom(providers)
}

func nativeFallbackProviderOptions(providers []recordedProvider) []nativeprefs.FallbackProviderOption {
	options := make([]nativeprefs.FallbackProviderOption, 0, len(providers))
	for _, provider := range providers {
		if provider.kind != recordedCloudKind || provider.modes&fallbackMode == 0 || provider.key == "" || provider.name == "" {
			continue
		}
		options = append(options, nativeprefs.FallbackProviderOption{Key: provider.key, Label: provider.name})
	}
	return options
}

func (s *shell) selectedFallbackProviderFrom(providers []recordedProvider) string {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return ""
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return ""
	}
	selection, ok := settings.fallbackSelection(filepath.Dir(path))
	if ok {
		for _, provider := range providers {
			if provider.key == selection.provider.key && provider.modes&fallbackMode != 0 {
				return provider.key
			}
		}
	}
	return appleSpeechToolID
}

func (s *shell) voicePromptToolNames() string {
	var names []string
	for _, tool := range s.tools {
		if tool != nil && tool.active && s.voicePluginVisible(tool) && tool.voicePromptSuppressor != nil && tool.voicePromptBundleID != "" {
			names = append(names, tool.name)
		}
	}
	return strings.Join(names, "、")
}

func nativePreferencesPageShowsPermissions(page nativeprefs.Page) bool {
	return page == nativeprefs.General || page == nativeprefs.Permissions
}

func nativePreferencesPermissionRows(page nativeprefs.Page, snapshot permissionGuideSnapshot) []nativeprefs.PermissionRow {
	if !nativePreferencesPageShowsPermissions(page) {
		return nil
	}
	return preferencesPermissionRows(snapshot)
}

func preferencesPermissionRows(snapshot permissionGuideSnapshot) []nativeprefs.PermissionRow {
	// General shows only the binary authorization state; the guide retains the
	// detailed denied, restricted, and unavailable states.
	rows := make([]nativeprefs.PermissionRow, 0, len(snapshot.rows))
	for _, row := range snapshot.rows {
		granted := row.access == permissionGuideGranted
		status := "未授权"
		if granted {
			status = "已授权"
		}
		rows = append(rows, nativeprefs.PermissionRow{
			ID: int32(row.id), Title: row.title, Status: status, Granted: granted,
		})
	}
	return rows
}

// preferencesPermissionActionID sends the General settings action to the
// first permission that is not confirmed granted. Zero preserves the guide's
// default overview when every available permission is granted.
func preferencesPermissionActionID(snapshot permissionGuideSnapshot) int32 {
	for _, row := range snapshot.rows {
		if row.access != permissionGuideGranted {
			return int32(row.id)
		}
	}
	return 0
}

func preferencesPermissionActionTarget(value int32, snapshot permissionGuideSnapshot) (permissionGuideID, bool) {
	if value != 0 {
		id := permissionGuideID(value)
		if int32(id) != value {
			return 0, false
		}
		access, exists := permissionGuideAccessForID(snapshot, id)
		if !exists {
			return 0, false
		}
		if access != permissionGuideGranted {
			return id, true
		}
	}
	for _, row := range snapshot.rows {
		if row.access != permissionGuideGranted {
			return row.id, true
		}
	}
	return 0, true
}

func nativePreferencesPermissionScrollRequest(request, applied uint64) uint64 {
	if request > applied {
		return request
	}
	return 0
}

// consumeNativePreferencesPermissionScrollRequest is called only after the
// native view accepted a state update, so failed attachment can retry later.
func (s *shell) consumeNativePreferencesPermissionScrollRequest(request uint64) {
	if request > s.permissionScrollApplied && request <= s.permissionScrollRequest {
		s.permissionScrollApplied = request
	}
}

// The attached modal owns input. Keep its General form mounted behind it
// so the user's scroll position survives opening and dismissing the sheet.
func generalSpeechSheet(id string) bool {
	return id == vocabularyModalID || id == offlineComponentsModalID
}

func (s *shell) syncPreferencesForm() {
	obscured := s.settingsModalID != "" && !s.settingsModalFromOnboarding && !generalSpeechSheet(s.settingsModalID)
	if s.window == nil || !nativePreferencesFormVisible(s.page, obscured, s.closing) {
		s.closePreferencesForm()
		return
	}
	s.ensureOfflineCatalog(s.voiceToolByID(localASRToolID))
	page := nativeprefs.General
	state := s.nativePreferencesState(page, mygo.Theme.IsDark())
	if s.preferencesForm != nil {
		if err := s.preferencesForm.Update(state); err != nil {
			s.report.Error = fmt.Sprintf("preferences: %v", err)
			s.closePreferencesForm()
			s.preferencesState.errorText = "设置暂不可用"
			s.window.Invalidate()
			return
		}
		s.consumeNativePreferencesPermissionScrollRequest(state.PermissionScrollRequest)
		return
	}
	callbacks := nativeprefs.Callbacks{
		KeepDictationText:        func(on bool) { s.setHistoryRetention(false, on); s.syncPreferencesForm() },
		KeepDictationAudio:       func(on bool) { s.setHistoryRetention(true, on); s.syncPreferencesForm() },
		CopyDictationToClipboard: func(on bool) { _ = s.applyCopyDictationToClipboard(on); s.syncPreferencesForm() },
		TextSize:                 func(size int) { _ = s.applyTextSizePreference(size); s.syncPreferencesForm() },
		Login: func(enabled bool) {
			_ = s.applyLoginAtStartup(enabled)
			s.preferencesState.loginEnabled = mygo.App.OpenAtLogin()
			s.syncPreferencesForm()
		},
		Dock: func(enabled bool) { _ = s.applyDockPreference(enabled); s.syncPreferencesForm() },
		VoicePresentation: func(index int) {
			if mode, ok := voicePresentationModeForIndex(index); ok {
				_ = s.applyVoicePresentationPreference(mode)
			}
			s.syncPreferencesForm()
		},
		ShowLiveText: func(enabled bool) {
			_ = s.applyLiveTextPreference(enabled)
			s.syncPreferencesForm()
		},
		ExperimentalIMECapture: func(enabled bool) {
			next := s.preferencesState.value
			next.ExperimentalIMECapture = enabled
			_ = s.savePreferences(next)
			s.syncPreferencesForm()
		},
		AutomaticDictationFallback: func(enabled bool) {
			_ = s.applyAutomaticDictationFallback(enabled)
			s.syncPreferencesForm()
		},
		LocalCaptionFallback: func(enabled bool) {
			_ = s.applyLocalCaptionPreference(enabled)
			s.syncPreferencesForm()
		},
		DictationModel: func(option nativeprefs.DictationModelOption) {
			for _, saved := range s.languageModels.speechModels() {
				if option == saved {
					s.chooseDictationModel(option.Key, mygo.RunOnMain)
					return
				}
			}
			s.syncPreferencesForm()
		},
		ChooseLanguageModel: func() {
			if s.page == pageGeneral && s.settingsModalID == "" && s.languageModels != nil {
				s.pluginFilter = pluginCategoryLanguage
				s.navigate(pagePlugins)
			}
		},
		DictationPolish: func(on bool) { s.setDictationPolish(on, mygo.RunOnMain) },
		CleanupEnabled: func(enabled bool) {
			_ = s.applyCleanupEnabledPreference(enabled)
			s.syncPreferencesForm()
		},
		CleanupSpacing: func(enabled bool) {
			_ = s.applyCleanupSpacingPreference(enabled)
			s.syncPreferencesForm()
		},
		CleanupFilenames: func(enabled bool) {
			_ = s.applyCleanupFilenamesPreference(enabled)
			s.syncPreferencesForm()
		},
		EarlyLocalPieces: func(enabled bool) {
			_ = s.applyEarlyLocalPiecesPreference(enabled)
			s.syncPreferencesForm()
		},
		ManageVocabulary: func() {
			if s.page == pageGeneral && s.settingsModalID == "" && s.vocabulary != nil {
				s.openSettingsModal(vocabularyModalID)
			}
		},
		ManageOfflineComponents: func() {
			if s.page == pageGeneral && s.settingsModalID == "" && s.hasOfflineComponents() {
				s.openSettingsModal(offlineComponentsModalID)
			}
		},
		OnlyShowMiMacVoicePrompt: func(enabled bool) {
			_ = s.applyOnlyShowMiMacVoicePrompt(enabled)
			s.syncPreferencesForm()
		},
		DotAtBottom: func(bottom bool) {
			_ = s.applyDotPlacement(bottom)
			s.syncPreferencesForm()
		},
		Appearance: func(source string) {
			_ = s.applyAppearancePreference(mygo.ThemeSource(source))
			s.syncPreferencesForm()
		},
		ManagePermissions: func(value int32) {
			if s.page != pageGeneral {
				return
			}
			snapshot := s.readPermissionGuideSnapshot()
			id, ok := preferencesPermissionActionTarget(value, snapshot)
			if !ok {
				s.syncPreferencesForm()
				return
			}
			s.onboarding.permissionGuideOpened = false
			s.showPermissionGuideFor(id, permissionGuideAuthorization)
		},
		FallbackProvider: func(index int) {
			if index < 0 || s.cloudSpeechSaving {
				s.syncPreferencesForm()
				return
			}
			options := s.configuredFallbackProviderOptions()
			if index > len(options) || !s.preferencesForm.MatchesFallbackProviders(options) {
				s.syncPreferencesForm()
				return
			}
			key := appleSpeechToolID
			if index > 0 {
				key = options[index-1].Key
			}
			path, err := hostDataPath(cloudSpeechSettingsFilename)
			if err == nil {
				_, err = setCloudSpeechFallbackProvider(path, key)
			}
			if err != nil {
				s.preferencesState.errorText = "无法更新输入法增强设置"
			} else {
				s.cloudDisplay = nil
				s.stopAutomaticDictationFallback()
			}
			s.syncPreferencesForm()
		},
	}
	var err error
	s.preferencesForm, err = nativeprefs.New(s.window.NativeHandle(), nativeprefs.Layout{
		Left: float64(sidebarWidth + lineWidth),
	}, state, callbacks)
	if err != nil {
		s.report.Error = fmt.Sprintf("preferences: %v", err)
		s.preferencesState.errorText = "设置暂不可用"
		return
	}
	s.consumeNativePreferencesPermissionScrollRequest(state.PermissionScrollRequest)
}

func nativePreferencesFormVisible(page settingsPage, modalOpen, closing bool) bool {
	return page == pageGeneral && !modalOpen && !closing
}

func (s *shell) closePreferencesForm() {
	if s.preferencesForm != nil {
		s.preferencesForm.Close()
		s.preferencesForm = nil
	}
}

func (s *shell) preferencesFormFallback(c *ui.Context, a appearance) {
	if s.preferencesForm == nil && s.preferencesState.errorText != "" {
		ui.Text(c, s.preferencesState.errorText).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
	}
}
