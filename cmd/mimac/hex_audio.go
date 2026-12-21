// [INPUT] ATVV device owner and Hex discovery fingerprint.
// [OUTPUT] Prepared Xiaomi leases attached to shared Hex recognition.
// [POS] Remote-only wrapper around the streaming destination.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"path/filepath"

	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

func hexAudioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	client, err := discoveryForHex(config).open(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := atvv.OpenDeviceOwner(config.Generation, filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"))
	if owner == nil {
		return nil, err
	}
	route, routeErr := newHexAudioRoute(config.Generation, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, key)
	}, owner.Close, client, config.OnPartial, beginDirectTranscript)
	if route != nil {
		route.discardUnclaimed = owner.DiscardUnclaimedPress
	}
	return route, errors.Join(err, routeErr)
}

type hexAudioRoute struct {
	*xiaomiAudioRoute
	*hexRecognition
}

func newHexAudioRoute(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	client hexStreamClient, onPartial func(bridge.SessionToken, string, string) bool,
	capture func() (transcriptTarget, error)) (*hexAudioRoute, error) {
	target, err := newHexRecognition(client, onPartial, capture)
	if err != nil {
		return nil, err
	}
	base, err := newXiaomiPCMRoute(generation, source, closeDevice, 16000, func(context.Context) (audiosession.Sink, error) {
		return target.newSink(), nil
	})
	if err != nil {
		return nil, err
	}
	return &hexAudioRoute{base, target}, nil
}

func (r *hexAudioRoute) Prepare(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
	resources, err := r.xiaomiAudioRoute.Prepare(ctx, token)
	if err != nil {
		return resources, err
	}
	lease, ok := resources.Sink.(preparedAudioSink)
	if !ok {
		return resources, errors.New("hex route: prepared stream sink lease is missing")
	}
	sink, ok := lease.inner.(*hexSessionSink)
	if !ok {
		return resources, errors.New("hex route: prepared stream sink is missing")
	}
	return r.attach(resources, sink, token)
}

func (r *hexAudioRoute) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	_ = r.targets.ClosePending()
	if r.xiaomiAudioRoute == nil {
		return nil
	}
	return r.xiaomiAudioRoute.Close(ctx)
}

var _ liveAudioRoute = (*hexAudioRoute)(nil)
