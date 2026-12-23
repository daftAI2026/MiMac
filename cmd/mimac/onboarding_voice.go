// [INPUT] Explicit first-use actions and the existing model transfer and discovery callbacks.
// [OUTPUT] A verified local selection, or a recoverable result on the same step.
// [POS] MyGo owns transitions. The catalog owns downloads, activation and persistence.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

type onboardingVoicePhase uint8

const (
	onboardingVoiceDownloading onboardingVoicePhase = iota + 1
	onboardingVoiceChecking
	onboardingVoiceSelecting
)

// The job pointer and the adapter's sequence are the identities already
// checked by their owners. There is no saved or cross-window download intent.
type onboardingVoiceIntent struct {
	modelID           string
	transfer          *modelTransfer
	previous          string
	previousModel     string
	phase             onboardingVoicePhase
	discoverySequence uint64
}

type onboardingVoiceState struct {
	panel  string
	use    *pendingCatalogUse
	intent *onboardingVoiceIntent
}

func (s *shell) onboardingKeyboardConflict(t *voiceTool) bool {
	return t != nil && t.kind == voiceInputMethod && t.active && !t.busy && t.snapshot.State == voicetools.Ready &&
		s.onboardingSelected(onboardingDeviceKeyboard) && keyboardShortcutConflict(s.keyboardSettings().Trigger, t.snapshot.Actions)
}

func (s *shell) enterOnboardingVoiceStep() {
	s.onboarding.toolLocations = nil
	s.onboarding.toolLocationErrors = nil
	if s.toolLoadFailed {
		return
	}
	if t := s.voiceToolByID(localASRToolID); t != nil && !t.busy {
		s.inspectOfflineModels()
	}
	s.loadCloudProviderStatuses()
}

func (s *shell) leaveOnboardingVoiceStep() {
	v := &s.onboarding.voice
	if v.use != nil && s.pendingCatalogUse == v.use {
		s.pendingCatalogUse = nil
	}
	if v.intent != nil {
		s.cancelOnboardingModelDownload(v.intent.modelID)
	}
	*v = onboardingVoiceState{}
}

func (s *shell) onboardingVoiceStepBusy() bool {
	if s.onboarding.voice.intent != nil || s.modalSaving() {
		return true
	}
	t := s.voiceToolByID(s.onboarding.voice.panel)
	return t != nil && t.busy
}

func (s *shell) startOnboardingModelDownload(id string) {
	if s.closing || s.onboarding.step != onboardingStepVoice || s.onboardingVoiceStepBusy() || s.toolLoadFailed {
		return
	}
	t := s.voiceToolByID(localASRToolID)
	if t == nil || t.busy || s.onboardingModel(id).Ready {
		return
	}
	job := s.startModelTransfer(id, localasr.Download, mygo.RunOnMain)
	if job == nil {
		s.onboarding.errorText = "无法开始下载，请检查模型目录后重试"
		s.recordOnboarding("model_failed")
		return
	}
	intent := &onboardingVoiceIntent{phase: onboardingVoiceDownloading, modelID: id, previous: s.currentVoiceTool, transfer: job}
	if current := s.selectedVoiceTool(); current != nil {
		intent.previousModel = current.snapshot.ModelID
	}
	s.onboarding.voice.intent = intent
	s.recordOnboarding("model_started")
	s.invalidateOnboardingWindow()
}

func (s *shell) cancelOnboardingModelDownload(id string) {
	i := s.onboarding.voice.intent
	if i == nil || i.phase != onboardingVoiceDownloading || i.modelID != id || i.transfer == nil || s.modelTransfers[id] != i.transfer || i.transfer.cancelling {
		return
	}
	i.transfer.cancelling = true
	i.transfer.cancel()
	s.recordOnboarding("model_canceled")
	s.invalidateOnboardingWindow()
}

// Called after the shared owner has scheduled its normal post-install read.
// Only this step's exact job is allowed to wait on that result.
func (s *shell) onboardingVoiceModelTransferFinished(id string, job *modelTransfer, err error) {
	i := s.onboarding.voice.intent
	if i == nil || s.onboarding.step != onboardingStepVoice || i.phase != onboardingVoiceDownloading || i.modelID != id || i.transfer != job {
		return
	}
	t := s.voiceToolByID(localASRToolID)
	switch {
	case job.cancelling || errors.Is(err, context.Canceled):
		s.onboarding.voice.intent = nil
		s.onboarding.voice.panel = ""
	case err != nil:
		s.failOnboardingModel("下载或校验失败，请重试")
	case t == nil || !t.busy:
		s.failOnboardingModel("未能检查模型，请重试")
	default:
		i.phase = onboardingVoiceChecking
		i.discoverySequence = t.sequence
		s.recordOnboarding("model_checking")
	}
	s.invalidateOnboardingWindow()
}

func (s *shell) onboardingVoiceDiscoveryFinished(t *voiceTool, seq uint64) {
	i := s.onboarding.voice.intent
	if i == nil || s.onboarding.step != onboardingStepVoice || t == nil || t.id != localASRToolID || t.sequence != seq || t.busy || i.phase == onboardingVoiceDownloading {
		return
	}
	// Switching between two models of the same adapter leaves Current unchanged.
	current := s.selectedVoiceTool()
	changed := s.currentVoiceTool != i.previous || i.previousModel != "" && (current == nil || current.snapshot.ModelID != i.previousModel)
	if seq != i.discoverySequence || i.phase == onboardingVoiceChecking && changed {
		s.failOnboardingModel("工具已变更，已保留当前选择")
		return
	}
	if i.phase == onboardingVoiceChecking {
		s.selectOnboardingLocalModel(i.modelID)
		return
	}
	s.finishOnboardingModel(t)
}

func (s *shell) selectOnboardingLocalModel(id string) {
	v := &s.onboarding.voice
	if s.closing || s.onboarding.step != onboardingStepVoice || v.intent != nil && (v.intent.phase != onboardingVoiceChecking || v.intent.modelID != id) {
		return
	}
	t := s.voiceToolByID(localASRToolID)
	model := s.onboardingModel(id)
	if t == nil || t.busy || !model.Ready || t.snapshot.SettingsPath == "" {
		s.failOnboardingModel("模型检查未通过，请重试")
		return
	}
	if v.intent == nil {
		v.intent = &onboardingVoiceIntent{modelID: id}
	}
	v.intent.phase = onboardingVoiceSelecting
	if v.intent.transfer != nil {
		s.recordOnboarding("model_selecting")
	}
	if err := s.selectLocalASRModelFromCatalog(t, model); err != nil {
		s.failOnboardingModel("无法选用本机模型，请重试")
		return
	}
	if t.busy {
		v.intent.discoverySequence = t.sequence
		return
	}
	s.finishOnboardingModel(t)
}

func (s *shell) finishOnboardingModel(t *voiceTool) {
	i := s.onboarding.voice.intent
	if !s.onboardingToolSelected(t) || t.snapshot.ModelID != i.modelID || !s.onboardingModel(i.modelID).Ready {
		s.failOnboardingModel("模型未就绪，请重新检查")
		return
	}
	if i.transfer != nil {
		s.recordOnboarding("model_selected")
	}
	s.onboarding.voice.intent = nil
	s.onboarding.errorText = ""
	s.focusOnboardingContinue()
	s.invalidateOnboardingWindow()
}

func (s *shell) failOnboardingModel(message string) {
	if i := s.onboarding.voice.intent; i != nil && i.transfer != nil {
		s.recordOnboarding("model_failed")
	}
	s.onboarding.voice.intent = nil
	s.onboarding.errorText = message
	s.invalidateOnboardingWindow()
}
