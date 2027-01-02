// [INPUT] MyGo settings snapshots and user preference actions.
// [OUTPUT] JSON-compatible state, callbacks, and layout for the native form.
// [POS] Platform bridge contract; MyGo owns persistence and window navigation.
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
	// HasEnabledExternalIME gates input-method-specific enhancements.
	HasEnabledExternalIME bool
	// FallbackProviders are configured batch recognizers available for recorded-PCM fallback.
	FallbackProviders []FallbackProviderOption
	// SelectedFallbackProvider is empty when recorded-PCM cloud fallback is disabled.
	SelectedFallbackProvider string
	// VoicePresentation is the selection index exposed by the native Picker:
	// 0 MiMac sphere, 1 dot bar, 2 follow the selected voice tool.
	VoicePresentation  int
	CanFollowVoiceTool bool
	// ShowLiveText is an independent dot-bar interim caption preference.
	ShowLiveText               bool
	KeepDictationText          bool
	KeepDictationAudio         bool
	CopyDictationToClipboard   bool
	ExperimentalIMECapture     bool
	AutomaticDictationFallback bool
	LocalCaptionFallback       bool
	CanUseLocalCaptions        bool
	// Cleanup uses deterministic local rules on the next final transcript.
	CleanupEnabled         bool
	CleanupSpacing         bool
	CleanupFilenames       bool
	DictationPolish        bool
	DictationModels        []DictationModelOption
	SelectedDictationModel string
	DictationPolishNote    string
	DictationPolishProblem bool
	DictationPolishBusy    bool
	EarlyLocalPieces       bool
	// Management actions are shown only while their corresponding local
	// recognition settings are available in the host.
	CanManageVocabulary        bool
	CanManageOfflineComponents bool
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
	Appearance  string
	// Dark is the effective theme state and does not select the Appearance segment.
	Dark bool
	// TextSize is -1 for small, 0 for standard, and 1 for large.
	TextSize int
	// Toolbar metrics and opaque accessibility background are shared with MyGo.
	ToolbarHeight      float64
	ToolbarBlurRadius  float64
	ToolbarBackground  [3]uint8
	ToolbarTint        float64
	ToolbarLineWidth   float64
	ToolbarLineOpacity float64
	ToolbarLineFade    float64
	// PermissionScrollRequest advances when another settings page requests the
	// General permission section. A counter makes repeated visits observable.
	PermissionScrollRequest uint64
	// ManagePermissionID is the first permission needing attention, or zero to
	// open the permission guide at its default position when all are granted.
	ManagePermissionID int32
	// BodySize and CaptionSize are point sizes from the host appearance state.
	BodySize    float64
	CaptionSize float64
	Permissions []PermissionRow
	Disabled    bool
	Error       string
}

// DictationModelOption identifies a saved connection without exposing credentials.
type DictationModelOption struct{ Key, Label string }

// FallbackProviderOption is a configured cloud recognizer choice shown in the
// input-method enhancement settings.
type FallbackProviderOption struct {
	Key   string `json:"Key"`
	Label string `json:"Label"`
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
	KeepDictationText          func(bool)
	KeepDictationAudio         func(bool)
	CopyDictationToClipboard   func(bool)
	Login                      func(bool)
	Dock                       func(bool)
	VoicePresentation          func(int)
	ShowLiveText               func(bool)
	ExperimentalIMECapture     func(bool)
	AutomaticDictationFallback func(bool)
	LocalCaptionFallback       func(bool)
	CleanupEnabled             func(bool)
	CleanupSpacing             func(bool)
	CleanupFilenames           func(bool)
	DictationPolish            func(bool)
	ChooseLanguageModel        func()
	DictationModel             func(DictationModelOption)
	EarlyLocalPieces           func(bool)
	ManageVocabulary           func()
	ManageOfflineComponents    func()
	OnlyShowMiMacVoicePrompt   func(bool)
	DotAtBottom                func(bool)
	Appearance                 func(string)
	TextSize                   func(int)
	ManagePermissions          func(int32)
	FallbackProvider           func(index int)
}

func validFallbackProviderIndex(index, providerCount int) bool {
	return index >= 0 && index <= providerCount
}
