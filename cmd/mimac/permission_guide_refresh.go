// [INPUT] Current guide visibility and operating-system capability snapshots.
// [OUTPUT] Guide and onboarding permission projections, plus shared remote reconciliation.
// [POS] Permission snapshot and existing guide polling. Update CLAUDE.md.
package main

import (
	"time"

	"mimac.local/mimac/internal/platform/permissionguide"
)

func permissionGuideTimerCurrent(token, current uint64) bool {
	return token == current
}

func (s *shell) onboardingPermissionSurfaceVisible() bool {
	window := s.onboarding.window
	return window != nil && !window.IsDestroyed() && window.IsVisible() && s.onboarding.step == onboardingStepPermissions
}

func (s *shell) permissionGuideVisible() bool {
	window := s.guideWindow
	return window != nil && !window.IsDestroyed() && window.IsVisible()
}

func (s *shell) permissionGuideRefreshSurfaceVisible() bool {
	return s.permissionGuideVisible() || s.onboardingPermissionSurfaceVisible()
}

func (s *shell) permissionGuideInteractionActive() bool {
	return s.iconDragging || (s.dropGuide != nil && s.dropGuide.active)
}

func (s *shell) publishPermissionGuideSnapshot(next permissionGuideSnapshot) (guideChanged, onboardingChanged bool) {
	for _, change := range permissionGuideAccessTransitions(s.snapshot, next) {
		permissionGuideTrace(permissionGuideTracePermissionChange, change.id, permissionGuideTraceChanged, change.to, change.from)
	}
	guideChanged = !samePermissionGuideSnapshot(s.snapshot, next)
	s.snapshot = next
	s.finishPermissionGuideNativeRequest(next)
	if !permissionGuideHasPendingAuthorization(next) {
		s.stopPermissionGuideReadback()
		s.stopPermissionGuidePolling()
	}
	s.reconcileRemotePermissions(next)
	if s.onboarding.step == onboardingStepPermissions {
		s.onboarding.permissionSnapshot = next
		onboardingChanged = guideChanged
		if onboardingChanged && s.onboardingPermissionSurfaceVisible() {
			s.onboarding.window.Invalidate()
		}
	}
	return guideChanged, onboardingChanged
}

func (s *shell) refreshPermissionGuideSnapshot() bool {
	if s.closing {
		return false
	}
	window := s.guideWindow
	if window == nil || window.IsDestroyed() || !window.IsVisible() {
		if !s.onboardingPermissionSurfaceVisible() {
			return false
		}
		next := s.readPermissionGuideSnapshot()
		s.publishPermissionGuideSnapshot(next)
		return true
	}

	previous := s.snapshot
	next := s.readPermissionGuideSnapshot()
	closeOnboardingGuide, finishSettingsVisit := s.onboarding.completePermissionVisit(previous, next)
	previousHeight := permissionGuideWindowHeight(previous)
	changed, _ := s.publishPermissionGuideSnapshot(next)
	if attempt := s.repairAttempt; attempt != nil && !permissionGuideRepairPending(next, attempt.id) {
		s.repairAttempt = nil
	}
	if nextHeight := permissionGuideWindowHeight(next); nextHeight != previousHeight {
		window.SetSize(permissionGuideWidth, nextHeight)
	}
	if changed && s.page == pageGeneral && s.preferencesForm != nil {
		s.syncPreferencesForm()
	}
	if closeOnboardingGuide {
		s.closePermissionGuide()
		if finishSettingsVisit {
			permissionguide.FinishSystemSettingsVisit()
		}
		return true
	}
	if changed && s.followActive && permissionGuideHasPendingAuthorization(next) {
		s.armPermissionGuideReadback(0)
	}
	stateChanged := s.advancePermissionGuide()
	if changed && !stateChanged {
		s.prepareDragRegistration(s.currentID)
	}
	if changed || stateChanged {
		window.Invalidate()
	}
	return true
}

func (s *shell) schedulePermissionGuideReadback() {
	if s.followActive || s.settingsOpenedFor != 0 || s.permissionGuideNativeRequest != 0 {
		s.armPermissionGuideReadback(s.permissionGuideNativeRequest)
	}
	// Activation can reveal a revocation on a completed, standalone card.
	s.schedulePermissionGuidePoll(s.guideWindow, s.generation)
}

func (s *shell) stopPermissionGuideReadback() {
	s.readbackUntil = time.Time{}
	s.permissionGuideNativeRequest = 0
}

func permissionGuideHasPendingAuthorization(snapshot permissionGuideSnapshot) bool {
	for _, row := range snapshot.rows {
		if row.access != permissionGuideGranted && row.access != permissionGuideRestricted {
			return true
		}
	}
	return false
}

func (s *shell) armPermissionGuideReadback(nativeRequest permissionGuideID) {
	if s.closing || !s.permissionGuideRefreshSurfaceVisible() || !permissionGuideHasPendingAuthorization(s.snapshot) {
		return
	}
	until := time.Now().Add(permissionGuideReadbackDuration)
	if until.After(s.readbackUntil) {
		s.readbackUntil = until
	}
	if nativeRequest != 0 {
		s.permissionGuideNativeRequest = nativeRequest
	}
}

func (s *shell) finishPermissionGuideNativeRequest(snapshot permissionGuideSnapshot) {
	if s.permissionGuideNativeRequest == 0 {
		return
	}
	if access, exists := permissionGuideAccessForID(snapshot, s.permissionGuideNativeRequest); exists && (access == permissionGuideNotDetermined || access == permissionGuideUnknown) {
		return
	}
	s.permissionGuideNativeRequest = 0
	if !s.followActive {
		s.stopPermissionGuideReadback()
	}
}

func (s *shell) permissionGuidePollIntervalAt(now time.Time) time.Duration {
	if now.Before(s.readbackUntil) && permissionGuideHasPendingAuthorization(s.snapshot) {
		return permissionGuideReadbackInterval
	}
	return permissionGuidePollInterval
}
