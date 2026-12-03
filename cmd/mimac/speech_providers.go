package main

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
)

type speechProvider struct {
	name, key, endpoint, model string
	protocol                   openaispeech.Protocol
}

var (
	openAIProvider  = speechProvider{"OpenAI", "openai", openaispeech.DefaultBaseURL, openaispeech.DefaultModel, ""}
	groqProvider    = speechProvider{"Groq", "groq", "https://api.groq.com/openai/v1", "whisper-large-v3-turbo", ""}
	siliconProvider = speechProvider{"硅基流动 SenseVoice", "siliconflow", "https://api.siliconflow.cn/v1",
		"FunAudioLLM/SenseVoiceSmall", ""}
	deepgramProvider = speechProvider{"Deepgram", "deepgram", openaispeech.DeepgramBaseURL,
		openaispeech.DeepgramDefaultModel, openaispeech.ProtocolDeepgram}
	elevenLabsProvider = speechProvider{"ElevenLabs", "elevenlabs", openaispeech.ElevenLabsBaseURL,
		openaispeech.ElevenLabsDefaultModel, openaispeech.ProtocolElevenLabs}
	seedProvider    = speechProvider{volcASRToolName, "seed", volcasr.DefaultEndpoint, volcasr.DefaultResourceID, ""}
	customProvider  = speechProvider{name: "自定义 OpenAI 兼容", key: "custom"}
	speechProviders = [...]speechProvider{openAIProvider, groqProvider, siliconProvider, deepgramProvider, elevenLabsProvider, seedProvider, customProvider}
)

func batchSpeechProvider(cfg openaispeech.Config) speechProvider {
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	for _, provider := range speechProviders {
		if provider != seedProvider && provider.protocol == cfg.Protocol &&
			(cfg.Protocol != "" || (provider.endpoint == endpoint && endpoint != "")) {
			return provider
		}
	}
	return customProvider
}

type speechModelOption struct {
	label, id    string
	compactLabel string
}

func (p speechProvider) models() []speechModelOption {
	switch p {
	case openAIProvider:
		return []speechModelOption{
			{label: "GPT-Transcribe", id: p.model},
			{label: "GPT-4o Transcribe（旧版）", id: "gpt-4o-transcribe", compactLabel: "GPT-4o（旧版）"},
			{label: "GPT-4o mini Transcribe（旧版）", id: "gpt-4o-mini-transcribe", compactLabel: "GPT-4o mini（旧版）"},
			{label: "Whisper（旧版）", id: "whisper-1"},
		}
	case groqProvider:
		return []speechModelOption{
			{label: "Whisper Large v3 Turbo", id: p.model, compactLabel: "Whisper Turbo"},
			{label: "Whisper Large v3", id: "whisper-large-v3", compactLabel: "Whisper v3"},
		}
	case siliconProvider:
		return []speechModelOption{{label: "SenseVoiceSmall", id: p.model}, {label: "TeleSpeechASR", id: "TeleAI/TeleSpeechASR"}}
	case deepgramProvider:
		return []speechModelOption{{label: "Nova-3", id: p.model}, {label: "Nova-2", id: "nova-2"}}
	case elevenLabsProvider:
		return []speechModelOption{{label: "Scribe V2", id: p.model}}
	case seedProvider:
		return []speechModelOption{{label: "2.0 小时版", id: p.model}, {label: "2.0 并发版", id: "volc.seedasr.sauc.concurrent"},
			{label: "1.0 小时版", id: "volc.bigasr.sauc.duration"}, {label: "1.0 并发版", id: "volc.bigasr.sauc.concurrent"}}
	default:
		return nil
	}
}

func (p speechProvider) batchConfig(previous openaispeech.Config) openaispeech.Config {
	if p == batchSpeechProvider(previous) {
		return previous
	}
	// An existing fallback opt-in applies to its original endpoint only.
	return openaispeech.Config{
		BaseURL: p.endpoint, Model: p.model, Protocol: p.protocol, Timeout: previous.Timeout,
		MaxAudioBytes: previous.MaxAudioBytes,
	}
}

// Keep existing accounts byte-for-byte compatible. Native batch protocols
// get their own scope even when configured to use an identical URL.
func speechEndpointAccount(endpoint, scope string) string {
	if scope != "" {
		endpoint = scope + "\x00" + endpoint
	}
	digest := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(digest[:])
}

func speechProviderMenu(c *ui.Context, a appearance, current speechProvider, disabled bool, indicator *ui.Bitmap, choose func(speechProvider)) {
	appMenuButton(c, a, current.name, disabled, indicator, func(menu *ui.Menu) {
		for _, provider := range speechProviders {
			if menu.Item(provider.name).Checked(provider == current).Chosen() && provider != current && !disabled {
				choose(provider)
				c.Invalidate()
			}
		}
	}).Label("选择供应商").FillWidth()
}
