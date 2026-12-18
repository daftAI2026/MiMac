package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/devices"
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
		{elevenLabsProvider, "elevenlabs.svg"},
		{deepgramProvider, "deepgram.svg"},
		{customProvider, ""},
	} {
		if got := cloudProviderArtworkAsset(test.provider); got != test.want {
			t.Errorf("%s artwork = %q, want %q", test.provider.name, got, test.want)
		}
	}
}

func TestProviderArtworkKeepsBrandColorsInPluginCard(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.compactPluginCard(c, a, "火山引擎", "未配置", "火山引擎", "配置火山引擎", "cloud/seed",
			"volcengine-color.svg", "waveform", false, false, false, false, false, nil,
			func() {}, func() {}, func() {})
	}, int(modalWidth), int(pluginCardHeight+settingsRowHeight))

	// The frame is immutable during the scan. Image converts the entire
	// backing surface to RGBA, so take just one snapshot.
	frame := view.Image()
	coloredPixels := 0
	for y := 0; y < frame.Bounds().Dy(); y++ {
		for x := 0; x < frame.Bounds().Dx(); x++ {
			pixel := frame.RGBAAt(x, y)
			if pixel.A > 128 && channelSpread(pixel.R, pixel.G, pixel.B) > 32 {
				coloredPixels++
			}
		}
	}
	if coloredPixels == 0 {
		t.Fatal("colored provider card rendered no chromatic pixels")
	}
}

func channelSpread(red, green, blue uint8) uint8 {
	low := min(red, green, blue)
	high := max(red, green, blue)
	return high - low
}

func TestSettingsModalHeadersReusePluginBrandArtwork(t *testing.T) {
	a := appAppearance(false, 0)
	tool := &voiceTool{id: "fixture-external", name: "语音输入法示例", systemArtwork: "app"}
	device := devicePlugin{Profile: devices.Profile{ID: "xiaomi-pro2", Name: "小米蓝牙遥控器 2 Pro"}, BrandArtwork: "xiaomi-color.svg"}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}, deviceProfiles: []devicePlugin{device},
		selectedProfile: device.Profile.ID, deviceConnectionModalProfileID: device.Profile.ID}
	for _, test := range []struct {
		id, artwork, fallback, title, websiteURL string
		monochrome                               bool
	}{
		{"cloud/" + seedProvider.key, "volcengine-color.svg", "waveform", "火山引擎", seedProvider.websiteURL, false},
		{"cloud/" + qwenProvider.key, "bailian-color.svg", "waveform", "阿里云百炼", qwenProvider.websiteURL, false},
		{"cloud/" + openAIProvider.key, "openai.svg", "waveform", "OpenAI", openAIProvider.websiteURL, true},
		{"cloud/" + groqProvider.key, "groq.svg", "waveform", "Groq", groqProvider.websiteURL, true},
		{"cloud/" + elevenLabsProvider.key, "elevenlabs.svg", "waveform", "ElevenLabs", elevenLabsProvider.websiteURL, true},
		{"cloud/" + deepgramProvider.key, "deepgram.svg", "waveform", "Deepgram", deepgramProvider.websiteURL, true},
		{"offline/qwen3-asr-0-6b", "qwen-color.svg", "waveform", "Qwen3-ASR 0.6B", "", false},
		{"offline/whisper-tiny", "openai.svg", "waveform", "Whisper tiny", "", true},
		{"apple-speech", "", "apple.logo", "Apple 语音识别", "", false},
		{deviceConnectionModalID, "xiaomi-color.svg", "waveform", "设备连接指引", "", false},
		{"tool/fixture-external", "", "", "语音输入法示例 详情", "", false},
	} {
		var got settingsModalView
		view := ui.NewTester(func(c *ui.Context) { got = s.settingsModalContent(c, a, test.id) }, 240, 120)
		view.Frame()
		if got.artwork != test.artwork || got.fallback != test.fallback || got.monochrome != test.monochrome {
			t.Errorf("modal %q artwork = asset %q fallback %q monochrome %t; want %q, %q, %t", test.id, got.artwork, got.fallback, got.monochrome, test.artwork, test.fallback, test.monochrome)
		}
		if got.title != test.title || got.websiteURL != test.websiteURL {
			t.Errorf("modal %q title/website = %q / %q; want %q / %q", test.id, got.title, got.websiteURL, test.title, test.websiteURL)
		}
		if test.id == "tool/fixture-external" && got.tool != tool {
			t.Errorf("external modal used tool %p, want shared catalog tool %p", got.tool, tool)
		}
	}
}

func TestProviderModalHeaderExposesNeutralWebsiteLink(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) {
		s.settingsModal(c, a, settingsModalView{title: "OpenAI", websiteURL: openAIProvider.websiteURL, body: func() {}}, func() {})
	}, int(modalWidth), int(pluginCardHeight*4))
	link, ok := view.AccessByRole(ui.RoleLink, "官网")
	if !ok || link.Offscreen || !view.HasText("官网") {
		t.Fatalf("provider modal header has no visible official website link: %+v", link)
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
