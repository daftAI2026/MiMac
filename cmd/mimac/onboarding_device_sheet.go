// [INPUT] Onboarding device choice and existing settings-sheet actions.
// [OUTPUT] Existing native connection guidance attached to the onboarding window.
// [POS] Onboarding entry into the shared device settings sheet.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

func (s *shell) showOnboardingRemoteSettings() {
	if s.closing || s.onboarding.window == nil || s.onboarding.window.IsDestroyed() {
		return
	}
	s.beginSettingsModal(deviceConnectionModalID, true, s.activeProfile().ID)
}
