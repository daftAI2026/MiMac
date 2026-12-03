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
	volcASRToolID   = "voice-volcengine-streaming"
	volcASRToolName = "豆包 Seed-ASR"
	volcASRKeyError = "volc-asr:keychain"
	volcASRKeyWrite = "volc-asr:keychain-write"
)

func discoverVolcASR(ctx context.Context, _ voicetools.Locator) voicetools.Snapshot {
	cfg, err := currentVolcASRConfig()
	if err != nil || ctx.Err() != nil {
		return voicetools.Snapshot{State: voicetools.ReadError}
	}
	store, err := volcASRSecretStore()
	if err != nil {
		return voicetools.Snapshot{State: voicetools.ReadError, Source: volcASRKeyError}
	}
	_, err = readVolcASRCredentials(store, cfg)
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		return voicetools.Snapshot{State: voicetools.ConfigMissing}
	case err != nil:
		return voicetools.Snapshot{State: voicetools.ReadError, Source: volcASRKeyError}
	default:
		return voicetools.Snapshot{State: voicetools.Ready}
	}
}

func volcASRAudioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	cfg, err := currentVolcASRConfig()
	if err != nil {
		return nil, err
	}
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

func volcASRToolStatus(tool *voiceTool) string {
	switch {
	case !tool.active:
		return "未启用"
	case tool.busy:
		return "正在读取配置"
	case tool.snapshot.State == voicetools.Ready:
		return "凭据已存入钥匙串"
	case tool.snapshot.State == voicetools.ConfigMissing:
		return "请设置 App ID 和 Access Token"
	case tool.snapshot.Source == volcASRKeyError:
		return "无法读取钥匙串"
	case tool.snapshot.Source == volcASRKeyWrite:
		return "未能更新钥匙串"
	default:
		return "无法读取转写配置"
	}
}

func volcASRFailureText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "流式转写超时，请稍后重试"
	case errors.Is(err, volcasr.ErrCredentials), errors.Is(err, volcasr.ErrServer):
		return "流式转写请求被拒绝，请检查凭据、资源 ID 和额度"
	case errors.Is(err, errVolcASRKeychain):
		return "无法读取流式转写凭据，请检查钥匙串"
	case errors.Is(err, volcasr.ErrConnect), errors.Is(err, volcasr.ErrTransport):
		return "流式转写连接中断，请检查网络和接口地址"
	case errors.Is(err, volcasr.ErrProtocol):
		return "流式转写服务返回了无法识别的结果"
	default:
		return ""
	}
}
