package main

import (
	"errors"

	"mimac.local/mimac/internal/bridge"
)

type keySink interface {
	Submit([]bridge.Effect) error
	ReleaseAll() error
	Close() error
	Held() []bridge.Key
}

func (s *shell) outputFaulted() bool {
	return s.coordinator != nil && s.coordinator.core.Snapshot().OutputFailureID != 0
}

func (d *deviceCoordinator) attachOutput(sink keySink) error {
	d.sink = sink
	return d.step(bridge.ScopeAvailable(true))
}

func (d *deviceCoordinator) detachOutput() error {
	if d.sink == nil {
		return nil
	}
	// Disabling the selected output makes its action scope unavailable.
	// Permission failures use OutputFailed instead of changing this scope.
	stepErr := d.step(bridge.ScopeAvailable(false))
	if closeErr := d.sink.Close(); closeErr != nil {
		return errors.Join(stepErr, closeErr)
	}
	// Close proves the native ledger was released even if the last ordinary
	// submission failed. Do not retain an already closed sink as a live module.
	d.sink = nil
	if failure := d.core.Snapshot().OutputFailureID; failure != 0 {
		return d.step(bridge.OutputRecovered(failure))
	}
	return nil
}

func (d *deviceCoordinator) hasExecutableMapping() bool {
	for button, keys := range d.mappings {
		if button != d.voiceButton && len(keys) != 0 {
			return true
		}
	}
	if d.voiceButton != "" && d.resolveVoiceAction != nil {
		if _, err := d.resolveVoiceAction(); err == nil {
			return true
		}
	}
	if d.resolveAction != nil {
		for button, ref := range d.actions {
			if button == d.voiceButton {
				continue
			}
			if _, err := d.resolveAction(ref); err == nil {
				return true
			}
		}
	}
	return false
}
