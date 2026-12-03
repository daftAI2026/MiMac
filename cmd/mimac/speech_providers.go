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
	seedProvider    = speechProvider{volcASRToolName, "seed", volcasr.DefaultEndpoint, volcasr.DefaultResourceID, ""}
	customProvider  = speechProvider{name: "自定义 OpenAI 兼容", key: "custom"}
	speechProviders = [...]speechProvider{openAIProvider, groqProvider, siliconProvider, deepgramProvider, seedProvider, customProvider}
)

func batchSpeechProvider(cfg openaispeech.Config) speechProvider {
	if cfg.Protocol == openaispeech.ProtocolDeepgram {
		return deepgramProvider
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	for _, provider := range speechProviders {
		if provider != seedProvider && provider.protocol == cfg.Protocol &&
			provider.endpoint == endpoint && endpoint != "" {
			return provider
		}
	}
	return customProvider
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
func speechEndpointAccount(endpoint string, protocol openaispeech.Protocol) string {
	if protocol != "" {
		endpoint = string(protocol) + "\x00" + endpoint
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
