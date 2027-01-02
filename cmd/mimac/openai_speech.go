// [INPUT] Frozen cloud selection and session credentials.
// [OUTPUT] One streaming or batch recognizer with no engine fallback.
// [POS] Direct cloud recognition.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"time"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/qwenlive"
	"mimac.local/mimac/internal/adapters/volcasr"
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
	var selected cloudSpeechSelection
	return discoverCloudSelection(ctx, &selected)
}

func discoverCloudSelection(ctx context.Context, selected *cloudSpeechSelection) voicetools.Snapshot {
	cfg, err := currentCloudSpeechSelection()
	if err != nil || ctx.Err() != nil {
		return voicetools.Snapshot{State: voicetools.ReadError}
	}
	*selected = cfg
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

func cloudRecognition(config audioRouteConfig, capture func() (transcriptTarget, error)) (*directRecognitionRoute, error) {
	selection := config.cloud
	openWithVocabulary := func(ctx context.Context, v *compiledVocabulary) (localRecognizer, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if selection.provider == seedProvider {
			store, err := volcASRSecretStore()
			if err != nil {
				return nil, errVolcASRKeychain
			}
			return openSeedSpeechRecognizer(ctx, store, selection.seed, v)
		}
		store, err := openAISpeechSecretStore()
		if err != nil {
			return nil, errOpenAISpeechKeychain
		}
		if selection.provider.qwenStream() {
			return selection.openQwenStream(ctx, store, v)
		}
		return selection.openBatch(ctx, store, v)
	}
	open := func(ctx context.Context) (localRecognizer, error) { return openWithVocabulary(ctx, nil) }
	var route *directRecognitionRoute
	var err error
	switch selection.provider {
	case seedProvider:
		route, err = seedRecognition(open, capture, directRecognitionPartials{enabled: config.PartialsEnabled, onPartial: config.OnPartial})
	case qwenLiveProvider, qwenRealtimeProvider:
		route, err = newDirectRecognitionRoute("qwen-streaming", open, capture, directRecognitionPartials{enabled: config.PartialsEnabled, onPartial: config.OnPartial})
		if err == nil {
			route.openTimeout = qwenlive.OpenTimeout
			route.drainTimeout = qwenlive.FinalTimeout + 2*time.Second
			route.readyOnPCM = true
		}
	case speechProvider{}:
		return nil, errAudioSessionResourcesNotReady
	default:
		route, err = batchRecognition(open, capture, selection.batch.Timeout)
	}
	if err == nil {
		route.openWithVocabulary = openWithVocabulary
	}
	return route, err
}

func openBatchSpeechRecognizer(ctx context.Context, store secretstore.Store, cfg openaispeech.Config, provider speechProvider) (*openaispeech.Sink, error) {
	client, err := batchClient(ctx, store, cfg, provider)
	if err != nil {
		return nil, err
	}
	return client.NewSink(), nil
}

func batchClient(ctx context.Context, store secretstore.Store, cfg openaispeech.Config, provider speechProvider) (*openaispeech.Client, error) {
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
	return openaispeech.NewClient(sessionConfig)
}

func (s cloudSpeechSelection) openBatch(ctx context.Context, store secretstore.Store, v *compiledVocabulary) (localRecognizer, error) {
	client, err := batchClient(ctx, store, s.batch, s.provider)
	if err != nil {
		return nil, err
	}
	if v != nil {
		normalized, err := s.batch.Normalize()
		if err != nil {
			return nil, err
		}
		if key, options := batchDestination(s.provider, normalized); key != "" && v.allowed(key) != nil {
			return &vocabularyBatch{vocab: v, key: key, options: options, limit: normalized.MaxAudioBytes / 2, client: client}, nil
		}
	}
	return client.NewSink(), nil
}

func (s cloudSpeechSelection) open(ctx context.Context, store secretstore.Store) (localRecognizer, error) {
	if s.provider == seedProvider {
		return openSeedSpeechRecognizer(ctx, store, s.seed, nil)
	}
	if s.provider.qwenStream() {
		return s.openQwenStream(ctx, store, nil)
	}
	sink, err := openBatchSpeechRecognizer(ctx, store, s.batch, s.provider)
	if err != nil {
		return nil, err
	}
	return sink, nil
}

func batchRecognition(open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error), timeout time.Duration) (*directRecognitionRoute, error) {
	route, err := newDirectRecognitionRoute("openai-speech", open, capture)
	if err != nil {
		return nil, err
	}
	route.readyOnPCM = true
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
	case errors.Is(err, qwenlive.ErrAudioTooLong), errors.Is(err, openaispeech.ErrAudioTooLong):
		return "录音超过转写长度上限，请缩短后重试"
	case errors.Is(err, qwenlive.ErrCredentials), errors.Is(err, openaispeech.ErrUnauthorized), errors.Is(err, errOpenAISpeechKeyMissing):
		return "转写服务未授权，请检查 API 密钥"
	case errors.Is(err, errOpenAISpeechKeychain):
		return "无法读取 API 密钥，请检查钥匙串"
	case errors.Is(err, openaispeech.ErrRateLimited):
		return "转写服务请求过多，请稍后重试"
	case errors.Is(err, context.DeadlineExceeded):
		return "转写超时，请稍后重试"
	case errors.Is(err, qwenlive.ErrTransport):
		return "实时识别连接中断，请检查网络"
	case errors.Is(err, qwenlive.ErrConnect), errors.Is(err, openaispeech.ErrNetwork):
		return "无法连接转写服务，请检查网络和接口地址"
	case errors.Is(err, qwenlive.ErrServer), errors.Is(err, openaispeech.ErrServer):
		return "转写服务暂不可用，请稍后重试"
	case errors.Is(err, qwenlive.ErrConfig), errors.Is(err, openaispeech.ErrRequest):
		return "转写请求被拒绝，请检查接口地址和模型"
	case errors.Is(err, qwenlive.ErrProtocol), errors.Is(err, openaispeech.ErrResponse):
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
