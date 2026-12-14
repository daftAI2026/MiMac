// [INPUT] Native preference state and historical JSON snapshots.
// [OUTPUT] Contract checks for serialization compatibility.
// [POS] Tests for the platform preferences bridge.
package preferences

import (
	"encoding/json"
	"testing"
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
	if err != nil {
		t.Fatal(err)
	}
	var got State
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.HasEnabledExternalIME != want.HasEnabledExternalIME || len(got.FallbackProviders) != 1 ||
		got.FallbackProviders[0] != want.FallbackProviders[0] || got.SelectedFallbackProvider != want.SelectedFallbackProvider ||
		got.PermissionScrollRequest != want.PermissionScrollRequest || got.ManagePermissionID != want.ManagePermissionID {
		t.Fatalf("fallback state round trip = %+v", got)
	}

	var older State
	if err := json.Unmarshal([]byte(`{"Page":"general","Login":true}`), &older); err != nil {
		t.Fatalf("older state JSON was rejected: %v", err)
	}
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
