package main

// releaseSettingsAssets drops decoded view-only assets after the
// workspace or onboarding window has detached. The shell keeps device, mapping, and status state.
func (s *shell) releaseSettingsAssets() {
	s.brandMark = nil
	s.modelAssets = nil
	s.navigationSymbols = nil
	if s.preferencesWindow == nil && s.onboarding.window == nil && s.guideWindow == nil {
		s.appIcon = nil
	}
	for _, icon := range s.voiceToolIcons {
		if icon.cancel != nil {
			icon.cancel()
		}
	}
	s.voiceToolIcons = nil
	clear(controlSymbols)
}
