// [INPUT] Saved cloud settings, current tool revision and the configured provider inventory.
// [OUTPUT] Non-secret names for the current selection, provider cards and menus.
// [POS] Main-thread presentation only. Recognition and credentials use the saved selection.
package main

import "path/filepath"

type cloudSpeechDisplay struct {
	sequence uint64
	provider speechProvider
	labels   speechModelLabels
	fallback string
}

// Completion and a live press can both precede the asynchronous plugin list.
// Keep only presentation data for the current revision, including a failed
// lookup. Saving settings or switching providers invalidates it immediately.
func (s *shell) cloudSpeechDisplay() *cloudSpeechDisplay {
	var sequence uint64
	if tool := s.cloudSpeechTool(); tool != nil {
		sequence = tool.sequence
	}
	if d := s.cloudDisplay; d != nil && d.sequence == sequence {
		return d
	}
	d := &cloudSpeechDisplay{sequence: sequence}
	s.cloudDisplay = d
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return d
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return d
	}
	dir := filepath.Dir(path)
	d.provider = settings.provider()
	if settings.Seed == nil && (d.provider == seedProvider || settings.SeedUseForDictationFallback) {
		// Only the resource affects presentation. Never probe a legacy key.
		cfg, err := settings.seedConfigWithStore(dir, nil)
		if err != nil {
			// Do not retry through selection(), which can probe legacy credentials.
			if d.provider == seedProvider {
				return d
			}
			settings.SeedUseForDictationFallback = false
		} else {
			settings.Seed = &cfg
		}
	}
	if sel, err := settings.selection(dir, d.provider); err == nil {
		d.labels = sel.modelLabels()
	}
	if fallback, ok := settings.fallbackSelection(dir); ok {
		d.fallback = fallback.provider.key
	}
	return d
}

func (s *shell) currentCloudProvider() speechProvider {
	return s.cloudSpeechDisplay().provider
}

func (s *shell) cloudModelLabels(p speechProvider) speechModelLabels {
	if d := s.cloudSpeechDisplay(); p == d.provider {
		return d.labels
	}
	return s.cloudProviderLabels[p.key]
}
