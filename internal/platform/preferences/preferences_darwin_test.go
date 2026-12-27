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
	c := Control{
		fallbackProviders: []FallbackProviderOption{{Key: "one"}, {Key: "two"}},
		callbacks: Callbacks{
			FallbackProvider:           func(index int) { providers = append(providers, index) },
			AutomaticDictationFallback: func(enabled bool) { automatic = append(automatic, enabled) },
			CleanupEnabled:             func(enabled bool) { cleanupEnabled = append(cleanupEnabled, enabled) },
			CleanupSpacing:             func(enabled bool) { cleanupSpacing = append(cleanupSpacing, enabled) },
			CleanupFilenames:           func(enabled bool) { cleanupFilenames = append(cleanupFilenames, enabled) },
		},
	}
	for _, value := range []int32{-1, 0, 1, 2, 3} {
		c.dispatchChange(20, value)
		c.dispatchChange(21, value)
		c.dispatchChange(22, value)
		c.dispatchChange(23, value)
		c.dispatchChange(24, value)
	}
	wantBools := []bool{false, true}
	if !slices.Equal(providers, []int{0, 1, 2}) || !slices.Equal(automatic, wantBools) ||
		!slices.Equal(cleanupEnabled, wantBools) || !slices.Equal(cleanupSpacing, wantBools) || !slices.Equal(cleanupFilenames, wantBools) {
		t.Fatalf("provider indices = %v, automatic = %v, cleanup = %v/%v/%v", providers, automatic, cleanupEnabled, cleanupSpacing, cleanupFilenames)
	}
	if c.MatchesFallbackProviders([]FallbackProviderOption{{Key: "two"}, {Key: "one"}}) {
		t.Fatal("reordered provider snapshot matched")
	}
	if !c.MatchesFallbackProviders([]FallbackProviderOption{{Key: "one"}, {Key: "two"}}) {
		t.Fatal("current provider snapshot did not match")
	}
}
