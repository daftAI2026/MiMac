package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

func readVoicePresentationJSON(t *testing.T, value hostPreferences) voicePresentationMode {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	mode, ok := fields["voice_presentation"].(string)
	if !ok {
		t.Fatalf("voice presentation preference is missing from saved settings: %s", data)
	}
	if _, exists := fields["show_voice_overlay"]; exists {
		t.Fatalf("saved settings retained the legacy boolean instead of one enum: %s", data)
	}
	return voicePresentationMode(mode)
}

func TestVoicePresentationPreferenceDefaultAndLegacyMigration(t *testing.T) {
	if got := readVoicePresentationJSON(t, defaultHostPreferences()); got != voicePresentationMiMacSphere {
		t.Fatalf("new settings presentation = %q, want MiMac sphere", got)
	}

	cases := []struct {
		name string
		json string
		want voicePresentationMode
	}{
		{name: "v1 missing value keeps original default", json: `{"version":1,"show_in_dock":true,"appearance":"system"}`, want: voicePresentationMiMacSphere},
		{name: "v1 explicit on keeps original display", json: `{"version":1,"show_in_dock":false,"show_voice_overlay":true}`, want: voicePresentationMiMacSphere},
		{name: "v1 explicit off follows voice tool", json: `{"version":1,"show_in_dock":true,"show_voice_overlay":false}`, want: voicePresentationFollowTool},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preferences.json")
			original := []byte(tc.json)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := readHostPreferences(path)
			if err != nil {
				t.Fatal(err)
			}
			if got.Version != preferencesVersion || got.VoicePresentation != tc.want {
				t.Fatalf("migrated preference = %+v, want version %d mode %q", got, preferencesVersion, tc.want)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(original) {
				t.Fatalf("reading legacy settings wrote a migration: got %q, want %q", after, original)
			}
		})
	}
}

func TestVoicePresentationPreferenceThreeModeRoundTrip(t *testing.T) {
	modes := []voicePresentationMode{
		voicePresentationMiMacSphere,
		voicePresentationDotBar,
		voicePresentationFollowTool,
	}
	for _, mode := range modes {
		t.Run(string(mode), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preferences.json")
			value := defaultHostPreferences()
			value.ShowInDock = true
			value.VoicePresentation = mode
			if err := saveHostPreferences(path, value); err != nil {
				t.Fatal(err)
			}
			if got := readVoicePresentationJSON(t, value); got != mode {
				t.Fatalf("serialized presentation = %q, want %q", got, mode)
			}
			got, err := readHostPreferences(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != value {
				t.Fatalf("round-trip preferences = %+v, want %+v", got, value)
			}
		})
	}
}

func TestLiveTextPreferenceDefaultsOffAndRemainsIndependent(t *testing.T) {
	if defaultHostPreferences().ShowLiveText {
		t.Fatal("live text should be opt-in")
	}
	for _, mode := range []voicePresentationMode{voicePresentationMiMacSphere, voicePresentationDotBar, voicePresentationFollowTool} {
		t.Run(string(mode), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preferences.json")
			value := defaultHostPreferences()
			value.VoicePresentation = mode
			value.ShowLiveText = true
			if err := saveHostPreferences(path, value); err != nil {
				t.Fatal(err)
			}
			got, err := readHostPreferences(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != value {
				t.Fatalf("live text preference was coupled to presentation mode: got %+v, want %+v", got, value)
			}
		})
	}
}

func TestDotAtBottomPreferenceDefaultsToTopAndPersistsIndependently(t *testing.T) {
	defaults := defaultHostPreferences()
	if defaults.DotAtBottom {
		t.Fatal("dot position should default to the screen top")
	}
	data, err := json.Marshal(defaults)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if _, exists := saved["dot_at_bottom"]; exists {
		t.Fatalf("default top position changed the established settings shape: %s", data)
	}

	path := filepath.Join(t.TempDir(), "preferences.json")
	want := defaults
	want.VoicePresentation = voicePresentationDotBar
	want.ShowLiveText = true
	want.DotAtBottom = true
	if err := saveHostPreferences(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("top/bottom preference round-trip = %+v, want %+v", got, want)
	}
}

func TestApplyDotPlacementPersistsAndProjectsSelectedEdge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	s := shell{preferencesState: preferencesState{value: defaultHostPreferences(), path: path}}
	if err := s.applyDotPlacement(true); err != nil {
		t.Fatal(err)
	}
	if frame := s.voiceOverlayFrameAt(time.Now()); !frame.DotAtBottom {
		t.Fatalf("overlay frame lost the saved bottom position: %+v", frame)
	}
	got, err := readHostPreferences(path)
	if err != nil || !got.DotAtBottom {
		t.Fatalf("saved bottom position = %+v, %v", got, err)
	}
	if err := s.applyDotPlacement(false); err != nil {
		t.Fatal(err)
	}
	got, err = readHostPreferences(path)
	if err != nil || got.DotAtBottom {
		t.Fatalf("saved top position = %+v, %v", got, err)
	}
}

func TestDotColorAndSizePreferencesPersistAndReachTheOverlayFrame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	s := shell{preferencesState: preferencesState{value: defaultHostPreferences(), path: path}}
	if got := s.preferencesState.value; got.effectiveDotSaturation() != 1 || got.effectiveDotDimensions() != defaultVoiceDotDimensions() {
		t.Fatalf("default dot saturation/dimensions = %v/%+v, want 1.0 and 112/76/26", got.effectiveDotSaturation(), got.effectiveDotDimensions())
	}
	for _, saturation := range []float64{0, 0.5, 1, 1.75, 2.5} {
		if err := s.applyDotSaturation(saturation); err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{-1, 0, 1} {
			if err := s.applyDotSize(size); err != nil {
				t.Fatal(err)
			}
			wantDims, _ := dotSizePresetDimensions(size)
			frame := s.voiceOverlayFrameAt(time.Now())
			if frame.dotSaturation() != float32(saturation) || frame.dotDimensions() != wantDims {
				t.Fatalf("frame dot saturation/dims = %v/%+v, want %v/%+v", frame.dotSaturation(), frame.dotDimensions(), saturation, wantDims)
			}
			got, err := readHostPreferences(path)
			if err != nil || got.effectiveDotSaturation() != saturation || got.effectiveDotDimensions() != wantDims {
				t.Fatalf("saved dot saturation/dims = %v/%+v, %v; want %v/%+v", got.effectiveDotSaturation(), got.effectiveDotDimensions(), err, saturation, wantDims)
			}
		}
	}

	// Independent recording width, processing width and height persist cleanly.
	if err := s.applyDotRecordingWidth(240); err != nil {
		t.Fatal(err)
	}
	if err := s.applyDotProcessingWidth(48); err != nil {
		t.Fatal(err)
	}
	if err := s.applyDotHeight(38); err != nil {
		t.Fatal(err)
	}
	wantCustom := voiceDotDimensions{RecordingWidth: 240, ProcessingWidth: 48, Height: 38}
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.dotDimensions() != wantCustom {
		t.Fatalf("frame custom dimensions = %+v, want %+v", frame.dotDimensions(), wantCustom)
	}
	got, err := readHostPreferences(path)
	if err != nil || got.effectiveDotDimensions() != wantCustom {
		t.Fatalf("saved custom dimensions = %+v, %v; want %+v", got.effectiveDotDimensions(), err, wantCustom)
	}

	// Defaults omit dot_saturation and dimension fields; explicit 0 saturation persists.
	if err := s.applyDotSaturation(1); err != nil {
		t.Fatal(err)
	}
	if err := s.applyDotSize(0); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"dot_saturation", "dot_recording_width", "dot_processing_width", "dot_height", "dot_color", "dot_size"} {
		if _, exists := fields[key]; exists {
			t.Fatalf("default %s should be omitted from JSON: %s", key, data)
		}
	}
	if err := s.applyDotSaturation(0); err != nil {
		t.Fatal(err)
	}
	if err := s.applyDotSize(1); err != nil {
		t.Fatal(err)
	}
	got, err = readHostPreferences(path)
	if err != nil || got.effectiveDotSaturation() != 0 {
		t.Fatalf("monochrome saturation round-trip = %v, %v; want 0", got.effectiveDotSaturation(), err)
	}

	if !validDotColor(0) || !validDotColor(1) || !validDotColor(2) || validDotColor(3) {
		t.Fatal("dot color selection validation accepted an unsupported saturation level")
	}
	if !validDotSaturation(0) || !validDotSaturation(1) || !validDotSaturation(2.5) ||
		validDotSaturation(-0.01) || validDotSaturation(2.51) || validDotSaturation(math.NaN()) || validDotSaturation(math.Inf(1)) {
		t.Fatal("dot saturation validation accepted an unsupported value")
	}
	if !validDotSize(-1) || !validDotSize(0) || !validDotSize(1) || validDotSize(2) {
		t.Fatal("dot size selection validation accepted an unsupported size")
	}
	if !validDotRecordingWidth(40) || !validDotRecordingWidth(280) || validDotRecordingWidth(39) || validDotRecordingWidth(281) ||
		!validDotProcessingWidth(26) || !validDotProcessingWidth(280) || validDotProcessingWidth(25) || validDotProcessingWidth(281) ||
		!validDotHeight(14) || !validDotHeight(40) || validDotHeight(13) || validDotHeight(41) {
		t.Fatal("dot dimension validation accepted an out-of-range value")
	}

	if err := s.applyDotColor(3); err == nil {
		t.Fatal("accepted an unsupported dot color")
	}
	if err := s.applyDotSaturation(2.6); err == nil {
		t.Fatal("accepted an unsupported dot saturation")
	}
	if err := s.applyDotSize(2); err == nil {
		t.Fatal("accepted an unsupported dot size")
	}
	if err := s.applyDotRecordingWidth(300); err == nil {
		t.Fatal("accepted an out-of-range recording width")
	}
	if err := s.applyDotProcessingWidth(10); err == nil {
		t.Fatal("accepted an out-of-range processing width")
	}
	if err := s.applyDotHeight(42); err == nil {
		t.Fatal("accepted an out-of-range height")
	}
	wantLarge, _ := dotSizePresetDimensions(1)
	got, err = readHostPreferences(path)
	if err != nil || got.effectiveDotSaturation() != 0 || got.effectiveDotDimensions() != wantLarge {
		t.Fatalf("rejected dot selection changed persisted state: %+v, %v", got, err)
	}
}

func TestLegacyDotSizePresetMapsToDimensionsWithoutMigrationWrite(t *testing.T) {
	for _, preset := range []int{-1, 0, 1} {
		want, _ := dotSizePresetDimensions(preset)
		path := filepath.Join(t.TempDir(), "preferences.json")
		raw, err := json.Marshal(map[string]any{
			"version":            2,
			"show_in_dock":       false,
			"voice_presentation": "dot-bar",
			"dot_size":           preset,
			"appearance":         "system",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readHostPreferences(path)
		if err != nil || got.effectiveDotDimensions() != want {
			t.Fatalf("legacy dot_size %d mapped to %+v, %v; want %+v", preset, got.effectiveDotDimensions(), err, want)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(raw) {
			t.Fatalf("reading legacy dot_size modified file: %q", after)
		}
	}
}

func TestLegacyDotColorPresetMapsToContinuousSaturationWithoutMigrationWrite(t *testing.T) {
	cases := []struct {
		preset int
		want   float64
	}{
		{preset: 0, want: 1},
		{preset: 1, want: 0.5},
		{preset: 2, want: 0},
	}
	for _, tc := range cases {
		path := filepath.Join(t.TempDir(), "preferences.json")
		raw, err := json.Marshal(map[string]any{
			"version":            2,
			"show_in_dock":       false,
			"voice_presentation": "dot-bar",
			"dot_color":          tc.preset,
			"appearance":         "system",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readHostPreferences(path)
		if err != nil || got.effectiveDotSaturation() != tc.want {
			t.Fatalf("legacy dot_color %d mapped to saturation %v, %v; want %v", tc.preset, got.effectiveDotSaturation(), err, tc.want)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(raw) {
			t.Fatalf("reading legacy dot_color modified file: %q", after)
		}
	}
}

func TestDotColorChoicesOnlySetThePaletteSaturationMultiplier(t *testing.T) {
	cases := []struct {
		choice int
		want   float32
	}{
		{choice: 0, want: 1},
		{choice: 1, want: 0.5},
		{choice: 2, want: 0},
	}
	for _, tc := range cases {
		if got := dotColorSaturation(tc.choice); got != tc.want {
			t.Errorf("dot color choice %d saturation = %v, want %v", tc.choice, got, tc.want)
		}
	}
	if got := dotColorSaturation(99); got != 1 {
		t.Fatalf("unknown color choice saturation = %v, want the original palette", got)
	}
}

func TestChangingVoicePresentationKeepsExperimentalAndDotPreferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	want := defaultHostPreferences()
	want.VoicePresentation = voicePresentationDotBar
	want.ShowLiveText = true
	want.LocalCaptionFallback = true
	want.OnlyShowMiMacVoicePrompt = true
	want.DotAtBottom = true
	want.setDotSaturation(0.5)
	want.setDotDimensions(voiceDotDimensions{RecordingWidth: 160, ProcessingWidth: 96, Height: 30})
	s := shell{preferencesState: preferencesState{value: want, path: path}}

	if err := s.applyVoicePresentationPreference(voicePresentationFollowTool); err != nil {
		t.Fatal(err)
	}
	want.VoicePresentation = voicePresentationFollowTool
	if got := s.preferencesState.value; got != want {
		t.Fatalf("switching to the tool's presentation changed hidden preferences: got %+v, want %+v", got, want)
	}
	if got, err := readHostPreferences(path); err != nil || got != want {
		t.Fatalf("saved settings after switching presentation = %+v, %v; want %+v", got, err, want)
	}

	if err := s.applyVoicePresentationPreference(voicePresentationDotBar); err != nil {
		t.Fatal(err)
	}
	want.VoicePresentation = voicePresentationDotBar
	if got := s.preferencesState.value; got != want {
		t.Fatalf("switching back to the dot bar changed hidden preferences: got %+v, want %+v", got, want)
	}
}

func TestLegacyPreferencesDefaultDotAppearanceWithoutMigrationWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":2,"show_in_dock":false,"voice_presentation":"dot-bar","appearance":"system"}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil || got.effectiveDotSaturation() != 1 || got.effectiveDotDimensions() != defaultVoiceDotDimensions() {
		t.Fatalf("legacy dot appearance defaults = saturation %v dims %+v, %v", got.effectiveDotSaturation(), got.effectiveDotDimensions(), err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != string(original) {
		t.Fatalf("legacy preferences were modified during load: %q, %v", data, err)
	}
}

func TestVoicePresentationNativeSelectionMapsThreeModesAndRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		mode  voicePresentationMode
		index int
	}{
		{mode: voicePresentationMiMacSphere, index: 0},
		{mode: voicePresentationDotBar, index: 1},
		{mode: voicePresentationFollowTool, index: 2},
	}
	for _, tc := range cases {
		index, ok := voicePresentationIndex(tc.mode)
		if !ok || index != tc.index {
			t.Fatalf("native index for %q = %d, %v; want %d, true", tc.mode, index, ok, tc.index)
		}
		mode, ok := voicePresentationModeForIndex(index)
		if !ok || mode != tc.mode {
			t.Fatalf("mode for native index %d = %q, %v; want %q, true", index, mode, ok, tc.mode)
		}
	}
	if _, ok := voicePresentationIndex("unknown"); ok {
		t.Fatal("unknown mode was accepted by the native selection mapping")
	}
	if _, ok := voicePresentationModeForIndex(3); ok {
		t.Fatal("out-of-range native selection index was accepted")
	}
}

func TestVoicePresentationPreferenceRejectsInvalidV2ModeWithoutChangingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	original := []byte(`{"version":2,"show_in_dock":false,"voice_presentation":"unknown","appearance":"system"}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHostPreferences(path); err == nil {
		t.Fatal("readHostPreferences accepted an unknown voice presentation mode")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("invalid settings changed: got %q, want %q", after, original)
	}
}

func TestVoicePresentationPreferenceRejectsMixedV1AndV2Fields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	contents := []byte(`{"version":2,"show_in_dock":false,"voice_presentation":"mimac-sphere","show_voice_overlay":false}`)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHostPreferences(path); err == nil {
		t.Fatal("readHostPreferences accepted both new and legacy preference fields")
	}
}

func TestVoicePresentationPreferenceKeepsAppearanceAndDockWhileChangingMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	want := hostPreferences{
		Version: preferencesVersion, ShowInDock: true,
		VoicePresentation: voicePresentationMiMacSphere, Appearance: mygo.ThemeDark, TextSize: 1,
	}
	if err := saveHostPreferences(path, want); err != nil {
		t.Fatal(err)
	}
	next := want
	next.VoicePresentation = voicePresentationDotBar
	if err := saveHostPreferences(path, next); err != nil {
		t.Fatal(err)
	}
	got, err := readHostPreferences(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != next {
		t.Fatalf("settings after presentation change = %+v, want %+v", got, next)
	}
}
