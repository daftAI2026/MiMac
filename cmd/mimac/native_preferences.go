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
	if nativePreferencesPageShowsPermissions(page) {
		permissions := s.snapshot
		if s.guideWindow == nil || !s.guideWindow.IsVisible() {
			permissions = s.readPermissionGuideSnapshot()
		}
		rows = nativePreferencesPermissionRows(page, permissions)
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
	return nativeprefs.State{
		Page:  page,
		Login: p.loginEnabled, Dock: p.value.ShowInDock, VoicePresentation: presentationIndex,
		HasEnabledExternalIME:    s.hasEnabledExternalIME(),
		FallbackProviders:        s.configuredFallbackProviderOptions(),
		SelectedFallbackProvider: s.selectedFallbackProvider(),
		CanFollowVoiceTool:       canFollowVoiceToolPrompt(tool),
		ShowLiveText:             p.value.ShowLiveText, LiveTextSupported: liveTextSupported, LiveTextStatus: liveTextStatus,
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
		ToolbarHeight:      float64(contentHeaderHeight),
		ToolbarBackground:  [3]uint8{a.theme.Background.R, a.theme.Background.G, a.theme.Background.B},
		ToolbarTint:        settingsHeaderTint,
		ToolbarLineWidth:   float64(lineWidth),
		ToolbarLineOpacity: lineOpacity,
		ToolbarLineFade:    settingsHeaderLineFade,
	}
}

func (s *shell) hasEnabledExternalIME() bool {
	for _, tool := range s.tools {
		if tool != nil && tool.active && (tool.requiredInputSource != nil || tool.voicePromptSuppressor != nil) {
			return true
		}
	}
	return false
}

func (s *shell) configuredFallbackProviderOptions() []nativeprefs.FallbackProviderOption {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return nil
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return nil
	}
	store, err := openAISpeechSecretStore()
	if err != nil {
		return nil
	}
	providers := settings.configuredFallbackProviders(filepath.Dir(path), store)
	options := make([]nativeprefs.FallbackProviderOption, 0, len(providers))
	for _, provider := range providers {
		options = append(options, nativeprefs.FallbackProviderOption{
			Key: provider.key, Label: provider.name,
		})
	}
	return options
}

func (s *shell) selectedFallbackProvider() string {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return ""
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return ""
	}
	selection, ok := settings.fallbackSelection(filepath.Dir(path))
	if !ok {
		return ""
	}
	return selection.provider.key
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
	rows := make([]nativeprefs.PermissionRow, 0, len(snapshot.rows))
	for _, row := range snapshot.rows {
		rows = append(rows, nativeprefs.PermissionRow{
			ID: int32(row.id), Title: row.title, Status: permissionGuideAccessLabel(row.access), Granted: row.access == permissionGuideGranted,
		})
	}
	return rows
}

func (s *shell) syncPreferencesForm() {
	if s.window == nil || !nativePreferencesFormVisible(s.page, s.settingsModalID != "", s.closing) {
		s.closePreferencesForm()
		return
	}
	page := nativeprefs.General
	state := s.nativePreferencesState(page, mygo.Theme.IsDark())
	if s.preferencesForm != nil {
		if err := s.preferencesForm.Update(state); err != nil {
			s.report.Error = fmt.Sprintf("preferences: %v", err)
			s.closePreferencesForm()
			s.preferencesState.errorText = "设置暂不可用"
			s.window.Invalidate()
		}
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
		LocalCaptionFallback: func(enabled bool) {
			_ = s.applyLocalCaptionPreference(enabled)
			s.syncPreferencesForm()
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
			id := permissionGuideID(value)
			if int32(id) != value {
				return
			}
			snapshot := s.readPermissionGuideSnapshot()
			if _, exists := permissionGuideAccessForID(snapshot, id); !exists {
				s.syncPreferencesForm()
				return
			}
			s.onboarding.permissionGuideOpened = false
			s.showPermissionGuideFor(id)
			if permissionGuideCanRestore(id, s.snapshot) {
				s.resumeID = id
			}
		},
		FallbackProvider: func(index int) {
			if index < 0 {
				return
			}
			options := s.configuredFallbackProviderOptions()
			key := ""
			if index > 0 {
				if index > len(options) {
					s.syncPreferencesForm()
					return
				}
				key = options[index-1].Key
			}
			path, err := hostDataPath(cloudSpeechSettingsFilename)
			if err == nil {
				_, err = setCloudSpeechFallbackProvider(path, key)
			}
			if err != nil {
				s.preferencesState.errorText = "无法更新输入法增强设置"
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
	}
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
