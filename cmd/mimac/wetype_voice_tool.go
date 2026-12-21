package main

import (
	"context"
	"path/filepath"

	"mimac.local/mimac/internal/adapters/wetype"
	"mimac.local/mimac/internal/voicetools"
)

const compatWeTypeBundleID = "com.tencent.inputmethod.wetype"

// WeType may stop its own input graph when the editor is clicked while Fn is
// still held. The remote owns the recording until physical key-up and EOF.
func wetypeAudioRouteTarget() compatAudioRouteTarget {
	return compatAudioRouteTarget{bundleID: compatWeTypeBundleID, bundleName: "WeType.app",
		executableName: "WeType", name: "WeType", keepSourceOnReceiverStop: true}
}

// WeType prepares its input preference before device startup: changing it at
// Fn-down can race its warm/recording graph handoff. Presses only verify the
// preference. Device ownership, PCM delivery and retirement stay shared.
func wetypeAudioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	deps := defaultCompatAudioRouteDependencies()
	deps.systemMic, deps.preference = config.systemMic, config.preference
	executablePath := filepath.Join(config.AppPath, "Contents", "MacOS", "WeType")
	deps = withCompatApplicationInspector(deps, compatWeTypeBundleID, config.AppPath, executablePath)
	deps.readSelection = func(ctx context.Context, locator voicetools.Locator) (compatAudioSelection, error) {
		uid, err := wetype.ReadPreferredMicrophoneUID(ctx, locator)
		return compatAudioSelection{preferredUID: uid}, err
	}
	deps.requestSelection = wetype.RequestMicrophoneSelectionConfirmed
	deps.prepareSelection = wetype.RequestMicrophoneSelectionConfirmed
	deps.verifySelection = wetype.VerifyMicrophoneSelection
	return openCompatRoute(ctx, config.Generation,
		filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"),
		wetypeAudioRouteTarget(),
		executablePath, config.Locator, deps)
}

func newWeTypeVoicePromptSuppressor(pid int32, executable string) voicePromptSuppressor {
	// An empty baseline hides a compact recorder or parks an expanded recorder.
	// Existing WeType windows use the focus-protected per-window path.
	var baseline interface {
		PrepareObservation() error
		CloseObservation()
		Suppress(context.Context) (wetype.RecordingBarPromptSuppression, wetype.PresentationOutcome, error)
	}
	if visibility := wetype.CaptureRecordingBarVisibilityBaseline(pid, executable); visibility != nil {
		baseline = visibility
	} else if window := wetype.CaptureRecordingBarPromptBaseline(pid, executable); window != nil {
		baseline = window
	} else {
		return nil
	}
	return newPreparedVoicePromptSuppressor(func(ctx context.Context) (voicePromptLease, string, error) {
		lease, outcome, err := baseline.Suppress(ctx)
		return lease, string(outcome), err
	}, baseline.PrepareObservation, baseline.CloseObservation)
}
