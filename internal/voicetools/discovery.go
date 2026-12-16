package voicetools

import "context"

// BeginApplicationDiscovery shares the verified-bundle prefix used by
// settings-backed adapters. The adapter still owns its exact application
// lookup and all configuration interpretation.
func (l Locator) BeginApplicationDiscovery(
	ctx context.Context,
	platformRequirement string,
	locate func(context.Context, Locator) (Bundle, State, error),
	metadataErrorSource, identitySource string,
) (context.Context, Snapshot, Bundle, bool) {
	ctx, result, ok := l.BeginDiscovery(ctx, platformRequirement)
	if !ok {
		return ctx, result, Bundle{}, false
	}
	bundle, state, err := locate(ctx, l)
	result.State = state
	result.AppPath = bundle.Path
	if err != nil {
		result.Source = metadataErrorSource
		return ctx, result, bundle, false
	}
	if state != Ready {
		result.Source = identitySource
		return ctx, result, bundle, false
	}
	result.Version = bundle.DisplayVersion()
	return ctx, result, bundle, true
}
