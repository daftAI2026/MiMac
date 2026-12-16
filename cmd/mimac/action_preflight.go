package main

import (
	"errors"
	"log"

	"mimac.local/mimac/internal/bridge"
)

var (
	errActionInputSource     = errors.New("voice action requires its configured input source")
	errActionInputSourceRead = errors.New("selected input source could not be read")
	errInputSourceChanged    = errors.New("input source changed while waiting for the route")
	errInputSourceBusy       = errors.New("input source is still in use")
)

// Called only for an admitted new request on the host thread. Resolve the
// exact frozen action, independent of the tool's other shortcut candidates.
func (s *shell) preflightToolAction(plan bridge.ActionPlan) error {
	s.clearDictationDeliveryNotice()
	s.voiceStartBlocked = ""
	spec := plan.Spec()
	for _, tool := range s.tools {
		if tool.id != spec.ToolID {
			continue
		}
		if tool.requiredInputSource == nil {
			return nil
		}
		target, known := tool.requiredInputSource(spec.ActionID)
		if !known || target == "" || (spec.Request != bridge.RequestStart && spec.Request != bridge.RequestToggle) {
			s.voiceStartBlocked = "无法确认此动作的输入法，请检查快捷键"
			return errActionInputSource
		}
		err := s.ensureActionInputSource(tool, spec, target)
		if err != nil {
			log.Printf("voice action blocked: tool=%q action=%q error=%v", spec.ToolID, spec.ActionID, err)
			switch {
			case errors.Is(err, errActionInputSourceRead):
				s.voiceStartBlocked = "无法读取当前输入法，请重试"
			case errors.Is(err, errInputSourceChanged):
				s.voiceStartBlocked = "输入法已更改，请重试"
			case errors.Is(err, errInputSourceBusy):
				s.voiceStartBlocked = "当前操作结束后请重试"
			case errors.Is(err, errActionInputSource):
				s.voiceStartBlocked = "无法切换到" + tool.name + "，请检查是否已启用"
			default:
				s.voiceStartBlocked = err.Error()
			}
		}
		return err
	}
	return errors.New("voice action tool unavailable")
}

func (s *shell) ensureActionInputSource(tool *voiceTool, spec bridge.ActionSpec, target string) error {
	// A physical start supersedes a queued selection for the same discovery.
	// Consume it even on failure so a later release cannot repeat the request.
	if pending := s.pendingInputSource; pending != nil && pending.tool == tool && pending.sequence == spec.Revision {
		if pending.retiringHost != nil || s.inputSourceTransitionBusy(tool) {
			return errInputSourceBusy
		}
		s.pendingInputSource = nil
		if s.toolError == inputSourceWaitingToolError {
			s.toolError = ""
		}
	}
	if s.coordinator != nil {
		pending := s.coordinator.deferredVoice
		if pending != nil && pending.preflightDone && pending.plan.Spec() == spec {
			return s.ensureInputSource(tool, target, false)
		}
	}
	return s.ensureInputSource(tool, target, true)
}
