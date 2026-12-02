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

func (s *shell) nativePreferencesState() nativeprefs.State {
	p := &s.preferencesState
	if !p.loginLoaded {
		p.loginEnabled = mygo.App.OpenAtLogin()
		p.loginLoaded = true
	}
	errorText := p.errorText
	if p.loginError != "" {
		errorText = p.loginError
	}
	a := appAppearance(mygo.Theme.IsDark(), p.value.TextSize)
	presentationIndex, _ := voicePresentationIndex(p.value.VoicePresentation)
	permissions := s.snapshot
	if s.guideWindow == nil || !s.guideWindow.IsVisible() {
		permissions = s.readPermissionGuideSnapshot()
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
	return nativeprefs.State{
		Login: p.loginEnabled, Dock: p.value.ShowInDock, VoicePresentation: presentationIndex,
		ShowLiveText: p.value.ShowLiveText, LiveTextSupported: liveTextSupported, LiveTextStatus: liveTextStatus,
		OnlyShowMiMacVoicePrompt: p.value.OnlyShowMiMacVoicePrompt,
		KeepDictationText:        p.value.KeepDictationText, KeepDictationAudio: p.value.KeepDictationAudio,
		CopyDictationToClipboard: p.value.CopyDictationToClipboard,
		LocalCaptionFallback:     p.value.LocalCaptionFallback, CanUseLocalCaptions: canSupplement,
		VoicePromptTools:   s.voicePromptToolNames(),
		DotAtBottom:        p.value.DotAtBottom,
		DotSaturation:      p.value.effectiveDotSaturation(),
		DotRecordingWidth:  dotDims.RecordingWidth,
		DotProcessingWidth: dotDims.ProcessingWidth,
		DotHeight:          dotDims.Height,
		Appearance:         string(p.value.Appearance), Dark: mygo.Theme.IsDark(),
		Disabled: p.loadFailed, Error: errorText, TextSize: p.value.TextSize,
		BodySize: float64(a.fonts.body), CaptionSize: float64(a.fonts.caption), Permissions: generalPermissionRows(permissions),
		ScrollEdgeHeight: float64(settingsScrollEdgeHeight),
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

func generalPermissionRows(snapshot permissionGuideSnapshot) []nativeprefs.PermissionRow {
	rows := make([]nativeprefs.PermissionRow, 0, len(snapshot.rows))
	for _, row := range snapshot.rows {
		rows = append(rows, nativeprefs.PermissionRow{
			ID: int32(row.id), Title: row.title, Status: permissionGuideAccessLabel(row.access), Granted: row.access == permissionGuideGranted,
		})
	}
	return rows
}

func (s *shell) syncGeneralControls() {
	if s.closing || s.preferencesWindow == nil || s.preferencesPage != pageGeneral {
		s.closeGeneralControls()
		return
	}
	state := s.nativePreferencesState()
	if s.generalControls != nil {
		if err := s.generalControls.Update(state); err != nil {
			s.report.Error = fmt.Sprintf("preferences: %v", err)
			s.closeGeneralControls()
			s.preferencesState.errorText = "通用设置暂不可用"
			s.preferencesWindow.Invalidate()
		}
		return
	}
	callbacks := nativeprefs.Callbacks{
		KeepDictationText:        func(on bool) { s.setHistoryRetention(false, on); s.syncGeneralControls() },
		KeepDictationAudio:       func(on bool) { s.setHistoryRetention(true, on); s.syncGeneralControls() },
		CopyDictationToClipboard: func(on bool) { _ = s.applyCopyDictationToClipboard(on); s.syncGeneralControls() },
		TextSize:                 func(size int) { _ = s.applyTextSizePreference(size); s.syncGeneralControls() },
		Login: func(enabled bool) {
			_ = s.applyLoginAtStartup(enabled)
			s.preferencesState.loginEnabled = mygo.App.OpenAtLogin()
			s.syncGeneralControls()
		},
		Dock: func(enabled bool) { _ = s.applyDockPreference(enabled); s.syncGeneralControls() },
		VoicePresentation: func(index int) {
			if mode, ok := voicePresentationModeForIndex(index); ok {
				_ = s.applyVoicePresentationPreference(mode)
			}
			s.syncGeneralControls()
		},
		ShowLiveText: func(enabled bool) {
			_ = s.applyLiveTextPreference(enabled)
			s.syncGeneralControls()
		},
		LocalCaptionFallback: func(enabled bool) {
			_ = s.applyLocalCaptionPreference(enabled)
			s.syncGeneralControls()
		},
		OnlyShowMiMacVoicePrompt: func(enabled bool) {
			_ = s.applyOnlyShowMiMacVoicePrompt(enabled)
			s.syncGeneralControls()
		},
		DotAtBottom: func(bottom bool) {
			_ = s.applyDotPlacement(bottom)
			s.syncGeneralControls()
		},
		DotSaturation: func(saturation float64) {
			_ = s.applyDotSaturation(saturation)
			s.syncGeneralControls()
		},
		DotSize: func(size int) {
			_ = s.applyDotSize(size)
			s.syncGeneralControls()
		},
		DotRecordingWidth: func(width int) {
			_ = s.applyDotRecordingWidth(width)
			s.syncGeneralControls()
		},
		DotProcessingWidth: func(width int) {
			_ = s.applyDotProcessingWidth(width)
			s.syncGeneralControls()
		},
		DotHeight: func(height int) {
			_ = s.applyDotHeight(height)
			s.syncGeneralControls()
		},
		Appearance: func(source string) {
			_ = s.applyAppearancePreference(mygo.ThemeSource(source))
			s.syncGeneralControls()
		},
		ManagePermissions: func(value int32) {
			id := permissionGuideID(value)
			if int32(id) != value {
				return
			}
			snapshot := s.readPermissionGuideSnapshot()
			if _, exists := permissionGuideAccessForID(snapshot, id); !exists {
				s.syncGeneralControls()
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
	s.generalControls, err = nativeprefs.New(s.preferencesWindow.NativeHandle(), nativeprefs.Layout{Top: float64(contentHeaderHeight - settingsScrollEdgeHeight)}, state, callbacks)
	if err != nil {
		s.report.Error = fmt.Sprintf("preferences: %v", err)
		s.preferencesState.errorText = "通用设置暂不可用"
	}
}

func (s *shell) closeGeneralControls() {
	if s.generalControls != nil {
		s.generalControls.Close()
		s.generalControls = nil
	}
}

func (s *shell) generalSettings(c *ui.Context, a appearance) {
	if s.generalControls == nil && s.preferencesState.errorText != "" {
		ui.Text(c, s.preferencesState.errorText).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
	}
}
