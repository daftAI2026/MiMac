package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"mimac.local/mimac/internal/voicetools"
)

func TestProjectInputBindingsKeepsLegacyRulesWithoutWriting(t *testing.T) {
	profile := emptyProfile()
	profile.Profiles[legacyXiaomiProfileID] = map[string]string{
		"hid:0007:0051": "",
		"hid:0007:0052": "Control+1",
	}
	profile.Profiles["future-device"] = map[string]string{"button-a": "Home"}
	profile.ToolActions = map[string]map[string]voicetools.ActionRef{
		legacyXiaomiProfileID: {
			"hid:0007:0050": {ToolID: "voice-tool", ActionID: "dictate", CandidateRaw: "Control+K"},
		},
	}
	path := filepath.Join(t.TempDir(), "input-bindings.json")

	got, err := projectInputBindings(profile, true, true, []string{legacyXiaomiProfileID, "keyboard"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.Revision != 0 {
		t.Fatalf("projected version/revision = %d/%d, want 1/0", got.Version, got.Revision)
	}
	if got.Devices[legacyXiaomiProfileID].Intent != inputIntentOff {
		t.Fatalf("legacy manually disabled Xiaomi intent = %q, want off", got.Devices[legacyXiaomiProfileID].Intent)
	}
	if got.Devices["keyboard"].Intent != inputIntentOff {
		t.Fatalf("new device intent = %q, want off", got.Devices["keyboard"].Intent)
	}
	compiled, err := got.mappingProfile()
	if err != nil {
		t.Fatal(err)
	}
	wantProfiles := maps.Clone(profile.Profiles)
	wantProfiles["keyboard"] = map[string]string{}
	if !reflect.DeepEqual(compiled.Profiles, wantProfiles) || !reflect.DeepEqual(compiled.ToolActions, profile.ToolActions) {
		t.Fatalf("projected mapping rules were lost: got %#v, want %#v", compiled, profile)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("projection wrote a file: stat error=%v", err)
	}

	legacyUser, err := projectInputBindings(profile, false, true, []string{legacyXiaomiProfileID})
	if err != nil {
		t.Fatal(err)
	}
	if legacyUser.Devices[legacyXiaomiProfileID].Intent != inputIntentAuto {
		t.Fatalf("legacy user intent = %q, want auto", legacyUser.Devices[legacyXiaomiProfileID].Intent)
	}
	if legacyUser.Devices["future-device"].Intent != inputIntentOff {
		t.Fatalf("stored non-Xiaomi profile intent = %q, want off", legacyUser.Devices["future-device"].Intent)
	}
}

func TestInputBindingsRoundTripAndAtomicPrivateSave(t *testing.T) {
	value, err := projectInputBindings(emptyProfile(), false, false, []string{legacyXiaomiProfileID})
	if err != nil {
		t.Fatal(err)
	}
	value.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: inputIntentOn}
	value.Revision = 1
	path := filepath.Join(t.TempDir(), "input-bindings.json")
	if err := saveInputBindings(path, 0, value); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("saved mode = %04o, want 0600", got)
	}
	loaded, err := readInputBindings(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, value) {
		t.Fatalf("round trip = %#v, want %#v", loaded, value)
	}

	invalid := value
	invalid.Devices = map[string]inputDeviceBinding{legacyXiaomiProfileID: {Intent: "sometimes"}}
	invalid.Revision = 2
	if err := saveInputBindings(path, 1, invalid); err == nil {
		t.Fatal("save accepted an unsupported intent")
	}
	loadedAfterFailure, err := readInputBindings(path)
	if err != nil || !reflect.DeepEqual(loadedAfterFailure, value) {
		t.Fatalf("invalid save changed existing config: got %#v, err=%v", loadedAfterFailure, err)
	}
}

func TestLoadAndFirstMappingEditUseUnifiedFileWithoutTouchingLegacyFiles(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "mappings.json")
	preferencesPath := filepath.Join(dir, "preferences.json")
	bindingsPath := filepath.Join(dir, "input-bindings.json")
	legacyProfile := emptyProfile()
	legacyProfile.Profiles[legacyXiaomiProfileID] = map[string]string{
		"hid:0007:0051": "",
		"hid:0007:0052": "Control+1",
	}
	legacyProfile.ToolActions = map[string]map[string]voicetools.ActionRef{
		legacyXiaomiProfileID: {
			"hid:0007:0050": {ToolID: "voice-tool", ActionID: "dictate", CandidateRaw: "Control+K"},
		},
	}
	if err := saveProfile(legacyPath, legacyProfile); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(preferencesPath, []byte(`{"legacy":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	legacyBefore := mustInputBindingsTestRead(t, legacyPath)
	preferencesBefore := mustInputBindingsTestRead(t, preferencesPath)

	projected, profile, err := loadInputBindings(
		bindingsPath, legacyPath, preferencesPath, false, false,
		[]string{legacyXiaomiProfileID, "keyboard"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if projected.Devices[legacyXiaomiProfileID].Intent != inputIntentAuto || projected.Revision != 0 {
		t.Fatalf("legacy Xiaomi projection = %+v", projected.Devices[legacyXiaomiProfileID])
	}
	if projected.Devices["keyboard"].Intent != inputIntentOff {
		t.Fatalf("new device intent = %q, want off", projected.Devices["keyboard"].Intent)
	}
	if _, err := os.Stat(bindingsPath); !os.IsNotExist(err) {
		t.Fatalf("read-only migration created unified file: %v", err)
	}

	s := &shell{
		settingsState: settingsState{
			profile: profile, mappingPath: legacyPath, inputBindingsPath: bindingsPath,
			bindings: projected,
		},
		selectedProfile: legacyXiaomiProfileID,
		deviceProfiles:  []devicePlugin{{Profile: mappingTestProfile()}},
	}
	s.saveMapping("hid:0007:0052", "Control+2")
	if s.mappingError != "" {
		t.Fatalf("mapping edit failed: %s", s.mappingError)
	}
	saved, err := readInputBindings(bindingsPath)
	if err != nil || saved.Revision != 1 {
		t.Fatalf("first edit did not create revision 1 config: %+v, err=%v", saved, err)
	}
	savedProfile, err := saved.mappingProfile()
	if err != nil || savedProfile.Profiles[legacyXiaomiProfileID]["hid:0007:0052"] != "Control+2" ||
		savedProfile.ToolActions[legacyXiaomiProfileID]["hid:0007:0050"].ActionID != "dictate" {
		t.Fatalf("unified edit lost mapping or tool reference: profile=%+v err=%v", savedProfile, err)
	}
	if !reflect.DeepEqual(mustInputBindingsTestRead(t, legacyPath), legacyBefore) ||
		!reflect.DeepEqual(mustInputBindingsTestRead(t, preferencesPath), preferencesBefore) {
		t.Fatal("first unified edit rewrote a legacy file")
	}
}

func TestCorruptUnifiedFileBlocksLegacyFallbackAndKeepsBothFiles(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "mappings.json")
	bindingsPath := filepath.Join(dir, "input-bindings.json")
	legacyProfile := emptyProfile()
	legacyProfile.Profiles[legacyXiaomiProfileID] = map[string]string{"hid:0007:0052": "Control+1"}
	if err := saveProfile(legacyPath, legacyProfile); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"version":2,"revision":3,"devices":{"xiaomi-rc003":{"intent":"on"}}}`)
	if err := os.WriteFile(bindingsPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	legacyBefore := mustInputBindingsTestRead(t, legacyPath)
	if _, _, err := loadInputBindings(bindingsPath, legacyPath, "", false, false, []string{legacyXiaomiProfileID}); err == nil {
		t.Fatal("future unified config silently fell back to mappings.json")
	}
	if !reflect.DeepEqual(mustInputBindingsTestRead(t, bindingsPath), original) ||
		!reflect.DeepEqual(mustInputBindingsTestRead(t, legacyPath), legacyBefore) {
		t.Fatal("failed load rewrote an input configuration")
	}
}

func mustInputBindingsTestRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInputBindingsRejectFutureVersionWithoutRewritingOrFallingBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input-bindings.json")
	original := []byte(`{"version":2,"revision":8,"devices":{"xiaomi-rc003":{"intent":"on"}}}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readInputBindings(path); err == nil {
		t.Fatal("future version was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(after, original) {
		t.Fatalf("future config was changed: got %q, err=%v", after, err)
	}
}

func TestBindingsBeforePermissionRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, prefs, bindings string
		start, failed         bool
	}{
		{"new", "", "", false, false},
		{"existing", `{"version":1,"show_in_dock":false}`, "", true, false},
		{"disabled", `{"version":1,"show_in_dock":false,"remote_manually_disabled":true}`, "", false, false},
		{"broken", `{"version":1,"show_in_dock":false}`, "{", false, true},
		{"duplicate intent", "", `{"version":1,"revision":3,"devices":{"xiaomi-rc003":{"intent":"off","intent":"on"}}}`, false, true},
		{"no revision", `{"version":1,"show_in_dock":false}`, `{"version":1,"devices":{"xiaomi-rc003":{"intent":"on"}}}`, false, true},
		{"future", `{"version":1,"show_in_dock":false}`, `{"version":2,"revision":1,"devices":{"xiaomi-rc003":{"intent":"on"}}}`, false, true},
		{"unified", `{"version":1,"show_in_dock":false,"remote_manually_disabled":true}`, `{"version":1,"revision":3,"devices":{"xiaomi-rc003":{"intent":"on"}}}`, true, false},
		{"other", `{"version":1,"show_in_dock":false}`, `{"version":1,"revision":3,"devices":{"other":{"intent":"on"}}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, factory, _, _ := newPowerPermissionRecoveryShell(t)
			dir := filepath.Dir(s.preferencesState.path)
			s.inputBindingsPath = filepath.Join(dir, "input-bindings.json")
			s.mappingPath = filepath.Join(dir, "mappings.json")
			for path, data := range map[string]string{s.preferencesState.path: tc.prefs, s.inputBindingsPath: tc.bindings} {
				if data != "" {
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			var err error
			s.preferencesState.value, err = readHostPreferences(s.preferencesState.path)
			if err != nil {
				t.Fatal(err)
			}
			s.loadMappings()
			s.applyRemotePermissionSnapshot(remotePermissionSnapshot(permissionGuideGranted, permissionGuideGranted))
			if s.mappingLoadFailed != tc.failed || (factory.starts == 1) != tc.start {
				t.Fatalf("starts=%d failed=%t", factory.starts, s.mappingLoadFailed)
			}
			data, err := os.ReadFile(filepath.Join(dir, "input-bindings.json"))
			if tc.bindings == "" && !os.IsNotExist(err) || string(data) != tc.bindings {
				t.Fatal("read-only launch modified bindings")
			}
		})
	}
}

// Legacy snapshots for migration tests only.
func saveProfile(path string, p mappingProfile) error {
	if err := p.validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicFile(path, ".mappings-*", func(f *os.File) error {
		_, err := f.Write(append(data, '\n'))
		return err
	})
}

func TestIncrementalBindingEditPreservesUnrelatedRules(t *testing.T) {
	value := emptyInputBindings()
	value.Devices["other"] = inputDeviceBinding{Intent: inputIntentAuto, Source: json.RawMessage(`{"uid":"keep"}`), Rules: []inputBindingRule{{"z", "press", inputBindingAction{Kind: "keys.send", Shortcut: "Home"}}, {"a", "press", inputBindingAction{Kind: "mapping.empty"}}}}
	value.Devices["keyboard"] = inputDeviceBinding{Intent: inputIntentOn, Source: json.RawMessage(`"pinned"`), Rules: []inputBindingRule{{"left_alt+space", "hold_or_tap_lock", inputBindingAction{Kind: "voice.dictate"}}}}
	p := emptyProfile()
	p.Profiles[legacyXiaomiProfileID] = map[string]string{"button": "Home"}
	next, err := value.withMappingProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	for id, old := range value.Devices {
		if !reflect.DeepEqual(next.Devices[id], old) {
			t.Fatalf("lost %s", id)
		}
	}
}
func TestKeyboardPermissionUnion(t *testing.T) {
	s := &shell{}
	s.bindings = emptyInputBindings()
	for _, tc := range []struct {
		remote, kb inputBindingIntent
		want       []permissionGuideID
	}{
		{inputIntentOn, inputIntentOff, []permissionGuideID{1, 2, 3}},
		{inputIntentOff, inputIntentOn, []permissionGuideID{1, 2, 4}},
		{inputIntentAuto, inputIntentOn, []permissionGuideID{1, 2, 3, 4}},
	} {
		s.bindings.Devices[legacyXiaomiProfileID] = inputDeviceBinding{Intent: tc.remote}
		s.bindings.Devices["keyboard"] = inputDeviceBinding{Intent: tc.kb}
		if got := s.requiredPermissionGuideIDs(); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("got %v want %v", got, tc.want)
		}
	}
	if permissionGuideAllowsAppDrag(4) {
		t.Fatal("microphone must not allow drag")
	}
}
