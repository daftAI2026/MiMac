// [INPUT] Supported speech providers and device capabilities.
// [OUTPUT] Provider metadata, model menu labels and matching local model IDs.
// [POS] Host speech provider catalog.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/qwenlive"
	"mimac.local/mimac/internal/adapters/volcasr"
)

type speechProvider struct {
	name, key, endpoint, model string
	protocol                   openaispeech.Protocol
	websiteURL, apiKeyURL      string
}

var (
	openAIProvider = speechProvider{name: "OpenAI", key: "openai", endpoint: openaispeech.DefaultBaseURL,
		model: openaispeech.DefaultModel, websiteURL: "https://platform.openai.com/", apiKeyURL: "https://platform.openai.com/api-keys"}
	groqProvider = speechProvider{name: "Groq", key: "groq", endpoint: "https://api.groq.com/openai/v1",
		model: "whisper-large-v3-turbo", websiteURL: "https://groq.com/", apiKeyURL: "https://console.groq.com/keys"}
	siliconProvider = speechProvider{name: "硅基流动", key: "siliconflow", endpoint: "https://api.siliconflow.cn/v1",
		model: "FunAudioLLM/SenseVoiceSmall", websiteURL: "https://siliconflow.cn/", apiKeyURL: "https://cloud.siliconflow.cn/account/ak"}
	deepgramProvider = speechProvider{name: "Deepgram", key: "deepgram", endpoint: openaispeech.DeepgramBaseURL,
		model: openaispeech.DeepgramDefaultModel, protocol: openaispeech.ProtocolDeepgram,
		websiteURL: "https://deepgram.com/", apiKeyURL: "https://console.deepgram.com/"}
	elevenLabsProvider = speechProvider{name: "ElevenLabs", key: "elevenlabs", endpoint: openaispeech.ElevenLabsBaseURL,
		model: openaispeech.ElevenLabsDefaultModel, protocol: openaispeech.ProtocolElevenLabs,
		websiteURL: "https://elevenlabs.io/", apiKeyURL: "https://elevenlabs.io/app/settings/api-keys"}
	qwenProvider = speechProvider{name: "阿里云百炼", key: "aliyun-qwen", endpoint: openaispeech.QwenBaseURL,
		model: openaispeech.QwenDefaultModel, protocol: openaispeech.ProtocolQwen,
		websiteURL: "https://bailian.console.aliyun.com/", apiKeyURL: "https://bailian.console.aliyun.com/?tab=model#/api-key"}
	qwenLiveProvider = speechProvider{name: "百炼 Qwen 流式识别", key: "aliyun-qwen-live", endpoint: qwenlive.DefaultEndpoint,
		model: qwenlive.DefaultModel, protocol: openaispeech.ProtocolQwenLive,
		websiteURL: qwenProvider.websiteURL, apiKeyURL: qwenProvider.apiKeyURL}
	qwenRealtimeProvider = speechProvider{name: "百炼 Qwen3 实时识别", key: "aliyun-qwen-realtime", endpoint: qwenlive.RealtimeEndpoint,
		model: qwenlive.RealtimeModel, protocol: openaispeech.ProtocolQwenRealtime,
		websiteURL: qwenProvider.websiteURL, apiKeyURL: qwenProvider.apiKeyURL}
	funASRProvider = speechProvider{name: "阿里云百炼 Fun-ASR", key: "aliyun-fun", endpoint: openaispeech.FunASRBaseURL,
		model: openaispeech.FunASRDefaultModel, protocol: openaispeech.ProtocolFunASR,
		websiteURL: "https://bailian.console.aliyun.com/", apiKeyURL: "https://bailian.console.aliyun.com/?tab=model#/api-key"}
	seedProvider = speechProvider{name: volcASRToolName, key: "seed", endpoint: volcasr.DefaultEndpoint,
		model: volcasr.DefaultResourceID, websiteURL: "https://www.volcengine.com/product/doubao-speech",
		apiKeyURL: "https://console.volcengine.com/speech/app"}
	customProvider  = speechProvider{name: "自定义 OpenAI 兼容", key: "custom"}
	speechProviders = [...]speechProvider{seedProvider, qwenProvider, qwenLiveProvider, qwenRealtimeProvider, funASRProvider, siliconProvider,
		elevenLabsProvider, deepgramProvider, openAIProvider, groqProvider, customProvider}
)

func (p speechProvider) qwenStream() bool { return p == qwenLiveProvider || p == qwenRealtimeProvider }
func (p speechProvider) dashScope() bool {
	return p == qwenProvider || p == funASRProvider || p.qwenStream()
}

func (p speechProvider) vendor() speechProvider {
	if p.dashScope() {
		return qwenProvider
	}
	return p
}

func (p speechProvider) vendorLabel() string {
	if p == seedProvider {
		return "火山引擎"
	}
	return p.vendor().name
}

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
	localID      string // Matching built-in model, when available on this Mac as well.
}

func (p speechProvider) models() []speechModelOption {
	switch p {
	case openAIProvider:
		return []speechModelOption{
			{label: "GPT-Transcribe", id: p.model},
			{label: "GPT-4o Transcribe（旧版）", id: "gpt-4o-transcribe", compactLabel: "GPT-4o Transcribe"},
			{label: "GPT-4o Mini Transcribe（旧版）", id: "gpt-4o-mini-transcribe", compactLabel: "4o Mini Transcribe"},
			{label: "Whisper（旧版）", id: "whisper-1", compactLabel: "Whisper"},
		}
	case groqProvider:
		return []speechModelOption{
			{label: "Whisper Large V3 Turbo", id: p.model, compactLabel: "Whisper V3 Turbo", localID: p.model},
			{label: "Whisper Large V3", id: "whisper-large-v3", localID: "whisper-large-v3"},
		}
	case siliconProvider:
		return []speechModelOption{
			{label: "SenseVoice Small", id: p.model, localID: "sherpa-sensevoice-small"},
			{label: "TeleSpeechASR", id: "TeleAI/TeleSpeechASR"},
		}
	case deepgramProvider:
		return []speechModelOption{{label: "Nova-3", id: p.model}, {label: "Nova-2", id: "nova-2"}}
	case elevenLabsProvider:
		return []speechModelOption{{label: "Scribe v2", id: p.model}}
	case qwenProvider:
		return []speechModelOption{{label: "Qwen3-ASR-Flash", id: p.model}}
	case qwenLiveProvider:
		return []speechModelOption{
			{label: "Qwen-Audio-4-ASR-Streaming", compactLabel: "Qwen 4 实时", id: p.model},
			{label: "Qwen-Audio-3.1-ASR-Flash-Streaming", compactLabel: "Qwen 3.1 实时", id: "qwen-audio-3.1-asr-flash-streaming"},
		}
	case qwenRealtimeProvider:
		return []speechModelOption{{label: "Qwen3-ASR-Flash-Realtime", compactLabel: "Qwen3 实时", id: p.model}}
	case funASRProvider:
		return []speechModelOption{{label: "Fun-ASR-Flash（2026-06-15）", id: p.model, compactLabel: "Fun-ASR-Flash"}}
	default:
		return nil
	}
}

func (p speechProvider) languages(model string) string {
	if p != customProvider && p != seedProvider {
		known := false
		for _, option := range p.models() {
			known = known || option.id == model
		}
		if !known {
			return "以自定义模型为准"
		}
	}
	switch p {
	case seedProvider:
		return "中文、英语"
	case qwenLiveProvider, qwenRealtimeProvider:
		return "多语，含中文和英语"
	case qwenProvider:
		return "多语，含普通话、粤语、英语"
	case funASRProvider:
		return "多语，含中文方言和英语"
	case siliconProvider:
		if model == "TeleAI/TeleSpeechASR" {
			return "中文及方言"
		}
		return "普通话、粤语、英语、日语、韩语"
	case deepgramProvider:
		if model == "nova-2" {
			return "多语，中文可单独指定"
		}
		return "多语，含普通话、粤语和英语"
	case elevenLabsProvider, openAIProvider, groqProvider:
		return "多语，含中文、英语"
	default:
		return "以接口和模型为准"
	}
}

const (
	dashScopeBeijing   = "中国（北京）"
	dashScopeSingapore = "新加坡"
	dashScopeVirginia  = "美国（弗吉尼亚）"
	dashScopeCustom    = "自定义"
)

func dashScopeRegion(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return dashScopeCustom
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "dashscope.aliyuncs.com", strings.HasSuffix(host, ".cn-beijing.maas.aliyuncs.com"):
		return dashScopeBeijing
	case host == "dashscope-intl.aliyuncs.com", strings.HasSuffix(host, ".ap-southeast-1.maas.aliyuncs.com"):
		return dashScopeSingapore
	case host == "dashscope-us.aliyuncs.com", strings.HasSuffix(host, ".us-east-1.maas.aliyuncs.com"):
		return dashScopeVirginia
	default:
		return dashScopeCustom
	}
}

func (p speechProvider) dashScopeEndpoint(region string) string {
	switch region {
	case dashScopeSingapore:
		return strings.Replace(p.endpoint, "dashscope.aliyuncs.com", "dashscope-intl.aliyuncs.com", 1)
	case dashScopeVirginia:
		if p == qwenProvider {
			return strings.Replace(p.endpoint, "dashscope.aliyuncs.com", "dashscope-us.aliyuncs.com", 1)
		}
	}
	return p.endpoint
}

func (p speechProvider) dashScopeSwitchEndpoint(previous string) string {
	region := dashScopeRegion(previous)
	if region == dashScopeCustom || (region == dashScopeVirginia && p != qwenProvider) {
		return p.endpoint
	}
	old, _ := url.Parse(previous)
	if old.Scheme != "https" && old.Scheme != "wss" {
		return p.dashScopeEndpoint(region)
	}
	next, _ := url.Parse(p.endpoint)
	next.Host = old.Host
	return next.String()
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
	current = current.vendor()
	settingsMenuAccessory(c, a, current.vendorLabel(), "选择供应商", disabled, indicator, func(menu *ui.Menu) {
		for _, provider := range speechProviders {
			if provider != provider.vendor() {
				continue
			}
			if provider == qwenProvider || provider == customProvider {
				menu.Separator()
			}
			if menu.Item(provider.vendorLabel()).Checked(provider == current).Chosen() && provider != current && !disabled {
				choose(provider)
				c.Invalidate()
			}
		}
	})
}
