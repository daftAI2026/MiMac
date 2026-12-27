package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
	nativeprefs "mimac.local/mimac/internal/platform/preferences"
	"mimac.local/mimac/internal/testutil"
)

func TestAutomaticDictationFallbackPreferencePersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	got, err := readHostPreferences(path)
	if err != nil || got.DisableDictationFallback {
		t.Fatalf("fresh profile should keep automatic fallback enabled: %v, %v", got.DisableDictationFallback, err)
	}
	const legacy = `{"version":2,"show_in_dock":false,"voice_presentation":"mimac-sphere","local_caption_fallback":true}`
	testutil.NoError(t, os.WriteFile(path, []byte(legacy), 0600))
	got, err = readHostPreferences(path)
	if err != nil || got.DisableDictationFallback || !got.LocalCaptionFallback {
		t.Fatalf("legacy profile should keep automatic fallback and its caption setting: %+v, %v", got, err)
	}
	for _, enabled := range []bool{false, true} {
		s := &shell{preferencesState: preferencesState{path: path, value: got, loginLoaded: true}, isolatedDevelopment: true}
		ctx, cancel := context.WithCancel(context.Background())
		s.automaticFallbackContext, s.cancelAutomaticFallback = ctx, cancel
		t.Cleanup(cancel)
		testutil.NoError(t, s.applyAutomaticDictationFallback(enabled))
		if (ctx.Err() == nil) != enabled {
			t.Fatalf("toggle %t left context in unexpected state: %v", enabled, ctx.Err())
		}
		got, err = readHostPreferences(path)
		if err != nil || got.DisableDictationFallback == enabled || !got.LocalCaptionFallback {
			t.Fatalf("toggle %t did not survive reopening: %+v, %v", enabled, got, err)
		}
		reopened := &shell{preferencesState: preferencesState{path: path, value: got, loginLoaded: true}, isolatedDevelopment: true}
		if state := reopened.nativePreferencesState(nativeprefs.General, false); state.AutomaticDictationFallback != enabled {
			t.Fatalf("settings reopened with automatic fallback=%t, want %t", state.AutomaticDictationFallback, enabled)
		}
	}
}

func TestReadHostPreferencesMissingDefaultsToHiddenDockAndMiMacSphere(t *testing.T) {
	got, err := readHostPreferences(filepath.Join(t.TempDir(), "missing.json"))
	testutil.NoError(t, err)
	if got.Version != preferencesVersion || got.ShowInDock || !got.KeepDictationText || !got.KeepDictationAudio || got.CopyDictationToClipboard || got.LocalCaptionFallback || got.VoicePresentation != voicePresentationMiMacSphere || got.Appearance != mygo.ThemeSystem {
		t.Fatalf("default preferences = %+v, want version %d, hidden Dock, MiMac sphere, and system appearance", got, preferencesVersion)
	}
	if got.CleanupEnabled || got.CleanupSpacing || got.CleanupFilenames {
		t.Fatalf("local cleanup should default off: %+v", got)
	}
	if got.EarlyLocalPieces {
		t.Fatalf("early local pieces should default off: %+v", got)
	}
}

func TestEarlyLocalPiecesPreferencePersistsAndLegacyFilesDefaultOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":2,"show_in_dock":true,"voice_presentation":"mimac-sphere"}`)
	testutil.NoError(t, os.WriteFile(path, original, 0600))

	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if got.EarlyLocalPieces {
		t.Fatalf("legacy preferences unexpectedly enabled early local pieces: %+v", got)
	}
	afterRead, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if !bytes.Equal(afterRead, original) {
		t.Fatalf("reading legacy settings rewrote the file: got %q, want %q", afterRead, original)
	}

	got.CleanupEnabled = true
	s := &shell{preferencesState: preferencesState{path: path, value: got}}
	testutil.NoError(t, s.applyEarlyLocalPiecesPreference(true))
	reopened, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if !reopened.EarlyLocalPieces || !reopened.CleanupEnabled {
		t.Fatalf("enabled early local pieces did not survive reopen: %+v", reopened)
	}
	saved, err := os.ReadFile(path)
	testutil.NoError(t, err)
	var savedFields map[string]any
	testutil.NoError(t, json.Unmarshal(saved, &savedFields))
	if savedFields["early_local_pieces"] != true {
		t.Fatalf("early local pieces was not written under its preference key: %s", saved)
	}
	if s.preferencesState.value != reopened {
		t.Fatalf("in-memory settings after enable = %+v, reopened = %+v", s.preferencesState.value, reopened)
	}

	testutil.NoError(t, s.applyEarlyLocalPiecesPreference(false))
	reopened, err = readHostPreferences(path)
	testutil.NoError(t, err)
	if reopened.EarlyLocalPieces {
		t.Fatalf("disabled early local pieces did not survive reopen: %+v", reopened)
	}
}

func TestTextCleanupPreferencesPersistAndLegacyFilesDefaultOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":1,"show_in_dock":true,"show_voice_overlay":true}`)
	testutil.NoError(t, os.WriteFile(path, original, 0600))

	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if got.CleanupEnabled || got.CleanupSpacing || got.CleanupFilenames {
		t.Fatalf("legacy preferences unexpectedly enabled cleanup: %+v", got)
	}
	afterRead, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if !bytes.Equal(afterRead, original) {
		t.Fatalf("reading legacy settings rewrote the file: got %q, want %q", afterRead, original)
	}

	s := &shell{preferencesState: preferencesState{path: path, value: got}}
	testutil.NoError(t, s.applyCleanupEnabledPreference(true))
	testutil.NoError(t, s.applyCleanupSpacingPreference(true))
	testutil.NoError(t, s.applyCleanupFilenamesPreference(true))
	reopened, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if !reopened.CleanupEnabled || !reopened.CleanupSpacing || !reopened.CleanupFilenames {
		t.Fatalf("cleanup preferences did not survive reopen: %+v", reopened)
	}

	// Child choices remain saved while the master switch is off. The host
	// pipeline applies them only when CleanupEnabled is true.
	testutil.NoError(t, s.applyCleanupEnabledPreference(false))
	reopened, err = readHostPreferences(path)
	testutil.NoError(t, err)
	if reopened.CleanupEnabled || !reopened.CleanupSpacing || !reopened.CleanupFilenames {
		t.Fatalf("disabled master switch changed child choices: %+v", reopened)
	}
}

func TestSaveAndReadHostPreferencesUsesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "MiMac", "preferences.json")
	want := hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationDotBar, LocalCaptionFallback: true, CopyDictationToClipboard: true, Appearance: mygo.ThemeDark}
	testutil.NoError(t, saveHostPreferences(path, want))
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if got != want {
		t.Fatalf("read preferences = %+v, want %+v", got, want)
	}
	info, err := os.Stat(path)
	testutil.NoError(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("preferences mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestReadExistingVersionTwoPreferencesDefaultsClipboardPreservationOffWithoutMigrationWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":2,"show_in_dock":true,"voice_presentation":"mimac-sphere","keep_dictation_text":true,"keep_dictation_audio":true}`)
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if !got.KeepDictationText || !got.KeepDictationAudio || got.CopyDictationToClipboard {
		t.Fatalf("existing preferences = %+v, want history retention preserved and clipboard option off", got)
	}
	after, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if !bytes.Equal(after, original) {
		t.Fatalf("reading old settings rewrote the file: got %q, want %q", after, original)
	}

	got.Appearance = mygo.ThemeDark
	testutil.NoError(t, saveHostPreferences(path, got))
	reloaded, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if reloaded.CopyDictationToClipboard || !reloaded.KeepDictationText || !reloaded.KeepDictationAudio || reloaded.Appearance != mygo.ThemeDark {
		t.Fatalf("unrelated setting save changed clipboard/history choices: %+v", reloaded)
	}
}

func TestReadVersionOnePreferencesWithoutAppearanceDefaultsToSystemAndMiMacSphereWithoutMigrationWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{\"version\":1,\"show_in_dock\":true}\n")
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if got != (hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeSystem}) {
		t.Fatalf("read legacy preferences = %+v", got)
	}
	after, err := os.ReadFile(path)
	testutil.NoError(t, err)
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
	testutil.NoError(t, err)
	var fields map[string]any
	testutil.NoError(t, json.Unmarshal(data, &fields))
	if _, exists := fields["hide_doubao_bar"]; exists {
		t.Fatalf("default opt-out changed the established settings shape: %s", data)
	}

	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":2,"show_in_dock":false,"voice_presentation":"dot-bar","hide_doubao_bar":true}`)
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if !got.OnlyShowMiMacVoicePrompt {
		t.Fatalf("existing HideDoubaoBar choice = %t, want preserved opt-in", got.OnlyShowMiMacVoicePrompt)
	}
	testutil.NoError(t, saveHostPreferences(path, got))
	var saved map[string]any
	bytes, err := os.ReadFile(path)
	testutil.NoError(t, err)
	testutil.NoError(t, json.Unmarshal(bytes, &saved))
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
	testutil.NoError(t, s.markFirstRunSettingsShown())
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if got != want || s.preferencesState.value != want {
		t.Fatalf("saved preferences = %+v in-memory=%+v, want %+v", got, s.preferencesState.value, want)
	}
	data, err := os.ReadFile(path)
	testutil.NoError(t, err)
	var savedSchema struct {
		KeepDictationText       *bool                 `json:"keep_dictation_text"`
		KeepDictationAudio      *bool                 `json:"keep_dictation_audio"`
		Version                 int                   `json:"version"`
		ShowInDock              *bool                 `json:"show_in_dock"`
		VoicePresentation       voicePresentationMode `json:"voice_presentation"`
		DirectVoicePresentation voicePresentationMode `json:"voice_presentation_direct"`
		ShowVoiceOverlay        *bool                 `json:"show_voice_overlay"`
		Appearance              *mygo.ThemeSource     `json:"appearance"`
		TextSize                int                   `json:"text_size,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	testutil.NoError(t, decoder.Decode(&savedSchema), "saved preferences are unreadable by the current v2 schema")
	if savedSchema.KeepDictationText == nil || !*savedSchema.KeepDictationText || savedSchema.KeepDictationAudio == nil || !*savedSchema.KeepDictationAudio || savedSchema.Version != preferencesVersion || savedSchema.VoicePresentation != voicePresentationMiMacSphere || savedSchema.DirectVoicePresentation != voicePresentationDotBar || savedSchema.ShowVoiceOverlay != nil {
		t.Fatalf("saved preference schema = %+v, want v2 family choices with no legacy boolean", savedSchema)
	}
}

func TestMarkFirstRunSettingsShownWriteFailurePreservesOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	testutil.NoError(t, os.Mkdir(path, 0700))
	original := []byte("keep me\n")
	sentinel := filepath.Join(path, "sentinel")
	testutil.NoError(t, os.WriteFile(sentinel, original, 0600))

	want := defaultHostPreferences()
	s := shell{preferencesState: preferencesState{value: want, path: path}}
	if err := s.markFirstRunSettingsShown(); err == nil {
		t.Fatal("markFirstRunSettingsShown succeeded while destination is a directory")
	}
	if s.preferencesState.value != want {
		t.Fatalf("failed marker write changed in-memory preferences: got %+v, want %+v", s.preferencesState.value, want)
	}
	after, err := os.ReadFile(sentinel)
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("failed marker write changed existing data: got %q, want %q", after, original)
	}
}

func TestReadHostPreferencesRejectsUnknownAppearanceAndPreservesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{\"version\":1,\"show_in_dock\":true,\"appearance\":\"sepia\"}\n")
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	if _, err := readHostPreferences(path); err == nil {
		t.Fatal("readHostPreferences accepted unknown appearance")
	}
	after, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("invalid preferences changed: got %q, want %q", after, original)
	}
}

func TestReadHostPreferencesRejectsAndPreservesMalformedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{\"version\":99,\"show_in_dock\":true}\n")
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	if _, err := readHostPreferences(path); err == nil {
		t.Fatal("readHostPreferences accepted an unsupported version")
	}
	after, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("malformed preferences changed: got %q, want %q", after, original)
	}
}

func TestSaveHostPreferencesRejectsUnknownVersionWithoutReplacingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("keep me\n")
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	if err := saveHostPreferences(path, hostPreferences{Version: preferencesVersion + 1, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeSystem}); err == nil {
		t.Fatal("saveHostPreferences accepted an unsupported version")
	}
	after, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("existing preferences changed: got %q, want %q", after, original)
	}
}

func TestSaveHostPreferencesRejectsUnknownVoicePresentationWithoutReplacingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("keep me\n")
	testutil.NoError(t, os.WriteFile(path, original, 0600))
	value := defaultHostPreferences()
	value.VoicePresentation = "unknown"
	if err := saveHostPreferences(path, value); err == nil {
		t.Fatal("saveHostPreferences accepted an unsupported voice presentation")
	}
	after, err := os.ReadFile(path)
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("invalid replacement changed preferences: got %q, want %q", after, original)
	}
}

func TestSaveHostPreferencesRenameFailureLeavesDestinationUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	testutil.NoError(t, os.Mkdir(path, 0700))
	original := []byte("keep me\n")
	sentinel := filepath.Join(path, "sentinel")
	testutil.NoError(t, os.WriteFile(sentinel, original, 0600))
	if err := saveHostPreferences(path, hostPreferences{Version: preferencesVersion, ShowInDock: true, VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeSystem}); err == nil {
		t.Fatal("saveHostPreferences replaced a directory")
	}
	after, err := os.ReadFile(sentinel)
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("existing destination changed: got %q, want %q", after, original)
	}
}

func TestApplyDockPreferenceDoesNotOverwriteUnreadablePreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte("{broken json\n")
	testutil.NoError(t, os.WriteFile(path, original, 0600))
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
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("unreadable preferences changed: got %q, want %q", after, original)
	}
}

func TestSavePreferencesRetainsIndependentSettingsAcrossChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	s := shell{preferencesState: preferencesState{value: defaultHostPreferences(), path: path}}
	first := s.preferencesState.value
	first.ShowInDock = true
	testutil.NoError(t, s.savePreferences(first))
	second := s.preferencesState.value
	second.Appearance = mygo.ThemeLight
	testutil.NoError(t, s.savePreferences(second))
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	want := defaultHostPreferences()
	want.ShowInDock = true
	want.Appearance = mygo.ThemeLight
	if got != want || s.preferencesState.value != want {
		t.Fatalf("preferences after independent changes = %+v, in-memory=%+v, want %+v", got, s.preferencesState.value, want)
	}
}

func TestApplyAppearancePreferenceWriteFailureRetainsStoredValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	testutil.NoError(t, os.Mkdir(path, 0700))
	original := []byte("keep me\n")
	testutil.NoError(t, os.WriteFile(filepath.Join(path, "sentinel"), original, 0600))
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
	testutil.NoError(t, err)
	if string(after) != string(original) {
		t.Fatalf("failed appearance save changed existing data: got %q, want %q", after, original)
	}
}

func TestApplyVoicePresentationPreferenceWriteFailureRetainsStoredValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	testutil.NoError(t, os.Mkdir(path, 0700))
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
	testutil.NoError(t, s.applyOnlyShowMiMacVoicePrompt(true))
	if !s.preferencesState.value.OnlyShowMiMacVoicePrompt || !s.preferencesState.value.ShowLiveText ||
		s.preferencesState.value.VoicePresentation != voicePresentationDotBar {
		t.Fatalf("enabling the prompt preference changed unrelated values: %+v", s.preferencesState.value)
	}
	s.currentVoiceTool = "voice-wetype"
	got, err := readHostPreferences(path)
	testutil.NoError(t, err)
	if !got.OnlyShowMiMacVoicePrompt || !got.ShowLiveText || got.VoicePresentation != voicePresentationDotBar {
		t.Fatalf("global preference did not persist independently of tool selection: %+v", got)
	}
}

func TestApplyCopyDictationToClipboardPersistsAndRetiresOnlyUnneededObserver(t *testing.T) {
	tests := []struct {
		name        string
		keepText    bool
		captions    bool
		wantStopped bool
	}{
		{name: "clipboard only observer", wantStopped: true},
		{name: "history text still uses observer", keepText: true},
		{name: "captions still use observer", captions: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preferences.json")
			value := defaultHostPreferences()
			value.CopyDictationToClipboard = true
			value.KeepDictationText = test.keepText
			testutil.NoError(t, saveHostPreferences(path, value))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			press := &historyPress{text: test.keepText, cancel: cancel}
			s := shell{
				preferencesState:      preferencesState{value: value, path: path},
				dictationHistoryState: dictationHistoryState{clipboardPress: press, historyObserved: press},
			}
			if test.captions {
				s.voiceOverlay.interim.SetEnabled(true)
			}

			testutil.NoError(t, s.applyCopyDictationToClipboard(false))
			got, err := readHostPreferences(path)
			testutil.NoError(t, err)
			if got.CopyDictationToClipboard || s.preferencesState.value.CopyDictationToClipboard {
				t.Fatalf("clipboard preference remained enabled: saved=%t memory=%t", got.CopyDictationToClipboard, s.preferencesState.value.CopyDictationToClipboard)
			}
			if s.clipboardPress != nil {
				t.Fatal("turning the option off retained the pending clipboard press")
			}
			stopped := ctx.Err() != nil
			if stopped != test.wantStopped || (stopped && s.historyObserved != nil) || (!stopped && s.historyObserved != press) {
				t.Fatalf("observer state: stopped=%t owner=%p, want stopped=%t", stopped, s.historyObserved, test.wantStopped)
			}
		})
	}
}

func TestApplyCopyDictationToClipboardWriteFailureKeepsPendingState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	testutil.NoError(t, os.Mkdir(path, 0700))
	value := defaultHostPreferences()
	value.CopyDictationToClipboard = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	press := &historyPress{cancel: cancel}
	s := shell{
		preferencesState:      preferencesState{value: value, path: path},
		dictationHistoryState: dictationHistoryState{clipboardPress: press, historyObserved: press},
	}
	if err := s.applyCopyDictationToClipboard(false); err == nil {
		t.Fatal("clipboard opt-out succeeded while the destination was a directory")
	}
	if !s.preferencesState.value.CopyDictationToClipboard || s.clipboardPress != press || s.historyObserved != press || ctx.Err() != nil {
		t.Fatalf("failed save changed active state: pref=%t clipboard=%p observer=%p context=%v", s.preferencesState.value.CopyDictationToClipboard, s.clipboardPress, s.historyObserved, ctx.Err())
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
	testutil.NoError(t, saveHostPreferences(path, want))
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
