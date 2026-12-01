package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
)

func TestReadHostPreferencesMissingDefaultsToHiddenDockAndMiMacSphere(t *testing.T) {
	got, err := readHostPreferences(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != preferencesVersion || got.ShowInDock || !got.KeepDictationText || !got.KeepDictationAudio || got.LocalCaptionFallback || got.VoicePresentation != voicePresentationMiMacSphere || got.Appearance != mygo.ThemeSystem {
		t.Fatalf("default preferences = %+v, want version %d, hidden Dock, MiMac sphere, and system appearance", got, preferencesVersion)
	}
}

func TestSaveAndReadHostPreferencesUsesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "MiMac", "preferences.json")
	want := hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationDotBar, LocalCaptionFallback: true, Appearance: mygo.ThemeDark}
	if err := saveHostPreferences(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("read preferences = %+v, want %+v", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("preferences mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestReadVersionOnePreferencesWithoutAppearanceDefaultsToSystemAndMiMacSphereWithoutMigrationWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{\"version\":1,\"show_in_dock\":true}\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != (hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeSystem}) {
		t.Fatalf("read legacy preferences = %+v", got)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("reading legacy preferences performed a migration write: got %q, want %q", after, original)
	}
}

func TestOnlyShowMiMacVoicePromptDefaultsOffAndReadsExistingDoubaoPreference(t *testing.T) {
	defaults := defaultHostPreferences()
	if defaults.OnlyShowMiMacVoicePrompt {
		t.Fatal("MiMac-only voice prompt should be opt-in")
	}
	data, err := json.Marshal(defaults)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, exists := fields["hide_doubao_bar"]; exists {
		t.Fatalf("default opt-out changed the established settings shape: %s", data)
	}

	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":2,"show_in_dock":false,"voice_presentation":"dot-bar","hide_doubao_bar":true}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.OnlyShowMiMacVoicePrompt {
		t.Fatalf("existing HideDoubaoBar choice = %t, want preserved opt-in", got.OnlyShowMiMacVoicePrompt)
	}
	if err := saveHostPreferences(path, got); err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	bytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bytes, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["hide_doubao_bar"] != true {
		t.Fatalf("existing opt-in was not written under the compatible settings key: %s", bytes)
	}
}

func TestMarkFirstRunSettingsShownPersistsWithoutChangingOtherPreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	want := defaultHostPreferences()
	want.ShowInDock = true
	want.Appearance = mygo.ThemeDark
	s := shell{preferencesState: preferencesState{value: want, path: path}}
	if err := s.markFirstRunSettingsShown(); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want || s.preferencesState.value != want {
		t.Fatalf("saved preferences = %+v in-memory=%+v, want %+v", got, s.preferencesState.value, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var savedSchema struct {
		KeepDictationText  *bool                 `json:"keep_dictation_text"`
		KeepDictationAudio *bool                 `json:"keep_dictation_audio"`
		Version            int                   `json:"version"`
		ShowInDock         *bool                 `json:"show_in_dock"`
		VoicePresentation  voicePresentationMode `json:"voice_presentation"`
		ShowVoiceOverlay   *bool                 `json:"show_voice_overlay"`
		Appearance         *mygo.ThemeSource     `json:"appearance"`
		TextSize           int                   `json:"text_size,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&savedSchema); err != nil {
		t.Fatalf("saved preferences are unreadable by the current v2 schema: %v", err)
	}
	if savedSchema.KeepDictationText == nil || !*savedSchema.KeepDictationText || savedSchema.KeepDictationAudio == nil || !*savedSchema.KeepDictationAudio || savedSchema.Version != preferencesVersion || savedSchema.VoicePresentation != voicePresentationMiMacSphere || savedSchema.ShowVoiceOverlay != nil {
		t.Fatalf("saved preference schema = %+v, want v2 enum with no legacy boolean", savedSchema)
	}
}

func TestMarkFirstRunSettingsShownWriteFailurePreservesOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte("keep me\n")
	sentinel := filepath.Join(path, "sentinel")
	if err := os.WriteFile(sentinel, original, 0600); err != nil {
		t.Fatal(err)
	}

	want := defaultHostPreferences()
	s := shell{preferencesState: preferencesState{value: want, path: path}}
	if err := s.markFirstRunSettingsShown(); err == nil {
		t.Fatal("markFirstRunSettingsShown succeeded while destination is a directory")
	}
	if s.preferencesState.value != want {
		t.Fatalf("failed marker write changed in-memory preferences: got %+v, want %+v", s.preferencesState.value, want)
	}
	after, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("failed marker write changed existing data: got %q, want %q", after, original)
	}
}

func TestReadHostPreferencesRejectsUnknownAppearanceAndPreservesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{\"version\":1,\"show_in_dock\":true,\"appearance\":\"sepia\"}\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHostPreferences(path); err == nil {
		t.Fatal("readHostPreferences accepted unknown appearance")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("invalid preferences changed: got %q, want %q", after, original)
	}
}

func TestReadHostPreferencesRejectsAndPreservesMalformedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{\"version\":99,\"show_in_dock\":true}\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHostPreferences(path); err == nil {
		t.Fatal("readHostPreferences accepted an unsupported version")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("malformed preferences changed: got %q, want %q", after, original)
	}
}

func TestSaveHostPreferencesRejectsUnknownVersionWithoutReplacingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("keep me\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveHostPreferences(path, hostPreferences{Version: preferencesVersion + 1, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeSystem}); err == nil {
		t.Fatal("saveHostPreferences accepted an unsupported version")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing preferences changed: got %q, want %q", after, original)
	}
}

func TestSaveHostPreferencesRejectsUnknownVoicePresentationWithoutReplacingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("keep me\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	value := defaultHostPreferences()
	value.VoicePresentation = "unknown"
	if err := saveHostPreferences(path, value); err == nil {
		t.Fatal("saveHostPreferences accepted an unsupported voice presentation")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("invalid replacement changed preferences: got %q, want %q", after, original)
	}
}

func TestSaveHostPreferencesRenameFailureLeavesDestinationUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte("keep me\n")
	sentinel := filepath.Join(path, "sentinel")
	if err := os.WriteFile(sentinel, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveHostPreferences(path, hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeSystem}); err == nil {
		t.Fatal("saveHostPreferences replaced a directory")
	}
	after, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing destination changed: got %q, want %q", after, original)
	}
}

func TestApplyDockPreferenceDoesNotOverwriteUnreadablePreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{broken json\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	s := shell{preferencesState: preferencesState{
		value:      defaultHostPreferences(),
		path:       path,
		loadFailed: true,
		errorText:  "设置读取失败，原文件已保留",
	}}
	if err := s.applyDockPreference(true); err == nil {
		t.Fatal("applyDockPreference accepted preferences after a failed load")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("unreadable preferences changed: got %q, want %q", after, original)
	}
}

func TestSavePreferencesRetainsIndependentSettingsAcrossChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	s := shell{preferencesState: preferencesState{value: defaultHostPreferences(), path: path}}
	first := s.preferencesState.value
	first.ShowInDock = true
	if err := s.savePreferences(first); err != nil {
		t.Fatal(err)
	}
	second := s.preferencesState.value
	second.Appearance = mygo.ThemeLight
	if err := s.savePreferences(second); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	want := hostPreferences{Version: preferencesVersion, ShowInDock: true, KeepDictationText: true, KeepDictationAudio: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeLight}
	if got != want || s.preferencesState.value != want {
		t.Fatalf("preferences after independent changes = %+v, in-memory=%+v, want %+v", got, s.preferencesState.value, want)
	}
}

func TestApplyAppearancePreferenceWriteFailureRetainsStoredValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte("keep me\n")
	if err := os.WriteFile(filepath.Join(path, "sentinel"), original, 0600); err != nil {
		t.Fatal(err)
	}
	want := hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeLight}
	s := shell{preferencesState: preferencesState{value: want, path: path}}
	if err := s.applyAppearancePreference(mygo.ThemeDark); err == nil {
		t.Fatal("applyAppearancePreference succeeded while destination is a directory")
	}
	if s.preferencesState.value != want {
		t.Fatalf("failed appearance save changed stored state: got %+v, want %+v", s.preferencesState.value, want)
	}
	if s.preferencesState.errorText != "保存失败，设置未更改" {
		t.Fatalf("user error text = %q", s.preferencesState.errorText)
	}
	after, err := os.ReadFile(filepath.Join(path, "sentinel"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("failed appearance save changed existing data: got %q, want %q", after, original)
	}
}

func TestApplyVoicePresentationPreferenceWriteFailureRetainsStoredValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	want := defaultHostPreferences()
	s := shell{preferencesState: preferencesState{value: want, path: path}}
	if err := s.applyVoicePresentationPreference(voicePresentationDotBar); err == nil {
		t.Fatal("applyVoicePresentationPreference succeeded while destination is a directory")
	}
	if s.preferencesState.value != want {
		t.Fatalf("failed voice presentation save changed stored value: got %+v, want %+v", s.preferencesState.value, want)
	}
	if s.preferencesState.errorText != "保存失败，设置未更改" {
		t.Fatalf("user error text = %q", s.preferencesState.errorText)
	}
}

func TestApplyOnlyShowMiMacVoicePromptPersistsAcrossToolAndStylePreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	want := defaultHostPreferences()
	want.ShowLiveText = true
	want.VoicePresentation = voicePresentationDotBar
	s := shell{preferencesState: preferencesState{value: want, path: path}}
	if err := s.applyOnlyShowMiMacVoicePrompt(true); err != nil {
		t.Fatal(err)
	}
	if !s.preferencesState.value.OnlyShowMiMacVoicePrompt || !s.preferencesState.value.ShowLiveText ||
		s.preferencesState.value.VoicePresentation != voicePresentationDotBar {
		t.Fatalf("enabling the prompt preference changed unrelated values: %+v", s.preferencesState.value)
	}
	s.currentVoiceTool = "voice-wetype"
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.OnlyShowMiMacVoicePrompt || !got.ShowLiveText || got.VoicePresentation != voicePresentationDotBar {
		t.Fatalf("global preference did not persist independently of tool selection: %+v", got)
	}
}

type fakeLoginItemController struct {
	enabled      bool
	setCalls     int
	setError     error
	ignoreChange bool
}

func (f *fakeLoginItemController) OpenAtLogin() bool { return f.enabled }

func (f *fakeLoginItemController) SetOpenAtLogin(enabled bool) error {
	f.setCalls++
	if f.setError != nil {
		return f.setError
	}
	if !f.ignoreChange {
		f.enabled = enabled
	}
	return nil
}

func TestSetLoginAtStartupUsesActualStateAndAvoidsDuplicateUpdates(t *testing.T) {
	controller := &fakeLoginItemController{}
	if err := setLoginAtStartup(controller, false); err != nil || controller.setCalls != 0 {
		t.Fatalf("unchanged login state: err=%v calls=%d", err, controller.setCalls)
	}
	if err := setLoginAtStartup(controller, true); err != nil || !controller.OpenAtLogin() || controller.setCalls != 1 {
		t.Fatalf("enabled login state: err=%v enabled=%v calls=%d", err, controller.enabled, controller.setCalls)
	}
}

func TestSetLoginAtStartupRequiresSuccessfulReadback(t *testing.T) {
	controller := &fakeLoginItemController{setError: errors.New("registration failed")}
	if err := setLoginAtStartup(controller, true); err == nil || controller.enabled || controller.setCalls != 1 {
		t.Fatalf("failed update: err=%v enabled=%v calls=%d", err, controller.enabled, controller.setCalls)
	}
	controller = &fakeLoginItemController{ignoreChange: true}
	if err := setLoginAtStartup(controller, true); err == nil || controller.enabled || controller.setCalls != 1 {
		t.Fatalf("unverified update: err=%v enabled=%v calls=%d", err, controller.enabled, controller.setCalls)
	}
}

func TestTextSizePreferencePersistsAndRejectsInvalidReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	want := defaultHostPreferences()
	want.TextSize = 1
	want.ShowInDock = true
	if err := saveHostPreferences(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil || got != want {
		t.Fatalf("roundtrip: %+v %v", got, err)
	}
	invalid := want
	invalid.TextSize = 3
	if err := saveHostPreferences(path, invalid); err == nil {
		t.Fatal("accepted unsupported text size")
	}
	got, err = readHostPreferences(path)
	if err != nil || got != want {
		t.Fatalf("invalid replacement changed valid settings: %+v %v", got, err)
	}
}
