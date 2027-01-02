// [INPUT] Native preference state and historical JSON snapshots.
// [OUTPUT] Contract checks for serialization compatibility.
// [POS] Tests for the platform preferences bridge.
package preferences

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestStateCarriesFallbackProviderContractAndReadsOlderJSON(t *testing.T) {
	want := State{
		Page:                     General,
		HasEnabledExternalIME:    true,
		FallbackProviders:        []FallbackProviderOption{{Key: "groq", Label: "Groq"}},
		SelectedFallbackProvider: "groq",
		Login:                    true,
		PermissionScrollRequest:  7,
		ManagePermissionID:       2,
	}
	raw, err := json.Marshal(want)
	testutil.NoError(t, err)
	var got State
	testutil.NoError(t, json.Unmarshal(raw, &got))
	if got.HasEnabledExternalIME != want.HasEnabledExternalIME || len(got.FallbackProviders) != 1 ||
		got.FallbackProviders[0] != want.FallbackProviders[0] || got.SelectedFallbackProvider != want.SelectedFallbackProvider ||
		got.PermissionScrollRequest != want.PermissionScrollRequest || got.ManagePermissionID != want.ManagePermissionID {
		t.Fatalf("fallback state round trip = %+v", got)
	}

	var older State
	testutil.NoError(t, json.Unmarshal([]byte(`{"Page":"general","Login":true}`), &older), "older state JSON was rejected")
	if !older.Login || older.HasEnabledExternalIME || len(older.FallbackProviders) != 0 || older.SelectedFallbackProvider != "" ||
		older.PermissionScrollRequest != 0 || older.ManagePermissionID != 0 {
		t.Fatalf("older state JSON did not retain defaults: %+v", older)
	}
}

func TestCallbacksExposeFallbackProviderSelection(t *testing.T) {
	var selected int
	callbacks := Callbacks{FallbackProvider: func(index int) { selected = index }}
	if callbacks.FallbackProvider == nil {
		t.Fatal("fallback provider callback is missing")
	}
	callbacks.FallbackProvider(2)
	if selected != 2 {
		t.Fatalf("fallback provider callback index = %d, want 2", selected)
	}
}

func TestStateCarriesLocalTextCleanupPreferencesAndDefaultsOlderJSONOff(t *testing.T) {
	want := State{
		Page:             General,
		CleanupEnabled:   true,
		CleanupSpacing:   true,
		CleanupFilenames: true,
	}
	raw, err := json.Marshal(want)
	testutil.NoError(t, err)
	var got State
	testutil.NoError(t, json.Unmarshal(raw, &got))
	if !got.CleanupEnabled || !got.CleanupSpacing || !got.CleanupFilenames {
		t.Fatalf("cleanup state round trip = %+v", got)
	}

	var older State
	testutil.NoError(t, json.Unmarshal([]byte(`{"Page":"general","Login":true}`), &older))
	if older.CleanupEnabled || older.CleanupSpacing || older.CleanupFilenames {
		t.Fatalf("older state enabled local cleanup: %+v", older)
	}
}

func TestCallbacksExposeLocalTextCleanupPreferences(t *testing.T) {
	var enabled, spacing, filenames bool
	callbacks := Callbacks{
		CleanupEnabled:   func(value bool) { enabled = value },
		CleanupSpacing:   func(value bool) { spacing = value },
		CleanupFilenames: func(value bool) { filenames = value },
	}
	callbacks.CleanupEnabled(true)
	callbacks.CleanupSpacing(true)
	callbacks.CleanupFilenames(true)
	if !enabled || !spacing || !filenames {
		t.Fatalf("cleanup callbacks did not report enabled values: %t/%t/%t", enabled, spacing, filenames)
	}
}

func TestStateCarriesEarlyLocalPiecesAndDefaultsOlderJSONOff(t *testing.T) {
	want := State{Page: General, EarlyLocalPieces: true}
	raw, err := json.Marshal(want)
	testutil.NoError(t, err)
	var got State
	testutil.NoError(t, json.Unmarshal(raw, &got))
	if !got.EarlyLocalPieces {
		t.Fatalf("early local pieces state round trip = %+v", got)
	}

	var older State
	testutil.NoError(t, json.Unmarshal([]byte(`{"Page":"general","Login":true}`), &older))
	if older.EarlyLocalPieces {
		t.Fatalf("older state JSON enabled early local pieces: %+v", older)
	}
}

func TestCallbacksExposeEarlyLocalPieces(t *testing.T) {
	var enabled bool
	callbacks := Callbacks{EarlyLocalPieces: func(value bool) { enabled = value }}
	if callbacks.EarlyLocalPieces == nil {
		t.Fatal("early local pieces callback is missing")
	}
	callbacks.EarlyLocalPieces(true)
	if !enabled {
		t.Fatal("early local pieces callback did not report enabled")
	}
}

func TestNativeEarlyLocalPiecesControlHasAccessibleContract(t *testing.T) {
	source, err := os.ReadFile("native/SettingsForm.swift")
	testutil.NoError(t, err)
	for _, contract := range []string{
		`experimentalLabel("长句提前识别")`,
		`var EarlyLocalPieces: Bool? = nil`,
		`.accessibilityIdentifier("dictation-early-local-pieces")`,
		`本机模型可在录音满 20 秒后按停顿分段，`,
		`可能增加耗电。`,
	} {
		if !strings.Contains(string(source), contract) {
			t.Errorf("native early local pieces form is missing contract %q", contract)
		}
	}
}

func TestSpeechRecognitionSectionKeepsEarlyPreferenceAndGatesManagementActions(t *testing.T) {
	state := State{Page: General, EarlyLocalPieces: true}
	raw, err := json.Marshal(state)
	testutil.NoError(t, err)
	var decoded State
	testutil.NoError(t, json.Unmarshal(raw, &decoded))
	if !decoded.EarlyLocalPieces || decoded.CanManageVocabulary || decoded.CanManageOfflineComponents {
		t.Fatalf("speech recognition state without available managers = %+v", decoded)
	}

	state.CanManageVocabulary = true
	state.CanManageOfflineComponents = true
	raw, err = json.Marshal(state)
	testutil.NoError(t, err)
	testutil.NoError(t, json.Unmarshal(raw, &decoded))
	if !decoded.CanManageVocabulary || !decoded.CanManageOfflineComponents || !decoded.EarlyLocalPieces {
		t.Fatalf("speech recognition management state round trip = %+v", decoded)
	}

	source, err := os.ReadFile("native/SettingsForm.swift")
	testutil.NoError(t, err)
	form := string(source)
	for _, contract := range []string{
		`Text("语音识别")`,
		`Button("选择语言模型…") { changed(29, 0) }`, `Picker("整理模型", selection: dictationModelSelection(models))`, `Text(models[index].Label)`, `toggle(state.DictationPolish, kind: 28)`,
		`if state.CanManageVocabulary`,
		`Text("个人热词")`, `Button("管理…") { changed(26, 0) }`, `.accessibilityLabel("管理个人热词…")`,
		`.accessibilityIdentifier("speech-manage-vocabulary")`,
		`if state.CanManageOfflineComponents`,
		`Text("识别组件")`, `Button("管理…") { changed(27, 0) }`, `.accessibilityLabel("管理识别组件…")`,
		`.accessibilityIdentifier("speech-manage-offline-components")`,
		`experimentalLabel("长句提前识别")`,
		`本机模型可在录音满 20 秒后按停顿分段，可能增加耗电。`,
	} {
		if !strings.Contains(form, contract) {
			t.Errorf("speech recognition section is missing contract %q", contract)
		}
	}
	if count := strings.Count(form, `experimentalLabel("长句提前识别")`); count != 1 {
		t.Errorf("long-sentence preference appears %d times in the native form, want exactly once", count)
	}
	if count := strings.Count(form, `Text("语音识别")`); count != 1 {
		t.Errorf("speech recognition heading appears %d times in the native form, want exactly once", count)
	}
}

func TestNativeTextCleanupControlsKeepAccessibleLabelsAndMasterGate(t *testing.T) {
	source, err := os.ReadFile("native/SettingsForm.swift")
	testutil.NoError(t, err)
	for _, contract := range []string{
		`Toggle("启用本机定稿整理"`,
		`.accessibilityIdentifier("dictation-cleanup-enabled")`,
		`.accessibilityHint("只使用本机固定规则处理最终文字`,
		`Toggle("中英文与数字间距"`,
		`.accessibilityIdentifier("dictation-cleanup-spacing")`,
		`Toggle("文件名格式"`,
		`.accessibilityIdentifier("dictation-cleanup-filenames")`,
		`.disabled(!enabled)`,
	} {
		if !strings.Contains(string(source), contract) {
			t.Errorf("native text cleanup form is missing accessibility contract %q", contract)
		}
	}
}

func TestFallbackProviderCallbackIndexUsesClosedRange(t *testing.T) {
	for _, index := range []int{0, 1, 2} {
		if !validFallbackProviderIndex(index, 2) {
			t.Errorf("index %d should be accepted for 2 providers", index)
		}
	}
	for _, index := range []int{-1, 3} {
		if validFallbackProviderIndex(index, 2) {
			t.Errorf("index %d should be rejected for 2 providers", index)
		}
	}
}
