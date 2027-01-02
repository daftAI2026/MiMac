package main

import (
	"testing"

	nativeprefs "mimac.local/mimac/internal/platform/preferences"
)

func TestNativePreferencesRecognitionManagerVisibility(t *testing.T) {
	tests := []struct {
		name                 string
		page                 nativeprefs.Page
		hasVocabulary        bool
		hasOfflineComponents bool
		wantVocabulary       bool
		wantComponents       bool
	}{
		{name: "general without managers", page: nativeprefs.General},
		{name: "general with vocabulary only", page: nativeprefs.General, hasVocabulary: true, wantVocabulary: true},
		{name: "general with components only", page: nativeprefs.General, hasOfflineComponents: true, wantComponents: true},
		{name: "general with both managers", page: nativeprefs.General, hasVocabulary: true, hasOfflineComponents: true, wantVocabulary: true, wantComponents: true},
		{name: "dictation hides managers", page: nativeprefs.Dictation, hasVocabulary: true, hasOfflineComponents: true},
		{name: "permissions hides managers", page: nativeprefs.Permissions, hasVocabulary: true, hasOfflineComponents: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vocabulary, components := nativePreferencesRecognitionManagerVisibility(tt.page, tt.hasVocabulary, tt.hasOfflineComponents)
			if vocabulary != tt.wantVocabulary || components != tt.wantComponents {
				t.Fatalf("visible managers = vocabulary %t, components %t; want %t, %t",
					vocabulary, components, tt.wantVocabulary, tt.wantComponents)
			}
		})
	}
}

func TestGeneralSpeechSheetsPreserveTheirNativeParentOnly(t *testing.T) {
	for _, id := range []string{vocabularyModalID, offlineComponentsModalID} {
		if !generalSpeechSheet(id) {
			t.Fatalf("missing parent for %s", id)
		}
	}
	for _, id := range []string{"", privacyModalID, keyboardSettingsModalID, "offline/" + setupSmallModel} {
		if generalSpeechSheet(id) {
			t.Fatalf("unexpected General parent for %s", id)
		}
	}
}
