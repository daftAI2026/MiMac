//go:build darwin

package preferences

import (
	"slices"
	"testing"
)

func TestDictationFallbackCallbackKinds(t *testing.T) {
	var providers []int
	var automatic []bool
	var cleanupEnabled, cleanupSpacing, cleanupFilenames []bool
	var earlyLocalPieces []bool
	c := Control{
		fallbackProviders: []FallbackProviderOption{{Key: "one"}, {Key: "two"}},
		callbacks: Callbacks{
			FallbackProvider:           func(index int) { providers = append(providers, index) },
			AutomaticDictationFallback: func(enabled bool) { automatic = append(automatic, enabled) },
			CleanupEnabled:             func(enabled bool) { cleanupEnabled = append(cleanupEnabled, enabled) },
			CleanupSpacing:             func(enabled bool) { cleanupSpacing = append(cleanupSpacing, enabled) },
			CleanupFilenames:           func(enabled bool) { cleanupFilenames = append(cleanupFilenames, enabled) },
			EarlyLocalPieces:           func(enabled bool) { earlyLocalPieces = append(earlyLocalPieces, enabled) },
		},
	}
	for _, value := range []int32{-1, 0, 1, 2, 3} {
		c.dispatchChange(20, value)
		c.dispatchChange(21, value)
		c.dispatchChange(22, value)
		c.dispatchChange(23, value)
		c.dispatchChange(24, value)
		c.dispatchChange(25, value)
	}
	wantBools := []bool{false, true}
	if !slices.Equal(providers, []int{0, 1, 2}) || !slices.Equal(automatic, wantBools) ||
		!slices.Equal(cleanupEnabled, wantBools) || !slices.Equal(cleanupSpacing, wantBools) || !slices.Equal(cleanupFilenames, wantBools) {
		t.Fatalf("provider indices = %v, automatic = %v, cleanup = %v/%v/%v", providers, automatic, cleanupEnabled, cleanupSpacing, cleanupFilenames)
	}
	if !slices.Equal(earlyLocalPieces, wantBools) {
		t.Fatalf("early local pieces callbacks = %v, want %v", earlyLocalPieces, wantBools)
	}
	if c.MatchesFallbackProviders([]FallbackProviderOption{{Key: "two"}, {Key: "one"}}) {
		t.Fatal("reordered provider snapshot matched")
	}
	if !c.MatchesFallbackProviders([]FallbackProviderOption{{Key: "one"}, {Key: "two"}}) {
		t.Fatal("current provider snapshot did not match")
	}
}

func TestSpeechRecognitionManagementCallbackKinds(t *testing.T) {
	var vocabulary, components, models int
	c := Control{callbacks: Callbacks{
		ManageVocabulary:        func() { vocabulary++ },
		ChooseLanguageModel:     func() { models++ },
		ManageOfflineComponents: func() { components++ },
	}}
	for _, value := range []int32{-1, 0, 1} {
		c.dispatchChange(26, value)
		c.dispatchChange(27, value)
		c.dispatchChange(29, value)
	}
	if vocabulary != 1 || components != 1 || models != 1 {
		t.Fatalf("speech management callbacks = vocabulary %d, components %d, models %d; want 1 each", vocabulary, components, models)
	}
}

func TestPostStopLanguageModelIsAnIndependentToggle(t *testing.T) {
	var values []bool
	c := Control{callbacks: Callbacks{DictationPolish: func(on bool) { values = append(values, on) }}}
	for _, v := range []int32{-1, 0, 1, 2} {
		c.dispatchChange(28, v)
	}
	if !slices.Equal(values, []bool{false, true}) {
		t.Fatal(values)
	}
}

func TestDictationPickerDoesNotShareFallbackIndices(t *testing.T) {
	var calls []string
	c := Control{dictationModels: []DictationModelOption{{Key: "first"}, {Key: "second"}}, callbacks: Callbacks{DictationModel: func(v DictationModelOption) { calls = append(calls, v.Key) }}}
	for _, n := range []int32{-1, 0, 2, 3, 1} {
		c.dispatchChange(30, n)
	}
	if !slices.Equal(calls, []string{"second", "first"}) {
		t.Fatal(calls)
	}
}
