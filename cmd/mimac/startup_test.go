package main

import (
	"os"
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestPlanInitialSettingsKeepsDiagnosticsSeparateFromFirstRun(t *testing.T) {
	for _, tc := range []struct {
		name          string
		showSpecified bool
		showRequested bool
		firstRun      bool
		wantOpen      bool
		wantFirstRun  bool
	}{
		{name: "ordinary first run", firstRun: true, wantOpen: true, wantFirstRun: true},
		{name: "ordinary with saved configuration", firstRun: false},
		{name: "explicit false suppresses first run", showSpecified: true, firstRun: true},
		{name: "explicit true shows diagnostic window", showSpecified: true, showRequested: true, firstRun: true, wantOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := planInitialSettings(tc.showSpecified, tc.showRequested, tc.firstRun)
			if got.open != tc.wantOpen || got.firstRun != tc.wantFirstRun {
				t.Fatalf("plan = %+v, want open=%t firstRun=%t", got, tc.wantOpen, tc.wantFirstRun)
			}
		})
	}
}

func TestFirstRunSettingsPageUsesMappingsPage(t *testing.T) {
	if got := firstRunSettingsPage(initialSettingsPlan{open: true, firstRun: true}); got != pageMappings {
		t.Fatalf("first-run page = %q, want %q", got, pageMappings)
	}
	if got := firstRunSettingsPage(initialSettingsPlan{open: true}); got != "" {
		t.Fatalf("diagnostic page override = %q, want default page", got)
	}
}

func TestFirstRunSettingsRequiredRequiresNoSavedHostToolMappingOrAudioConfig(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		filepath.Join(root, "preferences.json"),
		filepath.Join(root, "tools.json"),
		filepath.Join(root, "mappings.json"),
		filepath.Join(root, "audio-backend.json"),
	}
	if !firstRunSettingsRequired(false, paths...) {
		t.Fatal("missing configuration should request the initial settings window")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			testutil.NoError(t, os.WriteFile(path, []byte("{}"), 0600))
			if firstRunSettingsRequired(false, paths...) {
				t.Fatal("existing user configuration should suppress automatic settings")
			}
			testutil.NoError(t, os.Remove(path))
		})
	}
}

func TestFirstRunSettingsRequiredSuppressesRepeatAfterPreferencesAreSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if firstRunSettingsRequired(false, path) != true {
		t.Fatal("missing preferences should request the initial settings window")
	}
	s := shell{preferencesState: preferencesState{value: defaultHostPreferences(), path: path}}
	testutil.NoError(t, s.markFirstRunSettingsShown())
	if firstRunSettingsRequired(false, path) {
		t.Fatal("saved default preferences should suppress another automatic first run")
	}
	if firstRunSettingsRequired(true, path) {
		t.Fatal("a failed preference load should not trigger an automatic write or window")
	}
}
