package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
)

func TestCloudRecognitionHasThreePluginCards(t *testing.T) {
	s := &shell{}
	var got []string
	for _, tool := range builtInVoiceTools() {
		if voiceToolSettingsKind(tool) == voiceRecognition && s.voicePluginVisible(tool) {
			got = append(got, tool.name)
		}
	}
	want := []string{"Apple 语音识别", "云端语音供应商", "本机离线语音识别"}
	if !slices.Equal(got, want) {
		t.Fatalf("recognition plugin cards = %q, want %q", got, want)
	}
}

func TestCloudSpeechMigratesLegacySelectionAndKeepsEndpointAccount(t *testing.T) {
	for _, pair := range []struct {
		name, current, expectedCurrent, expectedProvider string
		enabled                                          []string
	}{
		{"seed selected", volcASRToolID, openAISpeechToolID, seedProvider.key, []string{volcASRToolID, openAISpeechToolID}},
		{"seed enabled", "", "", seedProvider.key, []string{volcASRToolID}},
		{"batch selected", openAISpeechToolID, openAISpeechToolID, groqProvider.key, []string{volcASRToolID, openAISpeechToolID}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			dir := t.TempDir()
			toolsPath := filepath.Join(dir, "tools.json")
			prior := toolPreferences{Version: 1, Enabled: pair.enabled, Current: pair.current}
			if err := saveToolPreferences(toolsPath, prior); err != nil {
				t.Fatal(err)
			}
			cfg := volcasr.Config{Endpoint: "wss://seed.example.test/transcription", ResourceID: "legacy-resource"}
			if err := saveVolcASRConfig(filepath.Join(dir, volcASRSettingsFilename), cfg); err != nil {
				t.Fatal(err)
			}
			legacyBatch := groqProvider.batchConfig(openaispeech.Config{})
			if err := saveOpenAISpeechConfig(filepath.Join(dir, openAISpeechSettingsFilename), legacyBatch); err != nil {
				t.Fatal(err)
			}
			keys := speechTestSecrets{}
			credentials := volcasr.Credentials{AppID: "legacy-app", AccessToken: "legacy-token"}
			if err := writeVolcASRCredentials(keys, cfg, credentials); err != nil {
				t.Fatal(err)
			}
			got, err := migrateCloudSpeechToolPreferences(toolsPath, prior)
			if err != nil || !slices.Equal(got.Enabled, []string{openAISpeechToolID}) || got.Current != pair.expectedCurrent {
				t.Fatalf("migration failed: %+v, %v", got, err)
			}
			stored, err := readToolPreferences(toolsPath)
			if err != nil || !slices.Equal(stored.Enabled, got.Enabled) || stored.Current != got.Current {
				t.Fatalf("saved preferences differ: %+v, %v", stored, err)
			}
			settings, err := loadCloudSpeechSettings(filepath.Join(dir, cloudSpeechSettingsFilename))
			if err != nil || settings.Provider != pair.expectedProvider {
				t.Fatalf("provider after migration = %q, %v", settings.Provider, err)
			}
			seed, err := settings.seedConfig(dir)
			if err != nil || seed != cfg {
				t.Fatalf("legacy Seed endpoint or resource ID changed: %v", err)
			}
			gotKey, err := readVolcASRCredentials(keys, seed)
			if err != nil || gotKey != credentials {
				t.Fatalf("legacy account was no longer usable: %v", err)
			}
			retried, err := migrateCloudSpeechToolPreferences(toolsPath, prior)
			if err != nil || !slices.Equal(retried.Enabled, got.Enabled) || retried.Current != got.Current {
				t.Fatalf("retry was not idempotent: %+v, %v", retried, err)
			}
		})
	}
}

func TestCloudSpeechSaveRestoresKeychainIfSettingsWriteFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	keys := speechTestSecrets{"existing": "original"}
	settings := cloudSpeechSettings{Provider: openAIProvider.key}
	for _, account := range []string{"existing", "new"} {
		if err := saveCloudSpeechConfiguration(path, settings, keys, account, "replacement"); err == nil {
			t.Fatal("settings save unexpectedly succeeded")
		}
		if len(keys) != 1 || keys["existing"] != "original" {
			t.Fatal("credential write was not rolled back")
		}
	}
	if err := saveCloudSpeechConfiguration(filepath.Join(dir, "cloud.json"), settings, keys, "existing", "replacement"); err != nil ||
		keys["existing"] != "replacement" {
		t.Fatalf("one save did not commit settings and credentials: %v", err)
	}
}

func TestCloudSettingsKeepsAdjacentToolsAndAlignsLeadingHeading(t *testing.T) {
	cloud := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", kind: voiceRecognition, active: true}
	apple := &voiceTool{id: "fixture-apple", name: "Apple 语音识别", kind: voiceRecognition, active: true}
	offline := &voiceTool{id: "fixture-offline", name: "本机离线语音识别", kind: voiceRecognition, active: true}
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				cfg, _ := (volcasr.Config{}).Normalize()
				selected := cloudSpeechSelection{provider: seedProvider, seed: cfg}
				a := appAppearance(dark, size)
				host := &shell{page: pageVoice,
					voiceToolsState:   voiceToolsState{tools: []*voiceTool{apple, cloud, offline}, currentVoiceTool: cloud.id},
					openAISpeechDraft: &openAISpeechSettingsDraft{original: selected, editing: selected}}
				host.preferencesState.value.TextSize = size
				host.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
				view := ui.NewTesterWith(host.settings, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
				sidebar, ok := view.AccessByRole(ui.RoleTab, string(pageHistory))
				if !ok {
					t.Fatal("History row missing")
				}
				assertSettingsHeadingCenter(t, view, "语音识别", sidebar.Bounds)
				group := func(label string) ui.Rect {
					t.Helper()
					card, ok := view.AccessByRole(ui.RoleGroup, label)
					if !ok || card.Offscreen {
						t.Fatalf("card %q missing or offscreen", label)
					}
					return card.Bounds
				}
				left := group("Apple 语音识别选项")
				right := group("云端语音供应商选项")
				below := group("本机离线语音识别选项")
				if left.Y != right.Y || left.X+left.W+sectionGap != right.X || left.W != right.W ||
					below.X != left.X || below.Y != left.Y+left.H+sectionGap {
					t.Fatalf("tool card positions: Apple=%v Cloud=%v Offline=%v", left, right, below)
				}
				endpoint, ok := view.AccessByRole(ui.RoleTextField, "Endpoint")
				if !ok || endpoint.Offscreen || endpoint.Bounds.H <= controlHeight*2 || endpoint.Bounds.X+endpoint.Bounds.W > right.X+right.W {
					t.Fatalf("default Seed endpoint did not wrap inside its column: %+v", endpoint)
				}
			})
		}
	}
}
