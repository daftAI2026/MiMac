package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/voicetools"
)

const localASRToolID = "voice-local-asr"

func discoverLocalASR(ctx context.Context, _ voicetools.Locator) voicetools.Snapshot {
	root := os.Getenv("MIMAC_LOCAL_ASR_DIR")
	if root == "" {
		var err error
		root, err = hostDataPath("asr-plugins")
		if err != nil {
			return voicetools.Snapshot{State: voicetools.ReadError, Source: "无法定位离线模型目录"}
		}
	}
	plugin, err := localasr.Discover(ctx, root)
	switch {
	case errors.Is(err, localasr.ErrNoPlugin), errors.Is(err, localasr.ErrChoose), errors.Is(err, localasr.ErrAssets):
		return voicetools.Snapshot{State: voicetools.ConfigMissing, Source: err.Error()}
	case err != nil:
		return voicetools.Snapshot{State: voicetools.ReadError, Source: err.Error()}
	default:
		// The manifest path is this tool's route identity, as a bundle path is
		// for an external app. A refreshed selection retires the old route.
		return voicetools.Snapshot{
			State: voicetools.Ready, AppPath: plugin.Path, Source: plugin.DisplayName,
			Streaming: plugin.Streaming,
		}
	}
}

func localASRAudioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, err := atvv.OpenDeviceOwner(config.Generation, filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"))
	if owner == nil {
		return nil, err
	}
	route, routeErr := newLocalASRRoute(config, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, key)
	}, owner.Close, func() (transcriptTarget, error) {
		return textoutput.BeginDictation(), nil
	})
	if routeErr != nil {
		return nil, errors.Join(err, routeErr, owner.Close())
	}
	route.discardUnclaimed = owner.DiscardUnclaimedPress
	return route, err
}

func newLocalASRRoute(config audioRouteConfig, source xiaomiAudioSourceFactory, closeDevice func() error,
	capture func() (transcriptTarget, error)) (*directRecognitionRoute, error) {
	open := func(ctx context.Context, partials bool) (localRecognizer, error) {
		return localasr.Open(ctx, config.AppPath, partials)
	}
	route, err := newDirectRecognitionRoute(localASRToolID, config.Generation, source, closeDevice,
		func(ctx context.Context) (localRecognizer, error) { return open(ctx, false) }, capture,
		directRecognitionPartials{onPartial: config.OnPartial, enabled: config.PartialsEnabled, openWithPartials: open})
	if route != nil {
		route.drainTimeout = localasr.DrainTimeout
	}
	return route, err
}

func localASRToolStatus(tool *voiceTool) string {
	switch {
	case !tool.active:
		return "未启用"
	case tool.busy:
		return "正在检查离线模型"
	case tool.snapshot.State == voicetools.Ready:
		return "已读取模型配置：" + tool.snapshot.Source
	default:
		return tool.snapshot.Source
	}
}
