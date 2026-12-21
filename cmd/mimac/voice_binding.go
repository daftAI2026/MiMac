// [INPUT] The selected ready voice tool and its persisted provider or model choice.
// [OUTPUT] The selected action plan and a concrete label for menus and per-press history.
// [POS] Voice action binding and selection labels. Update CLAUDE.md with this contract.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"errors"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/voicetools"
)

func (s *shell) syncVoiceBinding() {
	s.syncKeyboardGate()
	s.voiceStartBlocked = ""
	if s.coordinator == nil {
		return
	}
	s.blockUnpreparedLiveAudio()
	s.coordinator.voiceButton = s.voiceButtonID()
	s.coordinator.voiceDeferralIdentity = s.voiceDeferralIdentity
	s.coordinator.discardDeferredVoice = s.discardDeferredVoiceSource
	s.coordinator.cancelDrainingVoice = nil
	if isCloudSpeechTool(s.currentVoiceTool) {
		s.coordinator.cancelDrainingVoice = s.cancelDrainingCloudSpeech
	}
	s.coordinator.resolveLocalVoice = func() (bridge.Binding, bool, error) {
		if !s.directTextVoiceSelected() {
			return bridge.Binding{}, false, nil
		}
		if !s.remoteHasReservation() || s.closing {
			return bridge.Binding{}, true, errors.New("local speech audio is not ready")
		}
		if s.audioSession == nil || s.audioResourcesReady == nil || !s.audioResourcesReady() {
			return bridge.Binding{}, true, errAudioSessionResourcesNotReady
		}
		return bridge.NewAudioBinding(), true, nil
	}
	s.coordinator.resolveVoiceAction = func() (bridge.ActionPlan, error) {
		if !s.remoteHasReservation() || s.voiceButtonID() == "" {
			return bridge.ActionPlan{}, errors.New("voice key is not reserved")
		}
		return s.selectedVoiceAction()
	}
	if pending := s.coordinator.deferredVoice; pending != nil && (s.remoteState.deviceID == "" || pending.press.Device().ID() == s.remoteState.deviceID) {
		s.coordinator.validateDeferredVoice()
	}
}

func (s *shell) discardDeferredVoiceSource(identity deferredAudioRouteIdentity) {
	if s == nil || s.coordinator == nil || s.coordinator.core == nil {
		return
	}
	connection := s.liveAudio.connection
	if connection == nil {
		return
	}
	snapshot := s.remoteSnapshot()
	tool := s.desiredLiveAudioTool()
	if !snapshot.Connected || snapshot.Generation != s.liveAudio.generation || snapshot.Generation != s.remoteState.reservationGeneration ||
		tool == nil || tool.id != identity.toolID || tool.id != s.liveAudio.toolID ||
		tool.snapshot.AppPath != identity.appPath || identity.appPath != s.liveAudio.appPath || snapshot.Generation != identity.generation {
		return
	}
	connection.DiscardUnclaimedPress()
}

// voiceDeferralIdentity limits a held pending gesture to the same HID
// generation, reservation, selected action revision and installed target.
// A missing or failed route is eligible only while its existing bounded
// recovery path is active; it does not initiate another connection attempt.
func (s *shell) voiceDeferralIdentity() (deferredAudioRouteIdentity, bool) {
	if s == nil || s.closing || s.coordinator == nil || s.coordinator.core == nil || !s.remoteHasReservation() {
		return deferredAudioRouteIdentity{}, false
	}
	snapshot := s.remoteSnapshot()
	tool := s.desiredLiveAudioTool()
	if !snapshot.Connected || snapshot.Generation == 0 || snapshot.Generation != s.remoteState.reservationGeneration || tool == nil ||
		(!isCloudSpeechTool(tool.id) && tool.snapshot.AppPath == "") {
		return deferredAudioRouteIdentity{}, false
	}
	if connection := s.liveAudio.connection; connection != nil {
		if s.liveAudio.toolID != tool.id || s.liveAudio.appPath != tool.snapshot.AppPath || s.liveAudio.generation != snapshot.Generation {
			return deferredAudioRouteIdentity{}, false
		}
		if connection.Err() != nil && !s.liveAudio.recoveryAttempted && !s.liveAudio.retiring && !s.liveAudioRecoveryPending(connection) {
			return deferredAudioRouteIdentity{}, false
		}
	} else if !s.liveAudio.retiring && !s.liveAudio.recoveryAttempted {
		return deferredAudioRouteIdentity{}, false
	}
	return deferredAudioRouteIdentity{generation: snapshot.Generation, toolID: tool.id, appPath: tool.snapshot.AppPath}, true
}

// Selection reads the adapter's current, verified command contract. It never
// invents F5/Fn, opens a target, or starts an audio source. Core freezes the
// resulting plan at key-down, so a refresh cannot change the key-up action.
func (s *shell) selectedVoiceAction() (bridge.ActionPlan, error) {
	return s.voiceAction(false)
}

func (s *shell) voiceAction(preferToggle bool) (bridge.ActionPlan, error) {
	unavailable := errors.New("selected voice tool has no unambiguous dictation action")
	if s.closing {
		return bridge.ActionPlan{}, unavailable
	}
	var plans [2][]bridge.ActionPlan
	for _, tool := range s.tools {
		if tool.id != s.currentVoiceTool || !tool.active || tool.busy || tool.snapshot.State != voicetools.Ready {
			continue
		}
		for _, action := range tool.snapshot.Actions {
			if action.Control == nil {
				continue
			}
			control := action.Control
			rank := -1
			if control.Trigger == bridge.ActionHold && control.Request == bridge.RequestStart && control.ReleaseRequest == bridge.RequestFinish {
				rank = 0
			} else if control.Trigger == bridge.ActionTap && control.Request == bridge.RequestToggle && control.ReleaseRequest == bridge.RequestNone {
				rank = 1
			}
			if rank < 0 {
				continue
			}
			for _, candidate := range action.Candidates {
				ref := voicetools.ActionRef{ToolID: tool.id, ActionID: action.ID, CandidateRaw: candidate.Raw}
				if plan, err := s.resolveToolAction(ref); err == nil {
					plans[rank] = append(plans[rank], plan)
				}
			}
		}
	}
	if preferToggle && len(plans[1]) == 1 {
		return plans[1][0], nil
	}
	for _, group := range plans {
		if len(group) == 1 {
			return group[0], nil
		}
		if len(group) > 1 {
			return bridge.ActionPlan{}, unavailable
		}
	}
	return bridge.ActionPlan{}, unavailable
}

func (s *shell) voiceSelectionLabel() string {
	if tool := s.selectedVoiceTool(); tool != nil && tool.active {
		if name := s.voiceToolLabels(tool).compact; name != "" {
			return name
		}
	}
	return "选择语音工具"
}

func (s *shell) voiceToolSummary(tool *voiceTool) string {
	return s.voiceToolLabels(tool).summary
}

func (s *shell) voiceToolSelectionName(tool *voiceTool) string {
	return s.voiceToolLabels(tool).sourced
}

func (s *shell) voiceToolLabels(tool *voiceTool) speechModelLabels {
	if tool == nil {
		return speechModelLabels{}
	}
	name := tool.name
	switch tool.id {
	case openAISpeechToolID:
		return s.cloudSpeechDisplay().labels
	case localASRToolID:
		name = localASRModelSelectionLabel(tool, tool.snapshot.ModelID, "")
	}
	return speechModelLabels{full: name, compact: name, summary: name, sourced: name}
}

func localASRModelSelectionLabel(tool *voiceTool, id, fallback string) string {
	if id == "" {
		return fallback
	}
	if tool != nil {
		for _, model := range tool.snapshot.Models {
			if model.ID == id {
				if model.Name == "" {
					model.Name = fallback
				}
				return localASRChoiceLabel(tool, model)
			}
		}
	}
	return localASRChoiceLabel(tool, voicetools.ModelChoice{ID: id, Name: fallback})
}

func localASRChoiceLabel(tool *voiceTool, model voicetools.ModelChoice) string {
	id, name := model.ID, model.Name
	if id == "" {
		return name
	}
	if tool != nil && id == tool.snapshot.ModelID && tool.snapshot.State == voicetools.Ready && tool.snapshot.Source != "" {
		name = tool.snapshot.Source
	}
	if name == "" {
		name = id
	}
	if model.Imported {
		return name
	}
	return localSpeechModelLabel(id, name)
}

func isCloudSpeechTool(id string) bool {
	return id == openAISpeechToolID || id == volcASRToolID
}

func (s *shell) cancelDrainingCloudSpeech(token bridge.SessionToken) {
	if notice := s.dictationDeliveryNotice; notice != nil && notice.token == token {
		s.clearDictationDeliveryNotice()
	}
	if host := s.audioSession; host != nil {
		if plan, ok := host.planFor(token); ok && isCloudSpeechTool(plan.toolID) {
			host.runtime.CancelDrain(token)
		}
	}
}
