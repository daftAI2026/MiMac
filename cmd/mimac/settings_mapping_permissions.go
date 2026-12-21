// [INPUT] Read-only input, output, Bluetooth and microphone capability checks.
// [OUTPUT] Permission status, bounded automatic remote activation and pending grant readback.
// [POS] Main-thread permission reconciliation; remote and audio adapters own resources. Update CLAUDE.md.
package main

import (
	"errors"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/platform/permissionguide"
)

func (s *shell) applyRemotePermissionSnapshot(snapshot permissionGuideSnapshot) bool {
	oldInput, oldOutput := s.deviceNeedsPermission, s.outputNeedsPermission
	for _, row := range snapshot.rows {
		if row.access == permissionGuideUnknown {
			continue
		}
		switch row.id {
		case permissionGuideInput:
			s.deviceNeedsPermission = row.access != permissionGuideGranted
			if !s.deviceNeedsPermission && errors.Is(s.remoteState.err, xiaomi.ErrInputMonitoringRequired) {
				s.remoteState.err = nil
			}
		case permissionGuidePostEvent:
			s.outputNeedsPermission = row.access != permissionGuideGranted
		}
	}
	if oldOutput && !s.outputNeedsPermission && s.remoteEnabled() && s.requireDeviceAccess() == nil {
		s.refreshRemoteOutput(false)
	}
	s.maybeAutoEnableRemote(snapshot)
	return oldInput != s.deviceNeedsPermission || oldOutput != s.outputNeedsPermission
}

func (s *shell) wantsAutomaticRemote() bool {
	return !s.closing && !s.isolatedDevelopment && s.plugins != nil && s.selectedProfile != "" &&
		s.remoteIntentAllowsStart() && !s.remoteEnabled()
}

func (s *shell) maybeAutoEnableRemote(snapshot permissionGuideSnapshot) {
	if s.remoteState.enabling {
		return
	}
	input, _ := permissionGuideAccessForID(snapshot, permissionGuideInput)
	output, _ := permissionGuideAccessForID(snapshot, permissionGuidePostEvent)
	if remotePermissionBlocked(input) || remotePermissionBlocked(output) {
		s.remoteState.autoEnableAttempted = false
	}
	if input != permissionGuideGranted || output != permissionGuideGranted ||
		!s.wantsAutomaticRemote() || s.remoteState.autoEnableAttempted || s.remoteBusy() ||
		s.powerInputBlocked() || s.audioQuitPending || s.report.AudioCleanupFailed || s.toggleRecoveryNeeded() {
		return
	}
	if s.coordinator != nil {
		state := s.coordinator.core.Snapshot()
		if state.HasSession || len(state.PressedButtons) != 0 || len(state.HeldKeys) != 0 {
			return
		}
	}
	s.enableRemote(false)
}

func remotePermissionBlocked(access permissionGuideAccess) bool {
	return access != permissionGuideGranted && access != permissionGuideUnknown
}

func (s *shell) refreshRemotePermissions() {
	if s.closing {
		return
	}
	read := s.remoteState.readPermissions
	if read == nil {
		read = s.readRemotePermissionSnapshot
	}
	s.reconcileRemotePermissions(read())
}

func (s *shell) reconcileRemotePermissions(snapshot permissionGuideSnapshot) {
	input, _ := permissionGuideAccessForID(snapshot, permissionGuideInput)
	output, _ := permissionGuideAccessForID(snapshot, permissionGuidePostEvent)
	if output == permissionGuideGranted && s.coordinator != nil && s.coordinator.hasExecutableMapping() {
		switch keyoutput.ReadPermissionState() {
		case keyoutput.PermissionStateNotGranted:
			output = permissionGuideNotGranted
		case keyoutput.PermissionStateUnknown:
			output = permissionGuideUnknown
		}
	}
	mic, _ := permissionGuideAccessForID(snapshot, permissionGuideMicrophone)
	bluetooth, _ := permissionGuideAccessForID(snapshot, permissionGuideBluetooth)
	access := permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideInput, access: input}, {id: permissionGuidePostEvent, access: output},
		{id: permissionGuideBluetooth, access: bluetooth}, {id: permissionGuideMicrophone, access: mic},
	}}
	accessChanged := !samePermissionGuideSnapshot(s.keyboardAccess, access)
	s.keyboardAccess = access
	s.reconcileKeyboard(input, output, mic)
	if s.applyRemotePermissionSnapshot(permissionGuideSnapshot{rows: []permissionGuideRow{
		{id: permissionGuideInput, access: input},
		{id: permissionGuidePostEvent, access: output},
	}}) || accessChanged && s.keyboardSettings().Intent != inputIntentOff {
		s.invalidateDeviceView()
	} else {
		// A Bluetooth-only change need not change either shared permission flag.
		s.updateTrayMenu()
	}
	if s.waitingForRemoteBluetooth() && s.liveAudio.bluetoothAuthorized() {
		s.refreshLiveAudio()
		s.invalidateDeviceView()
	}
}

func (s *shell) readRemotePermissionSnapshot() permissionGuideSnapshot {
	rows := make([]permissionGuideRow, 0, 4)
	for _, id := range s.requiredPermissionGuideIDs() {
		switch id {
		case permissionGuideInput:
			rows = append(rows, permissionGuideRow{id: id, access: permissionGuideInputAccess(xiaomi.ListenAccess())})
		case permissionGuideBluetooth:
			if s.remoteSwitchOn() && s.activeDevicePlugin().UsesBluetoothAudio {
				rows = append(rows, permissionGuideRow{id: id, access: permissionGuideBluetoothAccess(permissionguide.ReadBluetoothAccess())})
			}
		case permissionGuideMicrophone:
			rows = append(rows, permissionGuideRow{id: id, access: readMicrophoneAccess()})
		case permissionGuidePostEvent:
			rows = append(rows, permissionGuideRow{id: id, access: permissionGuideAccessibilityAccess(permissionguide.ReadAccessibilityAccess())})
		}
	}
	return permissionGuideSnapshot{rows: rows}
}

func (s *shell) waitingForRemoteBluetooth() bool {
	return s.remoteEnabled() && s.liveAudio.connection == nil && s.liveAudio.bluetoothAuthorized != nil &&
		errors.Is(s.liveAudio.audioFailure, atvv.ErrBluetoothPermission)
}

func (s *shell) stopRemotePermissionPoll() {
	if s.remoteState.permissionPoll != nil {
		s.remoteState.permissionPoll.Stop()
		s.remoteState.permissionPoll = nil
	}
}

func (s *shell) scheduleRemotePermissionPoll() {
	s.stopRemotePermissionPoll()
	if s.closing || !s.report.Ready {
		return
	}
	window := s.window
	mappingVisible := s.page == pageMappings && window != nil && !window.IsDestroyed() && window.IsVisible()
	if !mappingVisible && !(s.wantsAutomaticRemote() && !s.remoteNeedsRestart()) && !s.waitingForRemoteBluetooth() {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(permissionGuidePollInterval, func() {
		mygo.RunOnMain(func() {
			if s.remoteState.permissionPoll != timer {
				return
			}
			// The guide panel has its own polling while open. The first-use
			// permission step may still be visible after that panel closes.
			if s.pollTimer == nil {
				if s.onboardingPermissionSurfaceVisible() {
					s.refreshPermissionGuide()
				} else {
					s.refreshRemotePermissions()
				}
			}
			s.scheduleRemotePermissionPoll()
		})
	})
	s.remoteState.permissionPoll = timer
}
