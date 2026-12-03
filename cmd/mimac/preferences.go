package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/platform/dotscope"
)

const preferencesVersion = 2
const legacyPreferencesVersion = 1

type voicePresentationMode string

const (
	voicePresentationMiMacSphere voicePresentationMode = "mimac-sphere"
	voicePresentationDotBar      voicePresentationMode = "dot-bar"
	voicePresentationFollowTool  voicePresentationMode = "follow-tool"
)

type hostPreferences struct {
	Version    int  `json:"version"`
	ShowInDock bool `json:"show_in_dock"`
	// VoicePresentation is the native-prompt choice and the seed for legacy files.
	VoicePresentation        voicePresentationMode `json:"voice_presentation"`
	DirectVoicePresentation  voicePresentationMode `json:"voice_presentation_direct,omitempty"`
	ShowLiveText             bool                  `json:"show_live_text,omitempty"`
	ExperimentalIMECapture   bool                  `json:"experimental_ime_capture,omitempty"`
	LocalCaptionFallback     bool                  `json:"local_caption_fallback,omitempty"`
	KeepDictationText        bool                  `json:"keep_dictation_text"`
	KeepDictationAudio       bool                  `json:"keep_dictation_audio"`
	CopyDictationToClipboard bool                  `json:"copy_dictation_to_clipboard,omitempty"`
	DotAtBottom              bool                  `json:"dot_at_bottom,omitempty"`
	DotSaturationSet         bool                  `json:"-"`
	DotSaturation            float64               `json:"-"`
	DotRecordingWidth        int                   `json:"dot_recording_width,omitempty"`
	DotProcessingWidth       int                   `json:"dot_processing_width,omitempty"`
	DotHeight                int                   `json:"dot_height,omitempty"`
	OnlyShowMiMacVoicePrompt bool                  `json:"hide_doubao_bar,omitempty"`
	Appearance               mygo.ThemeSource      `json:"appearance"`
	TextSize                 int                   `json:"text_size,omitempty"`
}

func (p hostPreferences) MarshalJSON() ([]byte, error) {
	type alias hostPreferences
	out := struct {
		alias
		DotSaturation *float64 `json:"dot_saturation,omitempty"`
	}{alias: alias(p)}
	if p.DotSaturationSet {
		sat := p.DotSaturation
		out.DotSaturation = &sat
	}
	return json.Marshal(out)
}

type preferencesState struct {
	value        hostPreferences
	path         string
	loadFailed   bool
	errorText    string
	loginError   string
	loginLoaded  bool
	loginEnabled bool
}

type preferencesDocument struct {
	Version                  int                    `json:"version"`
	ShowInDock               *bool                  `json:"show_in_dock"`
	ShowVoiceOverlay         *bool                  `json:"show_voice_overlay"`
	VoicePresentation        *voicePresentationMode `json:"voice_presentation"`
	DirectVoicePresentation  voicePresentationMode  `json:"voice_presentation_direct"`
	ShowLiveText             *bool                  `json:"show_live_text"`
	ExperimentalIMECapture   bool                   `json:"experimental_ime_capture,omitempty"`
	LocalCaptionFallback     bool                   `json:"local_caption_fallback"`
	KeepDictationText        bool                   `json:"keep_dictation_text"`
	KeepDictationAudio       bool                   `json:"keep_dictation_audio"`
	CopyDictationToClipboard bool                   `json:"copy_dictation_to_clipboard"`
	DotAtBottom              bool                   `json:"dot_at_bottom"`
	DotColor                 *int                   `json:"dot_color"`
	DotSaturation            *float64               `json:"dot_saturation"`
	DotSize                  *int                   `json:"dot_size"`
	DotRecordingWidth        *int                   `json:"dot_recording_width"`
	DotProcessingWidth       *int                   `json:"dot_processing_width"`
	DotHeight                *int                   `json:"dot_height"`
	HideDoubaoBar            *bool                  `json:"hide_doubao_bar"`
	Appearance               *mygo.ThemeSource      `json:"appearance"`
	TextSize                 int                    `json:"text_size,omitempty"`
}

func defaultHostPreferences() hostPreferences {
	return hostPreferences{
		Version: preferencesVersion, VoicePresentation: voicePresentationMiMacSphere, DirectVoicePresentation: voicePresentationDotBar,
		Appearance: mygo.ThemeSystem, KeepDictationText: true, KeepDictationAudio: true,
	}
}

func hostPreferencesPath() (string, error) {
	return hostDataPath("preferences.json")
}

func readHostPreferences(path string) (hostPreferences, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultHostPreferences(), nil
	}
	if err != nil {
		return hostPreferences{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return hostPreferences{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16*1024 {
		return hostPreferences{}, errors.New("invalid preferences file")
	}
	data, err := io.ReadAll(io.LimitReader(f, 16*1024+1))
	if err != nil {
		return hostPreferences{}, err
	}
	if len(data) > 16*1024 {
		return hostPreferences{}, errors.New("preferences file too large")
	}

	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	// Earlier versions omitted false. Preserve the choices of an existing profile.
	var doc preferencesDocument
	if err := d.Decode(&doc); err != nil {
		return hostPreferences{}, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return hostPreferences{}, errors.New("trailing preferences data")
	}
	if doc.ShowInDock == nil {
		return hostPreferences{}, errors.New("unsupported preferences file")
	}
	appearance := mygo.ThemeSystem
	if doc.Appearance != nil {
		appearance = *doc.Appearance
	}
	voicePresentation := voicePresentationMiMacSphere
	showLiveText := false
	if doc.ShowLiveText != nil {
		showLiveText = *doc.ShowLiveText
	}
	onlyShowMiMacVoicePrompt := false
	if doc.HideDoubaoBar != nil {
		onlyShowMiMacVoicePrompt = *doc.HideDoubaoBar
	}
	switch doc.Version {
	case legacyPreferencesVersion:
		if doc.VoicePresentation != nil || doc.DirectVoicePresentation != "" {
			return hostPreferences{}, errors.New("unsupported preferences file")
		}
		if doc.ShowVoiceOverlay != nil && !*doc.ShowVoiceOverlay {
			voicePresentation = voicePresentationFollowTool
		}
	case preferencesVersion:
		if doc.VoicePresentation == nil || doc.ShowVoiceOverlay != nil {
			return hostPreferences{}, errors.New("unsupported preferences file")
		}
		voicePresentation = *doc.VoicePresentation
	default:
		return hostPreferences{}, errors.New("unsupported preferences file")
	}
	if !validVoicePresentationMode(voicePresentation) || !validDirectVoicePresentation(doc.DirectVoicePresentation) {
		return hostPreferences{}, errors.New("unsupported voice presentation preference")
	}
	if doc.DotColor != nil && !validDotColor(*doc.DotColor) {
		return hostPreferences{}, errors.New("unsupported dot color or size preference")
	}
	if doc.DotSaturation != nil && !validDotSaturation(*doc.DotSaturation) {
		return hostPreferences{}, errors.New("unsupported dot color or size preference")
	}
	if doc.DotSize != nil && !validDotSize(*doc.DotSize) {
		return hostPreferences{}, errors.New("unsupported dot color or size preference")
	}
	if (doc.DotRecordingWidth != nil && !validDotRecordingWidth(*doc.DotRecordingWidth)) ||
		(doc.DotProcessingWidth != nil && !validDotProcessingWidth(*doc.DotProcessingWidth)) ||
		(doc.DotHeight != nil && !validDotHeight(*doc.DotHeight)) {
		return hostPreferences{}, errors.New("unsupported dot color or size preference")
	}
	if !validAppearance(appearance) || !validTextSize(doc.TextSize) {
		return hostPreferences{}, errors.New("unsupported appearance preference")
	}
	result := hostPreferences{
		Version: preferencesVersion, ShowInDock: *doc.ShowInDock,
		VoicePresentation: voicePresentation, DirectVoicePresentation: doc.DirectVoicePresentation, ShowLiveText: showLiveText, LocalCaptionFallback: doc.LocalCaptionFallback, ExperimentalIMECapture: doc.ExperimentalIMECapture,
		KeepDictationText: doc.KeepDictationText, KeepDictationAudio: doc.KeepDictationAudio,
		CopyDictationToClipboard: doc.CopyDictationToClipboard,
		DotAtBottom:              doc.DotAtBottom,
		OnlyShowMiMacVoicePrompt: onlyShowMiMacVoicePrompt,
		Appearance:               appearance, TextSize: doc.TextSize,
	}
	if doc.DotSaturation != nil {
		result.setDotSaturation(*doc.DotSaturation)
	} else if doc.DotColor != nil {
		result.setDotSaturation(float64(dotColorSaturation(*doc.DotColor)))
	}
	dims := defaultVoiceDotDimensions()
	if doc.DotSize != nil {
		dims, _ = dotSizePresetDimensions(*doc.DotSize)
	}
	if doc.DotRecordingWidth != nil {
		dims.RecordingWidth = *doc.DotRecordingWidth
	}
	if doc.DotProcessingWidth != nil {
		dims.ProcessingWidth = *doc.DotProcessingWidth
	}
	if doc.DotHeight != nil {
		dims.Height = *doc.DotHeight
	}
	result.setDotDimensions(dims)
	return result, nil
}

func saveHostPreferences(path string, value hostPreferences) error {
	if value.Version != preferencesVersion {
		return errors.New("unsupported preferences version")
	}
	if !validVoicePresentationMode(value.VoicePresentation) || !validDirectVoicePresentation(value.DirectVoicePresentation) {
		return errors.New("unsupported voice presentation preference")
	}
	if value.DotSaturationSet {
		if !validDotSaturation(value.DotSaturation) {
			return errors.New("unsupported dot color or size preference")
		}
		value.setDotSaturation(value.DotSaturation)
	} else if value.DotSaturation != 0 {
		return errors.New("unsupported dot color or size preference")
	}
	if (value.DotRecordingWidth != 0 && !validDotRecordingWidth(value.DotRecordingWidth)) ||
		(value.DotProcessingWidth != 0 && !validDotProcessingWidth(value.DotProcessingWidth)) ||
		(value.DotHeight != 0 && !validDotHeight(value.DotHeight)) {
		return errors.New("unsupported dot color or size preference")
	}
	value.setDotDimensions(value.effectiveDotDimensions())
	if !validAppearance(value.Appearance) || !validTextSize(value.TextSize) {
		return errors.New("unsupported appearance preference")
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".preferences-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func validAppearance(source mygo.ThemeSource) bool {
	switch source {
	case mygo.ThemeSystem, mygo.ThemeLight, mygo.ThemeDark:
		return true
	default:
		return false
	}
}

func validVoicePresentationMode(mode voicePresentationMode) bool {
	switch mode {
	case voicePresentationMiMacSphere, voicePresentationDotBar, voicePresentationFollowTool:
		return true
	default:
		return false
	}
}

// A missing direct choice inherits the legacy local style until either family
// is explicitly changed. Follow-tool profiles start direct providers on dots.
func (p hostPreferences) directVoicePresentation() voicePresentationMode {
	if p.DirectVoicePresentation != "" {
		return p.DirectVoicePresentation
	}
	if isLocalVoicePresentation(p.VoicePresentation) {
		return p.VoicePresentation
	}
	return voicePresentationDotBar
}

func validDirectVoicePresentation(mode voicePresentationMode) bool {
	return mode == "" || isLocalVoicePresentation(mode)
}

func validDotColor(color int) bool { return color >= 0 && color <= 2 }
func validDotSaturation(saturation float64) bool {
	return !math.IsNaN(saturation) && !math.IsInf(saturation, 0) &&
		saturation >= float64(dotscope.MinSaturation) && saturation <= float64(dotscope.MaxSaturation)
}
func validDotSize(size int) bool { return size >= -1 && size <= 1 }
func validDotRecordingWidth(width int) bool {
	return width >= int(dotscope.MinRecordingWidth) && width <= int(dotscope.MaxRecordingWidth)
}
func validDotProcessingWidth(width int) bool {
	return width >= int(dotscope.MinProcessingWidth) && width <= int(dotscope.MaxProcessingWidth)
}
func validDotHeight(height int) bool {
	return height >= int(dotscope.MinPlateHeight) && height <= int(dotscope.MaxPlateHeight)
}

func (p hostPreferences) effectiveDotDimensions() voiceDotDimensions {
	dims := defaultVoiceDotDimensions()
	if p.DotRecordingWidth != 0 {
		dims.RecordingWidth = p.DotRecordingWidth
	}
	if p.DotProcessingWidth != 0 {
		dims.ProcessingWidth = p.DotProcessingWidth
	}
	if p.DotHeight != 0 {
		dims.Height = p.DotHeight
	}
	return dims
}

func (p *hostPreferences) setDotDimensions(dims voiceDotDimensions) {
	defaults := defaultVoiceDotDimensions()
	if dims.RecordingWidth == defaults.RecordingWidth {
		p.DotRecordingWidth = 0
	} else {
		p.DotRecordingWidth = dims.RecordingWidth
	}
	if dims.ProcessingWidth == defaults.ProcessingWidth {
		p.DotProcessingWidth = 0
	} else {
		p.DotProcessingWidth = dims.ProcessingWidth
	}
	if dims.Height == defaults.Height {
		p.DotHeight = 0
	} else {
		p.DotHeight = dims.Height
	}
}

func (p hostPreferences) effectiveDotSaturation() float64 {
	if p.DotSaturationSet {
		return p.DotSaturation
	}
	return float64(dotscope.DefaultSaturation)
}

func (p *hostPreferences) setDotSaturation(saturation float64) {
	if saturation == float64(dotscope.DefaultSaturation) {
		p.DotSaturationSet = false
		p.DotSaturation = 0
		return
	}
	p.DotSaturationSet = true
	p.DotSaturation = saturation
}

func voicePresentationIndex(mode voicePresentationMode) (int, bool) {
	switch mode {
	case voicePresentationMiMacSphere:
		return 0, true
	case voicePresentationDotBar:
		return 1, true
	case voicePresentationFollowTool:
		return 2, true
	default:
		return 0, false
	}
}

func voicePresentationModeForIndex(index int) (voicePresentationMode, bool) {
	switch index {
	case 0:
		return voicePresentationMiMacSphere, true
	case 1:
		return voicePresentationDotBar, true
	case 2:
		return voicePresentationFollowTool, true
	default:
		return "", false
	}
}

// loadPreferences keeps a malformed or unreadable file intact and applies
// the fail-closed default (no Dock icon) for this process.
func (s *shell) loadPreferences() {
	p := &s.preferencesState
	p.value = defaultHostPreferences()
	p.loadFailed = false
	p.errorText = ""
	p.loginError = ""
	p.path, _ = hostPreferencesPath()
	if p.path == "" {
		p.loadFailed = true
		p.errorText = "设置文件位置不可用"
	} else {
		value, err := readHostPreferences(p.path)
		if err != nil {
			p.loadFailed = true
			p.errorText = "设置读取失败，原文件已保留"
		} else {
			p.value = value
		}
	}
	if p.loadFailed {
		p.value.KeepDictationText = false
		p.value.KeepDictationAudio = false
	}
	s.setDockActivationPolicy(p.value.ShowInDock)
}

// applySavedAppearance lets the host startup path honor the stored choice
// unless the user supplied an explicit appearance override.
func (s *shell) applySavedAppearance() {
	source := s.preferencesState.value.Appearance
	if !validAppearance(source) {
		source = mygo.ThemeSystem
	}
	mygo.Theme.SetSource(source)
}

func (s *shell) setDockActivationPolicy(enabled bool) {
	policy := mygo.ActivationPolicyAccessory
	if enabled {
		policy = mygo.ActivationPolicyRegular
	}
	mygo.App.SetActivationPolicy(policy)
}

// savePreferences commits one complete preferences value atomically and only
// updates memory after the rename succeeds.
func (s *shell) savePreferences(next hostPreferences) error {
	p := &s.preferencesState
	if p.loadFailed {
		if p.errorText == "" {
			p.errorText = "设置读取失败，原文件已保留"
		}
		return errors.New(p.errorText)
	}
	if p.path == "" {
		path, err := hostPreferencesPath()
		if err != nil {
			p.errorText = "设置文件位置不可用"
			return err
		}
		p.path = path
	}
	if err := saveHostPreferences(p.path, next); err != nil {
		p.errorText = "保存失败，设置未更改"
		return err
	}
	p.value = next
	p.errorText = ""
	return nil
}

// applyDockPreference persists before changing the live activation policy.
func (s *shell) applyDockPreference(enabled bool) error {
	next := s.preferencesState.value
	next.ShowInDock = enabled
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.setDockActivationPolicy(enabled)
	return nil
}

// applyAppearancePreference persists before changing MyGo's effective theme.
func (s *shell) applyAppearancePreference(source mygo.ThemeSource) error {
	if !validAppearance(source) {
		s.preferencesState.errorText = "外观选项无效"
		return errors.New("unsupported appearance preference")
	}
	next := s.preferencesState.value
	next.Appearance = source
	if err := s.savePreferences(next); err != nil {
		return err
	}
	mygo.Theme.SetSource(source)
	return nil
}

// applyVoicePresentationPreference persists before changing the display.
// A failed save leaves both the stored preference and visible state untouched.
func (s *shell) applyVoicePresentationPreference(mode voicePresentationMode) error {
	canFollow := canFollowVoiceToolPrompt(s.selectedVoiceTool())
	if !validVoicePresentationMode(mode) || (!canFollow && mode == voicePresentationFollowTool) {
		s.preferencesState.errorText = "语音提示选项无效"
		return errors.New("unsupported voice presentation preference")
	}
	next := s.preferencesState.value
	if canFollow {
		next.DirectVoicePresentation = next.directVoicePresentation()
		next.VoicePresentation = mode
	} else {
		next.DirectVoicePresentation = mode
	}
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.applyVoicePresentationSelection()
	return nil
}

// applyOnlyShowMiMacVoicePrompt persists a global opt-in. Registered voice
// tools decide whether they can suppress their own native presentation; the
// preference remains saved while another tool is selected.
func (s *shell) applyOnlyShowMiMacVoicePrompt(enabled bool) error {
	next := s.preferencesState.value
	next.OnlyShowMiMacVoicePrompt = enabled
	if err := s.savePreferences(next); err != nil {
		return err
	}
	if !enabled {
		s.stopVoicePromptPresentation()
	}
	s.syncVoiceOverlay()
	return nil
}

// applyCopyDictationToClipboard persists whether a completed transcript should
// remain available for another paste, independently of history retention.
func (s *shell) applyCopyDictationToClipboard(enabled bool) error {
	wasEnabled := s.preferencesState.value.CopyDictationToClipboard
	next := s.preferencesState.value
	next.CopyDictationToClipboard = enabled
	if err := s.savePreferences(next); err != nil {
		return err
	}
	if wasEnabled && !enabled {
		// Retire this press only after the opt-out is durably saved, so a late
		// result from it cannot repopulate the clipboard.
		s.clipboardPress = nil
		if p := s.historyObserved; p != nil && !p.text && !s.voiceOverlay.interim.PartialsEnabled() {
			s.stopHistoryObservation()
		}
	}
	return nil
}

// applyLiveTextPreference persists the independent display choice before
// allowing provider callbacks to publish interim text for the HUD.
func (s *shell) applyLiveTextPreference(enabled bool) error {
	next := s.preferencesState.value
	next.ShowLiveText = enabled
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.configureVoiceInterim()
	s.syncVoiceOverlay()
	return nil
}

// applyDotPlacement persists the selected side before repositioning the HUD.
func (s *shell) applyDotPlacement(bottom bool) error {
	next := s.preferencesState.value
	next.DotAtBottom = bottom
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncVoiceOverlay()
	return nil
}

func (s *shell) applyDotSaturation(saturation float64) error {
	if !validDotSaturation(saturation) {
		s.preferencesState.errorText = "点阵颜色饱和度无效"
		return errors.New("unsupported dot saturation preference")
	}
	next := s.preferencesState.value
	next.setDotSaturation(saturation)
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncVoiceOverlay()
	return nil
}

func (s *shell) applyDotColor(color int) error {
	if !validDotColor(color) {
		s.preferencesState.errorText = "点阵颜色选项无效"
		return errors.New("unsupported dot color preference")
	}
	return s.applyDotSaturation(float64(dotColorSaturation(color)))
}

func (s *shell) applyDotRecordingWidth(width int) error {
	if !validDotRecordingWidth(width) {
		s.preferencesState.errorText = "点阵录音宽度无效"
		return errors.New("unsupported dot recording width preference")
	}
	next := s.preferencesState.value
	dims := next.effectiveDotDimensions()
	dims.RecordingWidth = width
	next.setDotDimensions(dims)
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncVoiceOverlay()
	return nil
}

func (s *shell) applyDotProcessingWidth(width int) error {
	if !validDotProcessingWidth(width) {
		s.preferencesState.errorText = "点阵处理宽度无效"
		return errors.New("unsupported dot processing width preference")
	}
	next := s.preferencesState.value
	dims := next.effectiveDotDimensions()
	dims.ProcessingWidth = width
	next.setDotDimensions(dims)
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncVoiceOverlay()
	return nil
}

func (s *shell) applyDotHeight(height int) error {
	if !validDotHeight(height) {
		s.preferencesState.errorText = "点阵高度无效"
		return errors.New("unsupported dot height preference")
	}
	next := s.preferencesState.value
	dims := next.effectiveDotDimensions()
	dims.Height = height
	next.setDotDimensions(dims)
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncVoiceOverlay()
	return nil
}

func (s *shell) applyDotSize(size int) error {
	dims, ok := dotSizePresetDimensions(size)
	if !ok {
		s.preferencesState.errorText = "点阵大小选项无效"
		return errors.New("unsupported dot size preference")
	}
	next := s.preferencesState.value
	next.setDotDimensions(dims)
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncVoiceOverlay()
	return nil
}

type loginItemController interface {
	OpenAtLogin() bool
	SetOpenAtLogin(bool) error
}

func setLoginAtStartup(controller loginItemController, enabled bool) error {
	if controller == nil {
		return errors.New("login item controller is unavailable")
	}
	if controller.OpenAtLogin() == enabled {
		return nil
	}
	if err := controller.SetOpenAtLogin(enabled); err != nil {
		return err
	}
	if controller.OpenAtLogin() != enabled {
		return errors.New("login item state did not change")
	}
	return nil
}

func (s *shell) applyLoginAtStartup(enabled bool) error {
	if err := setLoginAtStartup(mygo.App, enabled); err != nil {
		s.preferencesState.loginError = "登录启动设置失败"
		return err
	}
	s.preferencesState.loginError = ""
	return nil
}

func validTextSize(size int) bool { return size >= -1 && size <= 1 }

func (s *shell) applyTextSizePreference(size int) error {
	if !validTextSize(size) {
		return errors.New("unsupported text size")
	}
	next := s.preferencesState.value
	next.TextSize = size
	if err := s.savePreferences(next); err != nil {
		return err
	}
	s.syncNavigation()
	if s.preferencesWindow != nil {
		s.preferencesWindow.Invalidate()
	}
	s.invalidateDeviceView()
	return nil
}
