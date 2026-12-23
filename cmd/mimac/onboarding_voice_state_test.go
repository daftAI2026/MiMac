// [INPUT] Catalog entries and controlled transfer/discovery completions.
// [OUTPUT] Regressions for first-use ownership, readiness and navigation.
// [POS] Host tests without network, microphone or preference changes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func onboardingTransferFixture(t *testing.T) (*shell, *voiceTool, *modelTransfer) {
	t.Helper()
	tool := &voiceTool{id: localASRToolID, active: true, directText: true, releaseReady: true, snapshot: voicetools.Snapshot{
		State: voicetools.Ready, ModelID: setupSmallModel, SettingsPath: t.TempDir(), Models: []voicetools.ModelChoice{
			{ID: setupSmallModel, Name: "Qwen3-ASR 0.6B", Ready: true},
		},
	}}
	job := &modelTransfer{cancel: func() {}}
	s := &shell{tools: []*voiceTool{tool}, currentVoiceTool: localASRToolID, modelTransfers: map[string]*modelTransfer{setupSmallModel: job}}
	s.report.Onboarding = []onboardingEvent{}
	s.onboarding.step = onboardingStepVoice
	s.onboarding.voice.panel = setupModelPrefix + setupSmallModel
	s.onboarding.voice.intent = &onboardingVoiceIntent{modelID: setupSmallModel, phase: onboardingVoiceDownloading, transfer: job, previous: s.currentVoiceTool, previousModel: tool.snapshot.ModelID}
	return s, tool, job
}

func TestOnboardingOnlySelectsAfterMatchingModelCheck(t *testing.T) {
	for _, tc := range []string{"ready", "incomplete", "changed-tool", "changed-model", "superseded", "failed", "canceled", "late-cancel", "closed", "plugin"} {
		t.Run(tc, func(t *testing.T) {
			s, tool, job := onboardingTransferFixture(t)
			if tc == "plugin" {
				s.onboarding.voice = onboardingVoiceState{}
			}
			s.onboardingVoiceModelTransferFinished(setupSmallModel, &modelTransfer{}, nil)
			if tc != "plugin" && (!s.onboardingVoiceStepBusy() || s.onboarding.voice.intent.phase != onboardingVoiceDownloading) {
				t.Fatal("another job advanced the step")
			}
			var err error
			switch tc {
			case "failed":
				err = errors.New("failed")
			case "canceled":
				err = context.Canceled
			case "late-cancel":
				s.cancelOnboardingModelDownload(setupSmallModel)
			case "closed":
				s.leaveOnboardingVoiceStep()
			}
			tool.busy, tool.sequence = true, 42
			s.onboardingVoiceModelTransferFinished(setupSmallModel, job, err)
			tool.busy = false
			if tc == "ready" || tc == "incomplete" || tc == "changed-tool" || tc == "superseded" {
				s.onboardingVoiceDiscoveryFinished(tool, 41)
				if !s.onboardingVoiceStepBusy() || s.onboarding.voice.intent.phase != onboardingVoiceChecking {
					t.Fatal("stale check released navigation")
				}
			}
			switch tc {
			case "changed-tool":
				s.currentVoiceTool = "another"
			case "incomplete":
				tool.snapshot.Models[0].Ready = false
			case "changed-model":
				tool.snapshot.ModelID = setupLargeModel
			case "superseded":
				tool.sequence++
			}
			s.onboardingVoiceDiscoveryFinished(tool, tool.sequence)
			if s.onboardingVoiceStepBusy() || s.onboarding.step != onboardingStepVoice {
				t.Fatal("navigation locked or advanced after result")
			}
			if tc == "changed-model" && tool.snapshot.ModelID != setupLargeModel {
				t.Fatal("replaced newer model")
			}
			if tc == "changed-tool" && s.currentVoiceTool != "another" {
				t.Fatal("late completion replaced newer tool")
			}
			selected := false
			for _, event := range s.report.Onboarding {
				if event.Event == "model_selected" {
					selected = true
				}
			}
			if selected != (tc == "ready") {
				t.Fatalf("selected=%t, error=%q", selected, s.onboarding.errorText)
			}
		})
	}
}

func TestOnboardingRetryCannotAdoptOldTransfer(t *testing.T) {
	s, tool, old := onboardingTransferFixture(t)
	s.onboarding.voice.intent = nil
	old.failed = true
	tool.snapshot.Models[0].Ready = false
	tool.snapshot.SettingsPath = ""
	t.Setenv("MIMAC_LOCAL_ASR_DIR", "relative")
	s.startOnboardingModelDownload(setupSmallModel)
	if s.onboardingVoiceStepBusy() || s.onboarding.errorText == "" || s.modelTransfers[setupSmallModel] != old {
		t.Fatal("failed start attached to stale task")
	}
}

func TestOnboardingLeavingDoesNotCancelOtherOwner(t *testing.T) {
	s, _, job := onboardingTransferFixture(t)
	replacement := &modelTransfer{cancel: func() { t.Fatal("different job canceled") }}
	s.modelTransfers[setupSmallModel] = replacement
	s.pendingCatalogUse = &pendingCatalogUse{sequence: 42}
	s.onboarding.voice.use = &pendingCatalogUse{sequence: 41}
	s.leaveOnboardingVoiceStep()
	if job.cancelling || s.pendingCatalogUse == nil || s.onboardingVoiceStepBusy() {
		t.Fatal("wrong task released")
	}
}

func TestOnboardingFirstDownloadWaitsForInactiveAdapterActivation(t *testing.T) {
	s, tool, job := onboardingTransferFixture(t)
	s.currentVoiceTool = ""
	s.toolPreferences = toolPreferences{Version: 1}
	s.toolPreferencesPath = filepath.Join(t.TempDir(), "preferences.json")
	s.onboarding.voice.intent.previous = ""
	s.onboarding.voice.intent.previousModel = ""
	tool.active, tool.busy, tool.sequence = false, true, 12
	r, err := pluginrt.New(pluginrt.Manifest{ID: tool.id, Start: func() (pluginrt.StopFunc, error) {
		tool.active, tool.busy = true, true
		tool.sequence++
		return func() error { tool.stop(); return nil }, nil
	}})
	testutil.NoError(t, err)
	s.plugins = r
	defer r.Close()
	s.onboardingVoiceModelTransferFinished(setupSmallModel, job, nil)
	tool.busy = false
	s.onboardingVoiceDiscoveryFinished(tool, 12)
	if !tool.active || !s.onboardingVoiceStepBusy() || s.onboarding.voice.intent.phase != onboardingVoiceSelecting {
		t.Fatalf("did not wait on adapter activation: %s", s.onboarding.errorText)
	}
	data, err := os.ReadFile(filepath.Join(tool.snapshot.SettingsPath, "selected"))
	testutil.NoError(t, err)
	if string(data) != setupSmallModel+"\n" {
		t.Fatal("unexpected selected model")
	}
	s.onboardingVoiceDiscoveryFinished(tool, 12)
	if !s.onboardingVoiceStepBusy() {
		t.Fatal("stale discovery completed activation")
	}
	tool.busy = false
	s.finishVoiceToolDiscovery(tool, tool.sequence)
	if s.onboardingVoiceStepBusy() || !s.onboardingToolSelected(tool) || s.onboarding.errorText != "" {
		t.Fatal("activation failed", s.onboarding.errorText)
	}
	var events []string
	for _, event := range s.report.Onboarding {
		events = append(events, event.Event)
	}
	if !slices.Equal(events, []string{"model_checking", "model_selecting", "model_selected"}) {
		t.Fatal("unexpected transition sequence", events)
	}
}
