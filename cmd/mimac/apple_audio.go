// [INPUT] Apple recognition configuration and ATVV leases.
// [OUTPUT] Remote speech recognition through the common destination.
// [POS] Apple route assembly.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

type appleAudioRoute = xiaomiDirectRoute
type appleRoutePartialConfig = directRecognitionPartials

func openAppleAudioRoute(generation uint64, deviceLibrary, speechLibrary, locale string, onPartial func(bridge.SessionToken, string, string) bool, partialsEnabled func() bool) (liveAudioRoute, error) {
	owner, err := atvv.OpenDeviceOwner(generation, deviceLibrary)
	if owner == nil {
		return nil, err
	}
	openSpeech := func(ctx context.Context, enablePartials bool) (localRecognizer, error) {
		sink, err := applespeech.Open(ctx, applespeech.Config{LibraryPath: speechLibrary, Locale: locale, SampleRate: 16000, EnablePartials: enablePartials})
		if sink == nil {
			return nil, err
		}
		return sink, err
	}
	route, routeErr := newAppleAudioRoute(generation, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, key)
	}, owner.Close, func(ctx context.Context) (localRecognizer, error) {
		return openSpeech(ctx, false)
	}, beginDirectTranscript, appleRoutePartialConfig{onPartial: onPartial, enabled: partialsEnabled, openWithPartials: openSpeech})
	if route != nil {
		route.discardUnclaimed = owner.DiscardUnclaimedPress
	}
	return route, errors.Join(err, routeErr)
}

func newAppleAudioRoute(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error),
	partials ...appleRoutePartialConfig) (*appleAudioRoute, error) {
	r, err := newDirectRecognitionRoute("apple", open, capture, partials...)
	if err != nil {
		return nil, err
	}
	return r.withXiaomi(generation, source, closeDevice)
}
