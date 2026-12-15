//go:build darwin

package preferences

import (
	"slices"
	"testing"
)

func TestDictationFallbackCallbackKinds(t *testing.T) {
	var providers []int
	var automatic []bool
	c := Control{
		fallbackProviders: []FallbackProviderOption{{Key: "one"}, {Key: "two"}},
		callbacks: Callbacks{
			FallbackProvider:           func(index int) { providers = append(providers, index) },
			AutomaticDictationFallback: func(enabled bool) { automatic = append(automatic, enabled) },
		},
	}
	for _, value := range []int32{-1, 0, 1, 2, 3} {
		c.dispatchChange(20, value)
		c.dispatchChange(21, value)
	}
	if !slices.Equal(providers, []int{0, 1, 2}) || !slices.Equal(automatic, []bool{false, true}) {
		t.Fatalf("provider indices = %v, automatic = %v", providers, automatic)
	}
	if c.MatchesFallbackProviders([]FallbackProviderOption{{Key: "two"}, {Key: "one"}}) {
		t.Fatal("reordered provider snapshot matched")
	}
	if !c.MatchesFallbackProviders([]FallbackProviderOption{{Key: "one"}, {Key: "two"}}) {
		t.Fatal("current provider snapshot did not match")
	}
}
