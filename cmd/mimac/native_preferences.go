package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/adapters/applespeech"
	nativeprefs "mimac.local/mimac/internal/platform/preferences"
)

func (s *shell) nativePreferencesState(page nativeprefs.Page) nativeprefs.State {
	p := &s.preferencesState
	if page == nativeprefs.General && !p.loginLoaded {
		p.loginEnabled = mygo.App.OpenAtLogin()
		p.loginLoaded = true
	}
	errorText := p.errorText
	if p.loginError != "" {
		errorText = p.loginError
	}
	a := appAppearance(mygo.Theme.IsDark(), p.value.TextSize)
	presentationIndex, _ := voicePresentationIndex(p.value.VoicePresentation)
	rows := []nativeprefs.PermissionRow{}
	if page == nativeprefs.Permissions {
		permissions := s.snapshot
		if s.guideWindow == nil || !s.guideWindow.IsVisible() {
			permissions = s.readPermissionGuideSnapshot()
		}
		rows = preferencesPermissionRows(permissions)
	}
	tool := s.selectedVoiceTool()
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
	dotDims := p.value.effectiveDotDimensions()
	lineOpacity := float64(settingsHeaderLineLight)
	if a.theme.Dark {
		lineOpacity = settingsHeaderLineDark
	}
	return nativeprefs.State{
		Page:  page,
		Login: p.loginEnabled, Dock: p.value.ShowInDock, VoicePresentation: presentationIndex,
		ShowLiveText: p.value.ShowLiveText, LiveTextSupported: liveTextSupported, LiveTextStatus: liveTextStatus,
		OnlyShowMiMacVoicePrompt: p.value.OnlyShowMiMacVoicePrompt,
		KeepDictationText:        p.value.KeepDictationText, KeepDictationAudio: p.value.KeepDictationAudio,
		CopyDictationToClipboard: p.value.CopyDictationToClipboard,
		ExperimentalIMECapture:   p.value.ExperimentalIMECapture,
		LocalCaptionFallback:     p.value.LocalCaptionFallback, CanUseLocalCaptions: canSupplement,
		VoicePromptTools:   s.voicePromptToolNames(),
		DotAtBottom:        p.value.DotAtBottom,
		DotSaturation:      p.value.effectiveDotSaturation(),
		DotRecordingWidth:  dotDims.RecordingWidth,
		DotProcessingWidth: dotDims.ProcessingWidth,
		DotHeight:          dotDims.Height,
		Appearance:         string(p.value.Appearance), Dark: mygo.Theme.IsDark(),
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

func (s *shell) voicePromptToolNames() string {
	var names []string
	for _, tool := range s.tools {
		if tool != nil && s.voicePluginVisible(tool) && tool.voicePromptSuppressor != nil && tool.voicePromptBundleID != "" {
			names = append(names, tool.name)
		}
	}
	return strings.Join(names, "、")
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

func nativePreferencesPage(page settingsPage) nativeprefs.Page {
	switch page {
	case pageGeneral:
		return nativeprefs.General
	case pageDictation:
		return nativeprefs.Dictation
	case pagePermissions:
		return nativeprefs.Permissions
	default:
		return ""
	}
}

func (s *shell) syncPreferencesForm() {
	page := nativePreferencesPage(s.preferencesHistory.page)
	if s.closing || s.preferencesWindow == nil || page == "" {
		s.closePreferencesForm()
		return
	}
	state := s.nativePreferencesState(page)
	if s.preferencesForm != nil {
		if err := s.preferencesForm.Update(state); err != nil {
			s.report.Error = fmt.Sprintf("preferences: %v", err)
			s.closePreferencesForm()
			s.preferencesState.errorText = "设置暂不可用"
			s.preferencesWindow.Invalidate()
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
		DotSaturation: func(saturation float64) {
			_ = s.applyDotSaturation(saturation)
			s.syncPreferencesForm()
		},
		DotSize: func(size int) {
			_ = s.applyDotSize(size)
			s.syncPreferencesForm()
		},
		DotRecordingWidth: func(width int) {
			_ = s.applyDotRecordingWidth(width)
			s.syncPreferencesForm()
		},
		DotProcessingWidth: func(width int) {
			_ = s.applyDotProcessingWidth(width)
			s.syncPreferencesForm()
		},
		DotHeight: func(height int) {
			_ = s.applyDotHeight(height)
			s.syncPreferencesForm()
		},
		Appearance: func(source string) {
			_ = s.applyAppearancePreference(mygo.ThemeSource(source))
			s.syncPreferencesForm()
		},
		ManagePermissions: func(value int32) {
			if s.preferencesHistory.page != pagePermissions {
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
	}
	var err error
	s.preferencesForm, err = nativeprefs.New(s.preferencesWindow.NativeHandle(), nativeprefs.Layout{
		Left: float64(sidebarWidth + lineWidth),
	}, state, callbacks)
	if err != nil {
		s.report.Error = fmt.Sprintf("preferences: %v", err)
		s.preferencesState.errorText = "设置暂不可用"
	}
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
