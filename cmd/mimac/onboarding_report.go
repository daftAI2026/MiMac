// [INPUT] Explicit host report and first-use transitions on the MyGo thread.
// [OUTPUT] Bounded event order, binding revision and capability counts, never user content.
// [POS] Optional diagnostics. No file, timer or additional capability read.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import "time"

type onboardingEvent struct {
	TimeMS   int64          `json:"time_ms"`
	Event    string         `json:"event"`
	Step     onboardingStep `json:"step"`
	Revision uint64         `json:"revision"`
	Keyboard bool           `json:"keyboard"`
	Remote   bool           `json:"remote"`
	Required int            `json:"required,omitempty"`
	Granted  int            `json:"granted,omitempty"`
}

// Only constant event names are supplied by the transition owners. A nil
// slice is the ordinary host without --host-report.
func (s *shell) recordOnboarding(event string) {
	events := s.report.Onboarding
	if events == nil {
		return
	}
	const limit = 48
	if len(events) == limit {
		copy(events, events[1:])
		events = events[:limit-1]
	}
	devices := s.committedOnboardingDevices()
	next := onboardingEvent{
		TimeMS: time.Now().UnixMilli(), Event: event, Step: s.onboarding.step, Revision: s.bindings.Revision,
		Keyboard: devices&onboardingDeviceKeyboard != 0, Remote: devices&onboardingDeviceRemote != 0,
	}
	if next.Step == onboardingStepPermissions || next.Step == onboardingStepCompletion {
		status := summarizeOnboardingPermissions(s.onboarding.permissionSnapshot.rows)
		next.Required, next.Granted = status.total, status.granted
	}
	s.report.Onboarding = append(events, next)
}
