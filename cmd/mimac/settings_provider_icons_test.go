package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

func TestCloudProviderArtworkUsesBrandMarksWhereAvailable(t *testing.T) {
	for _, test := range []struct {
		provider speechProvider
		want     string
	}{
		{seedProvider, "volcengine-color.svg"},
		{qwenProvider, "bailian-color.svg"},
		{funASRProvider, "bailian-color.svg"},
		{siliconProvider, "siliconcloud-color.svg"},
		{openAIProvider, "openai.svg"},
		{groqProvider, "groq.svg"},
		{elevenLabsProvider, ""},
		{deepgramProvider, ""},
		{customProvider, ""},
	} {
		if got := cloudProviderArtworkAsset(test.provider); got != test.want {
			t.Errorf("%s artwork = %q, want %q", test.provider.name, got, test.want)
		}
	}
}

func TestSettingsModalHeadersReusePluginBrandArtwork(t *testing.T) {
	a := appAppearance(false, 0)
	tool := &voiceTool{id: "fixture-external", name: "外部工具示例", systemArtwork: "app"}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}}
	for _, test := range []struct {
		id, artwork, fallback string
		monochrome            bool
	}{
		{"cloud/" + seedProvider.key, "volcengine-color.svg", "waveform", false},
		{"cloud/" + qwenProvider.key, "bailian-color.svg", "waveform", false},
		{"cloud/" + openAIProvider.key, "openai.svg", "waveform", true},
		{"cloud/" + groqProvider.key, "groq.svg", "waveform", true},
		{"offline/qwen3-asr-0-6b", "qwen-color.svg", "waveform", false},
		{"offline/whisper-tiny", "openai.svg", "waveform", true},
		{"apple-speech", "", "apple.logo", false},
		{deviceConnectionModalID, "", deviceIconSymbol, false},
		{"tool/fixture-external", "", "", false},
	} {
		var got settingsModalView
		view := ui.NewTester(func(c *ui.Context) { got = s.settingsModalContent(c, a, test.id) }, 240, 120)
		view.Frame()
		if got.artwork != test.artwork || got.fallback != test.fallback || got.monochrome != test.monochrome {
			t.Errorf("modal %q artwork = asset %q fallback %q monochrome %t; want %q, %q, %t", test.id, got.artwork, got.fallback, got.monochrome, test.artwork, test.fallback, test.monochrome)
		}
		if test.id == "tool/fixture-external" && got.tool != tool {
			t.Errorf("external modal used tool %p, want shared catalog tool %p", got.tool, tool)
		}
	}
}

func TestLocalASRArtworkUsesModelFamilyBrandMarks(t *testing.T) {
	for _, test := range []struct {
		id, name, family, want string
	}{
		{"qwen3-asr-0-6b", "Qwen3-ASR 0.6B", localasr.FamilyQwen, "qwen-color.svg"},
		{"whisper-tiny", "Whisper tiny", localasr.FamilyWhisper, "openai.svg"},
		{"sherpa-parakeet-tdt-v3", "Parakeet TDT 0.6B v3", localasr.FamilyParakeet, "nvidia-color.svg"},
		{"sherpa-sensevoice-small", "SenseVoiceSmall", localasr.FamilyOther, "alibabacloud-color.svg"},
		{"sherpa-paraformer-zh", "Paraformer 中文", localasr.FamilyOther, "alibabacloud-color.svg"},
		{"sherpa-firered-asr2-ctc", "FireRedASR2 CTC", localasr.FamilyOther, ""},
		{"imported-model", "导入模型", "", ""},
	} {
		model := voicetools.ModelChoice{ID: test.id, Name: test.name, Imported: test.id == "imported-model"}
		if got := localASRModelArtworkAsset(model); got != test.want {
			t.Errorf("%s artwork = %q, want %q", test.name, got, test.want)
		}
	}
}
