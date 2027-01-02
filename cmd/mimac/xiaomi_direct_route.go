// [INPUT] ATVV device reservation and a direct recognition destination.
// [OUTPUT] Independently numbered prearmed remote leases.
// [POS] Remote-only wrapper for direct dictation.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

type xiaomiDirectRoute struct {
	*xiaomiAudioRoute
	*directRecognitionRoute
}

func (r *directRecognitionRoute) withXiaomi(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error) (*xiaomiDirectRoute, error) {
	base, err := newXiaomiPCMRoute(generation, source, closeDevice, 16000, func(context.Context) (audiosession.Sink, error) { return r.newSink(), nil })
	if err != nil {
		return nil, err
	}
	return &xiaomiDirectRoute{base, r}, nil
}

func (r *xiaomiDirectRoute) Prepare(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
	res, err := r.xiaomiAudioRoute.Prepare(ctx, token)
	if err != nil {
		return res, err
	}
	lease, ok := res.Sink.(preparedAudioSink)
	if !ok {
		return res, errors.New("direct recognition lease missing")
	}
	sink, ok := lease.inner.(*directRecognitionSink)
	if !ok {
		return res, errors.New("direct recognition sink missing")
	}
	sink.remotePauseScoring = r.earlyPieces
	res.ReadyOnPCM = r.readyOnPCM
	return r.attach(res, sink, token)
}

func (r *xiaomiDirectRoute) Close(ctx context.Context) error {
	return errors.Join(r.targets.ClosePending(), r.xiaomiAudioRoute.Close(ctx))
}

func localASRAudioRouteFactory(ctx context.Context, cfg audioRouteConfig) (liveAudioRoute, error) {
	return remoteRecognition(ctx, cfg, nil)
}

func openAISpeechAudioRouteFactory(ctx context.Context, cfg audioRouteConfig) (liveAudioRoute, error) {
	r, err := cloudRecognition(cfg, beginDirectTranscript)
	if err != nil {
		return nil, err
	}
	return remoteRecognition(ctx, cfg, r)
}

func remoteRecognition(ctx context.Context, cfg audioRouteConfig, r *directRecognitionRoute) (liveAudioRoute, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, err := atvv.OpenDeviceOwner(cfg.Generation, filepath.Join(cfg.ResourcesPath, "libMiMacATVV.dylib"))
	if owner == nil {
		return nil, err
	}
	source := func(ctx context.Context, k atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, k)
	}
	if r == nil {
		route, e := newLocalASRRoute(ctx, cfg, source, owner.Close, beginDirectTranscript, mygo.Power.KeepRunning)
		if e != nil {
			return nil, errors.Join(err, e, owner.Close())
		}
		route.discardUnclaimed = owner.DiscardUnclaimedPress
		return route, err
	}
	route, e := r.withXiaomi(cfg.Generation, source, owner.Close)
	if e != nil {
		return nil, errors.Join(err, e, owner.Close())
	}
	route.discardUnclaimed = owner.DiscardUnclaimedPress
	return route, err
}

func newVolcASRRoute(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error),
	partials directRecognitionPartials) (*xiaomiDirectRoute, error) {
	route, err := seedRecognition(open, capture, partials)
	if err != nil {
		return nil, err
	}
	return route.withXiaomi(generation, source, closeDevice)
}

func newOpenAISpeechRoute(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error), timeout time.Duration) (*xiaomiDirectRoute, error) {
	route, err := batchRecognition(open, capture, timeout)
	if err != nil {
		return nil, err
	}
	return route.withXiaomi(generation, source, closeDevice)
}

func newLocalASRRoute(ctx context.Context, config audioRouteConfig, source xiaomiAudioSourceFactory, closeDevice func() error,
	capture func() (transcriptTarget, error), keepRunning func(string) func()) (*localASRDirectRoute, error) {
	if closeDevice == nil {
		return nil, errors.New("local ASR: missing device owner")
	}
	warmContext, cancelWarmup := context.WithCancel(ctx)
	route, runtime, err := localRecognition(config, capture, keepRunning, cancelWarmup)
	if err != nil {
		cancelWarmup()
		return nil, err
	}
	remote, err := route.withXiaomi(config.Generation, source, func() error { cancelWarmup(); return closeDevice() })
	if err != nil {
		cancelWarmup()
		return nil, err
	}
	return &localASRDirectRoute{xiaomiDirectRoute: remote, runtime: runtime, warmContext: warmContext, cancelWarmup: cancelWarmup, manifestPath: config.AppPath, plugin: config.local, draft: config.dflash}, nil
}

// localASRDirectRoute starts its background warmup only after the existing
// connection has created this route with device ownership. It never opens a
// second device route or owns a second worker.
type localASRDirectRoute struct {
	*xiaomiDirectRoute
	runtime      *localasr.Runtime
	warmContext  context.Context
	cancelWarmup context.CancelFunc
	manifestPath string
	plugin       *localasr.Plugin
	draft        bool
}

func (r *localASRDirectRoute) Start() error {
	if err := r.xiaomiDirectRoute.Start(); err != nil {
		return err
	}
	go func() {
		lease, err := hostOffline.acquire(r.warmContext, offlineWarm)
		if err != nil {
			return
		}
		defer lease.release()
		if lease.runtime != r.runtime {
			return
		}
		if r.plugin != nil {
			err = r.runtime.WarmVerifiedWithOptions(lease.ctx, r.plugin, localasr.RequestOptions{DFlashEnabled: r.draft})
		} else {
			err = r.runtime.Warm(lease.ctx, r.manifestPath)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("local ASR: background warmup: %v", err)
		}
	}()
	return nil
}

func (r *localASRDirectRoute) ReclaimIdle() {
	if r != nil {
		// An activity acquisition may still be queued on MyGo's main thread.
		// Fence that warmup before deciding whether its worker is idle.
		r.cancelWarmup()
		hostOffline.cancelBackground()
		go r.runtime.ReclaimIdle()
	}
}
