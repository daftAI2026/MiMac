package main

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/voicetools"
)

func TestDictationFallbackEligibilityDoesNotRequireCloudToolCurrent(t *testing.T) {
	userData := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, userData)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	config := qwenProvider.batchConfig(openaispeech.Config{})
	config.UseForDictationFallback = true
	if err := (cloudSpeechSettings{Provider: seedProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: config}}).
		save(filepath.Join(userData, cloudSpeechSettingsFilename)); err != nil {
		t.Fatal(err)
	}
	cloud := &voiceTool{
		id:       openAISpeechToolID,
		active:   true,
		snapshot: voicetools.Snapshot{State: voicetools.ConfigMissing},
	}
	host := &shell{voiceToolsState: voiceToolsState{
		tools:            []*voiceTool{cloud},
		currentVoiceTool: "voice-doubao-ime",
	}}

	_, got := host.automaticDictationFallback()
	t.Cleanup(host.stopAutomaticDictationFallback)
	if _, err := got(t.Context(), 16000, []int16{0}); !errors.Is(err, errInterruptedTranscriptionSilent) {
		t.Fatal("ready enabled cloud tool was excluded because it was not the current tool")
	}
}

func TestExternalInputMethodUsesConfiguredFallbackDespiteDifferentActiveProvider(t *testing.T) {
	userData := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, userData)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	config := qwenProvider.batchConfig(openaispeech.Config{})
	config.UseForDictationFallback = true
	settings := cloudSpeechSettings{
		Provider: seedProvider.key,
		Batch:    map[string]openaispeech.Config{qwenProvider.key: config},
	}
	if err := settings.save(filepath.Join(userData, cloudSpeechSettingsFilename)); err != nil {
		t.Fatal(err)
	}
	for _, current := range []string{"voice-doubao", "voice-wetype"} {
		t.Run(current, func(t *testing.T) {
			cloud := &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.ConfigMissing}}
			host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{cloud}, currentVoiceTool: current}}
			_, recognize := host.automaticDictationFallback()
			t.Cleanup(host.stopAutomaticDictationFallback)
			if _, err := recognize(t.Context(), 16000, []int16{0}); !errors.Is(err, errInterruptedTranscriptionSilent) {
				t.Fatal("ready cloud fallback was excluded by the current input method")
			}
			selection, ok := currentCloudSpeechFallbackSelection(openaispeech.SampleRate)
			if !ok || selection.provider != qwenProvider {
				t.Fatalf("fallback provider was blocked by active Seed provider: %+v, selected=%t", selection, ok)
			}
		})
	}
}

func TestDictationFallbackEligibilityRequiresAvailableCloudTool(t *testing.T) {
	for _, tc := range []struct {
		name string
		tool *voiceTool
	}{
		{name: "missing", tool: nil},
		{name: "disabled", tool: &voiceTool{id: openAISpeechToolID, snapshot: voicetools.Snapshot{State: voicetools.Ready}}},
		{name: "busy", tool: &voiceTool{id: openAISpeechToolID, active: true, busy: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}},
		{name: "not ready", tool: &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.ConfigMissing}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tools []*voiceTool
			if tc.tool != nil {
				tools = append(tools, tc.tool)
			}
			host := &shell{voiceToolsState: voiceToolsState{tools: tools, currentVoiceTool: appleSpeechToolID}}
			_, got := host.automaticDictationFallback()
			t.Cleanup(host.stopAutomaticDictationFallback)
			if reflect.ValueOf(got).Pointer() != reflect.ValueOf(dictationFallbackRecognizer(transcribeAppleFallback)).Pointer() {
				t.Fatal("cloud fallback was offered without an available cloud recognizer")
			}
		})
	}
}

func TestTranscribeDictationFallbackUsesSelectedCloudOrApple(t *testing.T) {
	dir := t.TempDir()
	config := qwenProvider.batchConfig(openaispeech.Config{})
	config.UseForDictationFallback = true
	settings := cloudSpeechSettings{Provider: seedProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: config}}
	selection, selected := settings.fallbackSelectionForDictation(dir, openaispeech.SampleRate)
	if !selected {
		t.Fatal("test fallback provider was not selected")
	}

	var appleCalls, cloudCalls int
	apple := func(_ context.Context, _ int, _ []int16) (dictationFinal, error) {
		appleCalls++
		return dictationFinal{recognizer: appleFallbackRecognizerName}, nil
	}
	cloud := func(_ context.Context, selected cloudSpeechSelection, _ []int16) (dictationFinal, error) {
		cloudCalls++
		return dictationFinal{text: "cloud", recognizer: selected.modelLabels().sourced}, nil
	}
	final, err := transcribeDictationFallbackWithSelection(context.Background(), openaispeech.SampleRate, []int16{1}, selection, true, apple, cloud)
	if err != nil || final.recognizer != "Qwen3-ASR-Flash · 阿里云百炼" || appleCalls != 0 || cloudCalls != 1 {
		t.Fatalf("selected cloud fallback result = %+v, %v (Apple %d, cloud %d)", final, err, appleCalls, cloudCalls)
	}

	for _, tc := range []struct {
		name     string
		rate     int
		selected bool
	}{
		{name: "not selected", rate: openaispeech.SampleRate},
		{name: "sample rate mismatch", rate: openaispeech.SampleRate / 2, selected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appleCalls, cloudCalls = 0, 0
			final, err := transcribeDictationFallbackWithSelection(context.Background(), tc.rate, []int16{1}, selection, tc.selected, apple, cloud)
			if err != nil || final.recognizer != appleFallbackRecognizerName || appleCalls != 1 || cloudCalls != 0 {
				t.Fatalf("safe Apple fallback result = %+v, %v (Apple %d, cloud %d)", final, err, appleCalls, cloudCalls)
			}
		})
	}
}

func TestClosingDisablesAutomaticFallbackAdmission(t *testing.T) {
	for _, tc := range []struct {
		name      string
		beginQuit func(*shell)
	}{
		{name: "closing", beginQuit: func(s *shell) { s.closing = true }},
		{name: "waiting for audio close", beginQuit: func(s *shell) { s.audioQuitPending = true }},
		{name: "waiting for installer cancellation", beginQuit: func(s *shell) { s.installQuitPending = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{}
			t.Cleanup(s.stopAutomaticDictationFallback)
			started, _ := s.automaticDictationFallback()
			s.stopAutomaticDictationFallback()
			tc.beginQuit(s)
			if started.Err() != context.Canceled {
				t.Fatal("quit left the active fallback context open")
			}
			if ctx, recognize := s.automaticDictationFallback(); ctx != nil || recognize != nil {
				t.Fatal("quit admitted new automatic recognition")
			}
		})
	}
}

func TestAutomaticFallbackPinsAdmittedDestination(t *testing.T) {
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	save := func(endpoint string) {
		t.Helper()
		c := openaispeech.Config{BaseURL: endpoint, Model: "test", UseForDictationFallback: true}
		if err := (cloudSpeechSettings{Provider: customProvider.key, Batch: map[string]openaispeech.Config{customProvider.key: c}}).save(filepath.Join(dir, cloudSpeechSettingsFilename)); err != nil {
			t.Fatal(err)
		}
	}
	save("http://127.0.0.1:9876/v1")
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{{id: openAISpeechToolID, active: true}}}}
	defer s.stopAutomaticDictationFallback()
	ctx, recognize := s.automaticDictationFallback()
	save("http://127.0.0.1:9877/v1")
	_, err := recognize(ctx, 16000, []int16{0})
	if !errors.Is(err, errProviderChanged) {
		t.Fatalf("destination change %v", err)
	}
}
