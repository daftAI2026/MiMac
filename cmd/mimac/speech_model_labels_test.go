// [INPUT] Explicit provider/model selections and local catalog identities.
// [OUTPUT] Regression coverage for surface names and custom-ID disclosure.
// [POS] Pure host naming tests. No configuration, store or network access.
package main

import (
	"strings"
	"testing"
)

func TestSpeechModelLabelsForPresets(t *testing.T) {
	for _, tc := range []struct {
		provider                  speechProvider
		id, vendor, full, compact string
		localID                   string
	}{
		{seedProvider, "volc.seedasr.sauc.duration", "火山引擎", "豆包流式语音识别模型 2.0", "豆包流式 2.0", ""},
		{seedProvider, "volc.seedasr.sauc.concurrent", "火山引擎", "豆包流式语音识别模型 2.0", "豆包流式 2.0", ""},
		{seedProvider, "volc.bigasr.sauc.duration", "火山引擎", "豆包流式语音识别模型 1.0", "豆包流式 1.0", ""},
		{seedProvider, "volc.bigasr.sauc.concurrent", "火山引擎", "豆包流式语音识别模型 1.0", "豆包流式 1.0", ""},
		{qwenProvider, "qwen3-asr-flash", "阿里云百炼", "Qwen3-ASR-Flash", "Qwen3-ASR-Flash", ""},
		{funASRProvider, "fun-asr-flash-2026-06-15", "阿里云百炼", "Fun-ASR-Flash（2026-06-15）", "Fun-ASR-Flash", ""},
		{siliconProvider, "FunAudioLLM/SenseVoiceSmall", "硅基流动", "SenseVoice Small", "SenseVoice Small 硅基流动", "sherpa-sensevoice-small"},
		{siliconProvider, "TeleAI/TeleSpeechASR", "硅基流动", "TeleSpeechASR", "TeleSpeechASR", ""},
		{elevenLabsProvider, "scribe_v2", "ElevenLabs", "Scribe v2", "Scribe v2", ""},
		{deepgramProvider, "nova-3", "Deepgram", "Nova-3", "Nova-3", ""},
		{deepgramProvider, "nova-2", "Deepgram", "Nova-2", "Nova-2", ""},
		{openAIProvider, "gpt-transcribe", "OpenAI", "GPT-Transcribe", "GPT-Transcribe", ""},
		{openAIProvider, "gpt-4o-transcribe", "OpenAI", "GPT-4o Transcribe", "GPT-4o Transcribe", ""},
		{openAIProvider, "gpt-4o-mini-transcribe", "OpenAI", "GPT-4o Mini Transcribe", "4o Mini Transcribe", ""},
		{openAIProvider, "whisper-1", "OpenAI", "Whisper", "Whisper", ""},
		{groqProvider, "whisper-large-v3-turbo", "Groq", "Whisper Large V3 Turbo", "Whisper V3 Turbo Groq", "whisper-large-v3-turbo"},
		{groqProvider, "whisper-large-v3", "Groq", "Whisper Large V3", "Whisper Large V3 Groq", "whisper-large-v3"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			sel := cloudSpeechSelection{provider: tc.provider}
			if tc.provider == seedProvider {
				sel.seed.ResourceID = tc.id
			} else {
				sel.batch.Model = tc.id
			}
			want := speechModelLabels{full: tc.full, compact: tc.compact, sourced: tc.full + " " + tc.vendor, summary: tc.full}
			if tc.localID != "" {
				want.summary = want.sourced
				if got := localSpeechModelLabel(tc.localID, "original"); got != tc.full+" 本机" {
					t.Errorf("local model %s = %q", tc.localID, got)
				}
			}
			if got := sel.modelLabels(); got != want {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestSpeechModelLabelsForCustomSelections(t *testing.T) {
	for _, tc := range []struct {
		provider          speechProvider
		id, full, compact string
	}{
		{seedProvider, "demo.speech.resource", "火山引擎 自定义资源", "自定义资源"},
		{seedProvider, "volc.bigasr.sauc.unlisted", "火山引擎 自定义资源", "自定义资源"},
		{qwenProvider, "qwen3-asr-flash-test", "阿里云百炼 自定义模型", "自定义模型"},
		{siliconProvider, "whisper-large-v3", "硅基流动 自定义模型", "自定义模型"},
		{groqProvider, "", "Groq 自定义模型", "自定义模型"},
		{customProvider, "voice-lab", "voice-lab", "voice-lab"},
		{customProvider, "gpt-transcribe", "gpt-transcribe", "gpt-transcribe"},
		{customProvider, "听写_v2.1", "听写_v2.1", "听写_v2.1"},
	} {
		sel := cloudSpeechSelection{provider: tc.provider}
		sel.batch.Model, sel.seed.ResourceID = tc.id, tc.id
		want := speechModelLabels{full: tc.full, compact: tc.compact, sourced: tc.full, summary: tc.full}
		if got := sel.modelLabels(); got != want {
			t.Errorf("%s/%q: got %+v, want %+v", tc.provider.key, tc.id, got, want)
		}
	}
	if got := (cloudSpeechSelection{}).modelLabels(); got != (speechModelLabels{}) {
		t.Errorf("empty selection produced %+v", got)
	}
}

func TestHistoryModelNameRecognizesLegacyVendorLabels(t *testing.T) {
	for _, tc := range []struct{ stored, want string }{
		{"豆包流式语音识别模型 2.0 · 火山引擎", "豆包流式 2.0"},
		{"火山引擎 · 豆包流式语音识别模型 2.0", "豆包流式 2.0"},
		{"Qwen3-ASR-Flash 阿里云百炼", "Qwen3-ASR-Flash"},
		{"阿里云百炼 · Qwen3-ASR-Flash", "Qwen3-ASR-Flash"},
		{"硅基流动 · 自定义模型", "自定义模型"},
		{"自定义 · voice-lab", "voice-lab"},
	} {
		if got := historyModelName(tc.stored); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.stored, got, tc.want)
		}
	}
}

func TestSpeechModelLabelsRejectSensitiveCustomIDs(t *testing.T) {
	sel := cloudSpeechSelection{provider: customProvider}
	sel.batch.BaseURL, sel.batch.APIKey = "https://example.invalid", "private-value"
	anonymous := sel.modelLabels()
	if anonymous != (speechModelLabels{full: "自定义模型", compact: "自定义模型", sourced: "自定义模型", summary: "自定义模型"}) {
		t.Fatalf("unexpected empty model labels: %+v", anonymous)
	}
	for _, id := range []string{
		sel.batch.APIKey, sel.batch.BaseURL, "127.0.0.1", "voice-credential",
		"https://a.test/key", "example.test", "user:pass@host", "voice?key=1", "x\ry", "x\ny", "x\ty", "x\u202ey",
		"sk-example", "GSK_abc", "aPi_Key_abcd", "Bearer abc", "token-abc", "my-secret-key",
		strings.Repeat("x", 256), strings.Repeat("声", 25),
	} {
		sel.batch.Model = id
		if got := sel.modelLabels(); got != anonymous {
			t.Errorf("unsafe input produced a different label for %q", id)
		}
	}
}

func TestLocalSpeechModelLabelPreservesOtherCatalogNames(t *testing.T) {
	for _, id := range []string{"", "qwen3-asr-0-6b", "whisper-medium", "whisper-large-v3-unlisted"} {
		if got := localSpeechModelLabel(id, "catalog name"); got != "catalog name" {
			t.Errorf("local model %q renamed to %q", id, got)
		}
	}
}
