// Package preferences presents native host preferences inside a MyGo window.
package preferences

// Layout positions the native preferences card within the existing window's
// content view. Distances are in points (DIP).
type Layout struct {
	Left   float64
	Top    float64
	Right  float64
	Bottom float64
}

type Page string

const (
	General     Page = "general"
	Dictation   Page = "dictation"
	Permissions Page = "permissions"
)

// State is the host's source of truth. Appearance is system, light, or dark.
type State struct {
	Page  Page
	Login bool
	Dock  bool
	// VoicePresentation is the selection index exposed by the native Picker:
	// 0 MiMac sphere, 1 dot bar, 2 follow the selected voice tool.
	VoicePresentation int
	// ShowLiveText is an independent dot-bar interim caption preference.
	ShowLiveText             bool
	KeepDictationText        bool
	KeepDictationAudio       bool
	CopyDictationToClipboard bool
	ExperimentalIMECapture   bool
	LocalCaptionFallback     bool
	CanUseLocalCaptions      bool
	// OnlyShowMiMacVoicePrompt is a global opt-in. Only the selected tool's
	// registered native presentation adapter can act on it.
	OnlyShowMiMacVoicePrompt bool
	VoicePromptTools         string
	// LiveTextSupported describes the selected tool's interim-text capability.
	// When false, the UI shows the switch off without changing ShowLiveText.
	LiveTextSupported bool
	// LiveTextStatus is shown only when the selected tool needs an explanation.
	LiveTextStatus string
	// DotAtBottom selects the screen edge for the dot-bar HUD.
	DotAtBottom bool
	// DotSaturation selects the continuous dot palette saturation multiplier (0..2.5, default 1.0).
	DotSaturation float64
	// DotRecordingWidth, DotProcessingWidth and DotHeight set independent dot plate dimensions in pt.
	DotRecordingWidth  int
	DotProcessingWidth int
	DotHeight          int
	Appearance         string
	// Dark is the effective theme state and does not select the Appearance segment.
	Dark bool
	// TextSize is -1 for small, 0 for standard, and 1 for large.
	TextSize int
	// Toolbar metrics and opaque accessibility background are shared with MyGo.
	ToolbarHeight      float64
	ToolbarBackground  [3]uint8
	ToolbarTint        float64
	ToolbarLineWidth   float64
	ToolbarLineOpacity float64
	ToolbarLineFade    float64
	// BodySize and CaptionSize are point sizes from the host appearance state.
	BodySize    float64
	CaptionSize float64
	Permissions []PermissionRow
	Disabled    bool
	Error       string
}

type PermissionRow struct {
	ID      int32
	Title   string
	Status  string
	Granted bool
}

// Callbacks report user changes to the host. The host applies changes and
// calls Update with the actual resulting state.
type Callbacks struct {
	KeepDictationText        func(bool)
	KeepDictationAudio       func(bool)
	CopyDictationToClipboard func(bool)
	Login                    func(bool)
	Dock                     func(bool)
	VoicePresentation        func(int)
	ShowLiveText             func(bool)
	ExperimentalIMECapture   func(bool)
	LocalCaptionFallback     func(bool)
	OnlyShowMiMacVoicePrompt func(bool)
	DotAtBottom              func(bool)
	DotSaturation            func(float64)
	DotSize                  func(int)
	DotRecordingWidth        func(int)
	DotProcessingWidth       func(int)
	DotHeight                func(int)
	Appearance               func(string)
	TextSize                 func(int)
	ManagePermissions        func(int32)
}
