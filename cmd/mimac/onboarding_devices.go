// [INPUT] First-use checkbox edits, committed input bindings and the shared capability snapshot.
// [OUTPUT] One checked device set on Continue, plus per-device readiness for completion.
// [POS] Host setup intent. Device adapters still own discovery and resource lifetimes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"maps"

	"mimac.local/mimac/internal/adapters/keyboard"
)

// This draft lives only on step one. A detection result can change a status
// label, never a checkmark or an input binding.
func (s *shell) prepareOnboardingDeviceDraft() {
	s.onboarding.deviceDraft = s.committedOnboardingDevices()
	if s.onboarding.deviceDraft == 0 && !s.mappingLoadFailed &&
		(s.bindings.Revision == 0 || s.onboarding.persistProgress && !s.onboarding.record.Completed) {
		s.onboarding.deviceDraft = onboardingDeviceKeyboard
	}
}

func (s *shell) committedOnboardingDevices() onboardingDeviceChoice {
	var devices onboardingDeviceChoice
	if s.keyboardSettings().Intent != inputIntentOff {
		devices |= onboardingDeviceKeyboard
	}
	if s.remoteIntentAllowsStart() {
		devices |= onboardingDeviceRemote
	}
	return devices
}

func (s *shell) onboardingSelected(choice onboardingDeviceChoice) bool {
	if s.onboarding.step == onboardingStepDevice {
		return s.onboarding.deviceDraft&choice != 0
	}
	return s.committedOnboardingDevices()&choice != 0
}

func (s *shell) saveOnboardingDeviceChoice() bool {
	draft := s.onboarding.deviceDraft
	if draft == 0 || s.mappingLoadFailed || s.bindings.Devices == nil {
		s.onboarding.errorText = "无法保存输入设备，请检查设备设置"
		return false
	}
	changed := draft ^ s.committedOnboardingDevices()
	if changed == 0 {
		return true
	}
	if !s.mappingChangeAllowed() || s.keyboardInput.timer != nil || s.audioQuitPending ||
		s.report.AudioCleanupFailed || changed&onboardingDeviceRemote != 0 && s.remoteSwitchDisabled() {
		s.onboarding.errorText = "请先结束当前操作，再继续设置"
		return false
	}
	// Change intent only. Preserve the microphone, gesture, mappings, legacy
	// automatic intent and any settings saved in the sheet since step entry.
	next := s.bindings
	next.Devices = maps.Clone(next.Devices)
	set := func(id string, choice onboardingDeviceChoice) {
		if changed&choice == 0 {
			return
		}
		device := next.Devices[id]
		device.Intent = inputIntentOff
		if draft&choice != 0 {
			device.Intent = inputIntentOn
		}
		next.Devices[id] = device
	}
	set(keyboard.ProfileID, onboardingDeviceKeyboard)
	set(legacyXiaomiProfileID, onboardingDeviceRemote)
	if err := s.commitInputBindings(next); err != nil {
		s.onboarding.errorText = "无法保存输入设备，请重试"
		return false
	}
	s.recordOnboarding("devices_saved")
	if changed&onboardingDeviceRemote != 0 {
		s.preferencesState.value.RemoteManuallyDisabled = false
		s.remoteState.autoEnableAttempted = false
		if draft&onboardingDeviceRemote == 0 && s.remoteEnabled() {
			s.beginRemoteStop()
		}
	}
	if changed&onboardingDeviceKeyboard != 0 && draft&onboardingDeviceKeyboard == 0 {
		s.refreshKeyboardConflicts()
	}
	// Reconcile once after both intents are durable. No permission prompt.
	if s.plugins != nil {
		s.refreshRemotePermissions()
		s.invalidateDeviceView()
	}
	return true
}

func (s *shell) onboardingDeviceAuthorized(choice onboardingDeviceChoice) bool {
	if !s.onboardingSelected(choice) {
		return false
	}
	for _, id := range inputPermissionGuideIDs(choice == onboardingDeviceRemote, choice == onboardingDeviceKeyboard) {
		access, found := permissionGuideAccessForID(s.onboarding.permissionSnapshot, id)
		if !found || access != permissionGuideGranted {
			return false
		}
	}
	return true
}
