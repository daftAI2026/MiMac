package main

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const (
	volcASRToolID     = "voice-volcengine-streaming"
	volcASRToolName   = "豆包 Seed-ASR"
	volcASRKeySaved   = "volc-asr:key-saved"
	volcASRKeyMissing = "volc-asr:key-missing"
	volcASRKeyError   = "volc-asr:keychain"
	volcASRKeyWrite   = "volc-asr:keychain-write"
)

func discoverVolcASR(ctx context.Context, cfg volcasr.Config) voicetools.Snapshot {
	if ctx.Err() != nil {
		return voicetools.Snapshot{State: voicetools.ReadError}
	}
	store, err := volcASRSecretStore()
	if err != nil {
		return voicetools.Snapshot{State: voicetools.ReadError, Source: volcASRKeyError}
	}
	_, err = readVolcASRCredentials(store, cfg)
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		return voicetools.Snapshot{State: voicetools.ConfigMissing, Source: volcASRKeyMissing}
	case err != nil:
		return voicetools.Snapshot{State: voicetools.ReadError, Source: volcASRKeyError}
	default:
		return voicetools.Snapshot{State: voicetools.Ready, Source: volcASRKeySaved}
	}
}

func volcASRAudioRouteFactory(ctx context.Context, config audioRouteConfig, selection cloudSpeechSelection) (liveAudioRoute, error) {
	store, err := volcASRSecretStore()
	if err != nil {
		return nil, errVolcASRKeychain
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, err := atvv.OpenDeviceOwner(config.Generation, filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"))
	if owner == nil {
		return nil, err
	}
	route, routeErr := newVolcASRRoute(config.Generation, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, key)
	}, owner.Close,
		func(ctx context.Context) (localRecognizer, error) {
			return selection.open(ctx, store)
		}, beginDirectTranscript, directRecognitionPartials{onPartial: config.OnPartial, enabled: config.PartialsEnabled})
	if routeErr != nil {
		return nil, errors.Join(err, routeErr, owner.Close())
	}
	route.discardUnclaimed = owner.DiscardUnclaimedPress
	return route, err
}

func newVolcASRRoute(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error),
	partials directRecognitionPartials) (*directRecognitionRoute, error) {
	route, err := newDirectRecognitionRoute("volcengine-streaming", generation, source, closeDevice, open, capture, partials)
	if err != nil {
		return nil, err
	}
	route.drainTimeout = volcasr.FinalTimeout + 2*time.Second
	return route, nil
}

func openSeedSpeechRecognizer(ctx context.Context, store secretstore.Store, cfg volcasr.Config) (localRecognizer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	creds, err := readVolcASRCredentials(store, cfg)
	if errors.Is(err, secretstore.ErrNotFound) {
		return nil, volcasr.ErrCredentials
	}
	if err != nil {
		return nil, err
	}
	sink, err := volcasr.Open(ctx, cfg, creds)
	if err != nil {
		return nil, err
	}
	return sink, nil
}

func volcASRFailureText(err error) string {
	info, _ := volcasr.FailureInfo(err)
	switch {
	case errors.Is(err, context.Canceled):
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		switch info.Phase {
		case "dial", "upgrade":
			return "连接流式转写服务超时，请稍后重试"
		case "init_write", "init_ack":
			return "流式转写初始化超时，请稍后重试"
		case "drain":
			return "发送末段音频超时，请稍后重试"
		case "final":
			return "等待转写定稿超时，请稍后重试"
		}
		return "流式转写超时，请稍后重试"
	case errors.Is(err, volcasr.ErrCredentials), info.HandshakeError == voicetools.ErrProbeAuthentication:
		return "流式转写未授权，请检查凭据和资源权限"
	case info.HandshakeError == voicetools.ErrProbeRateLimit:
		return "流式转写请求过多，请稍后重试"
	case info.HandshakeError == voicetools.ErrProbeTimeout:
		return "连接流式转写服务超时，请稍后重试"
	case errors.Is(err, volcasr.ErrServer), info.HandshakeError == voicetools.ErrProbeServer:
		return "流式转写服务返回错误，请稍后重试"
	case errors.Is(err, volcasr.ErrConnect):
		return "无法连接流式转写服务，请检查网络和接口地址"
	case errors.Is(err, errVolcASRKeychain):
		return "无法读取流式转写凭据，请检查钥匙串"
	case errors.Is(err, volcasr.ErrTransport):
		return "流式转写连接中断，请检查网络和接口地址"
	case errors.Is(err, volcasr.ErrProtocol):
		return "流式转写服务返回了无法识别的结果"
	default:
		return ""
	}
}
