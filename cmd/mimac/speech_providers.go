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
	name, toolID, endpoint, model string
	protocol                      openaispeech.Protocol
}

var (
	openAIProvider  = speechProvider{"OpenAI", openAISpeechToolID, openaispeech.DefaultBaseURL, openaispeech.DefaultModel, ""}
	groqProvider    = speechProvider{"Groq", openAISpeechToolID, "https://api.groq.com/openai/v1", "whisper-large-v3-turbo", ""}
	siliconProvider = speechProvider{"硅基流动 SenseVoice", openAISpeechToolID, "https://api.siliconflow.cn/v1",
		"FunAudioLLM/SenseVoiceSmall", ""}
	deepgramProvider = speechProvider{"Deepgram", openAISpeechToolID, openaispeech.DeepgramBaseURL,
		openaispeech.DeepgramDefaultModel, openaispeech.ProtocolDeepgram}
	seedProvider    = speechProvider{volcASRToolName, volcASRToolID, volcasr.DefaultEndpoint, volcasr.DefaultResourceID, ""}
	customProvider  = speechProvider{name: "自定义 OpenAI 兼容", toolID: openAISpeechToolID}
	speechProviders = [...]speechProvider{openAIProvider, groqProvider, siliconProvider, deepgramProvider, seedProvider, customProvider}
)

func batchSpeechProvider(cfg openaispeech.Config) speechProvider {
	if cfg.Protocol == openaispeech.ProtocolDeepgram {
		return deepgramProvider
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	for _, provider := range speechProviders {
		if provider.toolID == openAISpeechToolID && provider.protocol == cfg.Protocol &&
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

func (s *shell) speechProviderMenu(c *ui.Context, a appearance, current speechProvider, busy bool) {
	ui.Row(c).FillWidth().MinWidth(0).Gap(spaceSM).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "供应商").FontSize(a.fonts.body)
		appMenuButton(c, a, current.name, busy, nil, func(menu *ui.Menu) {
			for _, provider := range speechProviders {
				if menu.Item(provider.name).Checked(provider == current).Chosen() && provider != current && !busy {
					s.chooseSpeechProvider(provider)
					c.Invalidate()
				}
			}
		}).Label("选择供应商").Grow(1).MinWidth(0)
	})
}

func (s *shell) chooseSpeechProvider(provider speechProvider) {
	var selected *voiceTool
	for _, tool := range s.tools {
		if tool.id == provider.toolID {
			selected = tool
			break
		}
	}
	if selected == nil || s.speechConfigurationBusy() {
		return
	}
	if provider.toolID == volcASRToolID {
		if !selected.active && s.setVoiceToolEnabled(selected, true) != nil {
			return
		}
		if s.selectVoiceTool(selected) == nil {
			s.clearOpenAISpeechDraft()
		}
		return
	}

	var saved openaispeech.Config
	if s.openAISpeechDraft != nil {
		saved = s.openAISpeechDraft.saved
	} else {
		var err error
		saved, err = currentOpenAISpeechConfig()
		if err != nil {
			s.toolError = "无法读取供应商设置"
			return
		}
	}
	cfg := provider.batchConfig(saved)
	switchTool := s.currentVoiceTool != selected.id
	if switchTool && cfg == saved {
		if !selected.active && s.setVoiceToolEnabled(selected, true) != nil {
			return
		}
		_ = s.selectVoiceTool(selected)
		return
	}
	// Keep the current recognizer until the chosen destination is saved.
	s.openAISpeechDraft = &openAISpeechSettingsDraft{saved: saved, config: cfg, selectOnSave: switchTool}
}
