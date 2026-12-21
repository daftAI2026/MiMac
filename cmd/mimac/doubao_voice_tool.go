package main

import (
	"context"
	"path/filepath"
)

func (recovery *doubaoEditorRecovery) audioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	target := doubaoAudioRouteTarget()
	executable := filepath.Join(config.AppPath, "Contents", "MacOS", target.executableName)
	deps := withCompatApplicationInspector(defaultDoubaoAudioRouteDependencies(), target.bundleID, config.AppPath, executable)
	deps.editorRecovery = recovery
	deps.systemMic, deps.preference = config.systemMic, config.preference
	return openCompatRoute(ctx, config.Generation, filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"), target, executable, config.Locator, deps)
}
