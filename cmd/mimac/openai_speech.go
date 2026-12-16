package main

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const (
	openAISpeechToolID         = "voice-openai-compatible"
	openAISpeechKeySaved       = "openai-speech:key-saved"
	openAISpeechKeyMissing     = "openai-speech:key-missing"
	openAISpeechKeyUnavailable = "openai-speech:key-unavailable"
	openAISpeechKeyWriteFailed = "openai-speech:key-write-failed"
)

func discoverOpenAISpeech(ctx context.Context, _ voicetools.Locator) voicetools.Snapshot {
	cfg, err := currentCloudSpeechSelection()
	if err != nil || ctx.Err() != nil {
		return voicetools.Snapshot{State: voicetools.ReadError}
	}
	if cfg.provider == seedProvider {
		return discoverVolcASR(ctx, cfg.seed)
	}
	return discoverBatchSpeech(cfg)
}

func discoverBatchSpeech(selection cloudSpeechSelection) voicetools.Snapshot {
	store, err := openAISpeechSecretStore()
	if err != nil {
		return voicetools.Snapshot{State: voicetools.ReadError, Source: openAISpeechKeyUnavailable}
	}
	cfg, err := withProviderCredential(store, selection.batch, selection.provider)
	switch {
	case errors.Is(err, errOpenAISpeechKeyMissing):
		return voicetools.Snapshot{State: voicetools.ConfigMissing, Source: openAISpeechKeyMissing}
	case err != nil:
		return voicetools.Snapshot{State: voicetools.ReadError, Source: openAISpeechKeyUnavailable}
	case cfg.APIKey != "":
		return voicetools.Snapshot{State: voicetools.Ready, Source: openAISpeechKeySaved}
	default:
		return voicetools.Snapshot{State: voicetools.Ready, Source: openAISpeechKeyMissing}
	}
}

func openAISpeechAudioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	cfg, err := currentCloudSpeechSelection()
	if err != nil {
		return nil, err
	}
	if cfg.provider == seedProvider {
		return volcASRAudioRouteFactory(ctx, config, cfg)
	}
	return batchSpeechAudioRouteFactory(ctx, config, cfg)
}

func batchSpeechAudioRouteFactory(ctx context.Context, config audioRouteConfig, selection cloudSpeechSelection) (liveAudioRoute, error) {
	store, err := openAISpeechSecretStore()
	if err != nil {
		return nil, errOpenAISpeechKeychain
	}
	open := func(ctx context.Context) (localRecognizer, error) { return selection.open(ctx, store) }
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, err := atvv.OpenDeviceOwner(config.Generation, filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"))
	if owner == nil {
		return nil, err
	}
	route, routeErr := newOpenAISpeechRoute(config.Generation, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, key)
	}, owner.Close, open, beginDirectTranscript, selection.batch.Timeout)
	if routeErr != nil {
		return nil, errors.Join(err, routeErr, owner.Close())
	}
	route.discardUnclaimed = owner.DiscardUnclaimedPress
	return route, err
}

func openBatchSpeechRecognizer(ctx context.Context, store secretstore.Store, cfg openaispeech.Config, provider speechProvider) (*openaispeech.Sink, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionConfig, err := withProviderCredential(store, cfg, provider)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionConfig.OpenAILanguageHints = provider == openAIProvider
	client, err := openaispeech.NewClient(sessionConfig)
	if err != nil {
		return nil, err
	}
	return client.NewSink(), nil
}

func (s cloudSpeechSelection) open(ctx context.Context, store secretstore.Store) (localRecognizer, error) {
	if s.provider == seedProvider {
		return openSeedSpeechRecognizer(ctx, store, s.seed)
	}
	sink, err := openBatchSpeechRecognizer(ctx, store, s.batch, s.provider)
	if err != nil {
		return nil, err
	}
	return sink, nil
}

func newOpenAISpeechRoute(generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error), timeout time.Duration) (*directRecognitionRoute, error) {
	route, err := newDirectRecognitionRoute("openai-speech", generation, source, closeDevice, open, capture)
	if err != nil {
		return nil, err
	}
	route.drainTimeout = timeout + 2*time.Second
	return route, nil
}

func openAISpeechFailureText(err error) string {
	if errors.Is(err, context.Canceled) {
		return ""
	}
	// A shared cloud tool may be running Seed. Preserve its stage before
	// matching generic deadlines from batch requests.
	if _, ok := volcasr.FailureInfo(err); ok {
		return volcASRFailureText(err)
	}
	switch {
	case errors.Is(err, openaispeech.ErrAudioTooLong):
		return "录音超过转写长度上限，请缩短后重试"
	case errors.Is(err, openaispeech.ErrUnauthorized), errors.Is(err, errOpenAISpeechKeyMissing):
		return "转写服务未授权，请检查 API 密钥"
	case errors.Is(err, errOpenAISpeechKeychain):
		return "无法读取 API 密钥，请检查钥匙串"
	case errors.Is(err, openaispeech.ErrRateLimited):
		return "转写服务请求过多，请稍后重试"
	case errors.Is(err, context.DeadlineExceeded):
		return "转写超时，请稍后重试"
	case errors.Is(err, openaispeech.ErrNetwork):
		return "无法连接转写服务，请检查网络和接口地址"
	case errors.Is(err, openaispeech.ErrServer):
		return "转写服务暂不可用，请稍后重试"
	case errors.Is(err, openaispeech.ErrRequest):
		return "转写请求被拒绝，请检查接口地址和模型"
	case errors.Is(err, openaispeech.ErrResponse):
		return "转写服务返回了无法识别的结果"
	default:
		return volcASRFailureText(err)
	}
}

func openAISpeechToolStatus(tool *voiceTool) string {
	switch {
	case !tool.active:
		return "未启用"
	case tool.busy:
		return "正在读取配置"
	case tool.snapshot.State == voicetools.Ready:
		return "已读取转写配置"
	case tool.snapshot.Source == volcASRKeyMissing:
		return "请设置豆包语音凭据"
	case tool.snapshot.Source == openAISpeechKeyMissing:
		return "请设置 API 密钥"
	case tool.snapshot.Source == openAISpeechKeyUnavailable || tool.snapshot.Source == volcASRKeyError:
		return "无法读取钥匙串"
	case tool.snapshot.Source == openAISpeechKeyWriteFailed || tool.snapshot.Source == volcASRKeyWrite:
		return "未能更新钥匙串，请检查密钥后重试"
	default:
		return "无法读取转写配置"
	}
}
