// [INPUT] Headless MyGo mappings and voice target fixtures.
// [OUTPUT] Coverage for concrete cloud/model choices and shared selection behavior.
// [POS] Mapping voice picker tests. Update CLAUDE.md with this contract.
package main

import (
	"bytes"
	"image"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/doubao"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/voicetools"
)

const mappingVoiceSelectionTestWidth = 220
const mappingVoiceSelectionTestHeight = 40

func voicePickerTestSettingsPath(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, dir)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	return filepath.Join(dir, cloudSpeechSettingsFilename)
}

func configureMappingBatchChoices(t *testing.T, s *shell, providers ...speechProvider) {
	t.Helper()
	path := voicePickerTestSettingsPath(t)
	settings := cloudSpeechSettings{Provider: providers[0].key, Batch: make(map[string]openaispeech.Config)}
	s.cloudProviderLabels = make(map[string]speechModelLabels)
	for _, p := range providers {
		cfg := openaispeech.Config{BaseURL: p.endpoint, Protocol: p.protocol, Model: p.model}
		settings.Batch[p.key] = cfg
		s.cloudProviderLabels[p.key] = (cloudSpeechSelection{provider: p, batch: cfg}).modelLabels()
	}
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	s.cloudProviderStatusesLoaded = true
	s.cloudSpeechConfiguredChoices = providers
}

func mappingVoiceSelectionTester(s *shell, active []*voiceTool) *ui.Tester {
	a := appAppearance(false, 0)
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", dark: false, size: accessoryIconSize}: nil}
	return ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Fill().AlignItems(ui.Center).Children(func() {
			s.mappingVoiceSelection(c, a, s.mappingVoiceChoices(active), mappingVoiceSelectionTestWidth, mappingVoiceSelectionTestHeight)
		})
	}, 320, 64)
}

func TestMappingVoiceSelectionOneAndSeveralEnabledUseSameNativeMenuButton(t *testing.T) {
	selected := &voiceTool{id: "voice-selected", name: "Selected Voice", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	other := &voiceTool{id: "voice-other", name: "Other Voice", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	one := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{selected}, currentVoiceTool: selected.id}}
	many := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{selected, other}, currentVoiceTool: selected.id}}
	oneView := mappingVoiceSelectionTester(one, one.tools)
	manyView := mappingVoiceSelectionTester(many, many.tools)

	oneRect, found := oneView.Find("选择语音工具")
	if !found {
		t.Fatal("one enabled tool did not render the native menu button")
	}
	manyRect, found := manyView.Find("选择语音工具")
	if !found {
		t.Fatal("multiple enabled tools did not render the native menu button")
	}
	if oneRect != manyRect || oneRect.W != mappingVoiceSelectionTestWidth || oneRect.H != mappingVoiceSelectionTestHeight {
		t.Fatalf("single and multiple menu button bounds differ: one=%+v many=%+v", oneRect, manyRect)
	}
	if !bytes.Equal(oneView.Image().Pix, manyView.Image().Pix) {
		t.Fatal("single and multiple tool selections changed the native menu button rendering")
	}

	for _, test := range []struct {
		view  *ui.Tester
		items []string
	}{
		{oneView, []string{"Selected Voice"}},
		{manyView, []string{"Selected Voice", "Other Voice"}},
	} {
		if err := test.view.Click("选择语音工具"); err != nil {
			t.Fatal(err)
		}
		if got := test.view.Menu(); !reflect.DeepEqual(got, test.items) {
			t.Fatalf("native voice menu items = %v, want %v", got, test.items)
		}
		if err := test.view.ChooseMenuItem(test.items[0]); err != nil {
			t.Fatal(err)
		}
	}
	if one.currentVoiceTool != selected.id || many.currentVoiceTool != selected.id {
		t.Fatal("choosing the checked current tool unexpectedly changed selection")
	}
}

func TestMappingVoiceSelectionNativeMenuChoosesWhenNothingIsSelected(t *testing.T) {
	first := &voiceTool{id: "voice-first", name: "First Voice", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	second := &voiceTool{id: "voice-second", name: "Second Voice", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	path := filepath.Join(t.TempDir(), "tools.json")
	s := &shell{voiceToolsState: voiceToolsState{
		tools: []*voiceTool{first, second}, toolPreferencesPath: path,
		toolPreferences: toolPreferences{Version: 1, Enabled: []string{first.id, second.id}},
	}}
	view := mappingVoiceSelectionTester(s, s.tools)
	if _, found := view.Find("选择语音工具"); !found {
		t.Fatal("active tools with no current selection did not render the native menu button")
	}
	if err := view.Click("选择语音工具"); err != nil {
		t.Fatal(err)
	}
	if got, want := view.Menu(), []string{first.name, second.name}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unselected menu items = %v, want %v", got, want)
	}
	if err := view.ChooseMenuItem(second.name); err != nil {
		t.Fatal(err)
	}
	if s.currentVoiceTool != second.id {
		t.Fatalf("menu choice selected %q, want %q", s.currentVoiceTool, second.id)
	}
	if saved, err := readToolPreferences(path); err != nil || saved.Current != second.id {
		t.Fatalf("menu choice was not persisted once: %+v, %v", saved, err)
	}
}

func TestMappingVoiceSelectionSoleInputSourceToolCanBeReselectedFromMenu(t *testing.T) {
	tool := testInputSourceTool("voice-input")
	selectChecks := 0
	required := tool.requiredInputSource
	tool.requiredInputSource = func(actionID string) (string, bool) {
		selectChecks++
		return required(actionID)
	}
	s := &shell{isolatedDevelopment: true, voiceToolsState: voiceToolsState{
		tools: []*voiceTool{tool}, currentVoiceTool: tool.id,
	}}
	view := mappingVoiceSelectionTester(s, s.tools)
	if err := view.Click("选择语音工具"); err != nil {
		t.Fatal(err)
	}
	if err := view.ChooseMenuItem(tool.name); err != nil {
		t.Fatal(err)
	}
	if selectChecks == 0 {
		t.Fatal("choosing the current sole tool did not take the explicit reselection path")
	}
	if s.currentVoiceTool != tool.id {
		t.Fatalf("reselection changed current tool to %q", s.currentVoiceTool)
	}
}

func TestMappingVoiceSelectionZeroEnabledKeepsToolPageEntry(t *testing.T) {
	inactive := &voiceTool{id: "voice-disabled", name: "Disabled Voice"}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{inactive}}}
	view := mappingVoiceSelectionTester(s, nil)
	entry, found := view.Find("选择语音工具")
	if !found {
		t.Fatal("zero enabled tools lost the existing choose-tool page entry")
	}
	if entry.W != mappingVoiceSelectionTestWidth || entry.H != mappingVoiceSelectionTestHeight {
		t.Fatalf("zero-tool page entry bounds = %+v", entry)
	}
	if got := view.Menu(); len(got) != 0 {
		t.Fatalf("zero enabled tools rendered a menu: %v", got)
	}
	if s.currentVoiceTool != "" || s.page != "" {
		t.Fatalf("rendering zero-tool entry caused selection or navigation side effects: current=%q page=%q", s.currentVoiceTool, s.page)
	}
	if inactive.active {
		t.Fatalf("rendering zero-tool entry activated a tool: %+v", inactive)
	}
}

func TestMappingVoiceChoicesExposeConcreteConfiguredCloudAndReadyLocalModels(t *testing.T) {
	cloud := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	local := &voiceTool{id: localASRToolID, name: "本机离线语音识别", active: true, snapshot: voicetools.Snapshot{
		State: voicetools.Ready, ModelID: "qwen3-asr-0-6b",
		Models: []voicetools.ModelChoice{
			{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B", Ready: true},
			{ID: "whisper-medium", Name: "Whisper medium", Installed: true},
		},
	}}
	apple := &voiceTool{id: appleSpeechToolID, name: "Apple 语音识别", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	input := &voiceTool{id: "voice-input", name: "输入法识别", kind: voiceInputMethod, active: true,
		fallbackIconPNG: doubao.IconPNG, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	unready := &voiceTool{id: "voice-unready", name: "尚未就绪", active: true, snapshot: voicetools.Snapshot{State: voicetools.ConfigMissing}}
	s := &shell{
		voiceToolsState: voiceToolsState{
			tools: []*voiceTool{cloud, local, apple, input, unready}, currentVoiceTool: local.id,
		},
	}
	configureMappingBatchChoices(t, s, qwenProvider, funASRProvider)

	choices := s.mappingVoiceChoices(s.tools)
	labels := make([]string, 0, len(choices))
	for _, choice := range choices {
		labels = append(labels, choice.label)
	}
	want := []string{
		"Qwen3-ASR-Flash · 阿里云百炼", "Fun-ASR-Flash（2026-06-15） · 阿里云百炼", "Qwen3-ASR 0.6B", "Apple 语音识别", "输入法识别",
	}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("mapping choices = %q, want %q", labels, want)
	}
	if choices[0].provider != qwenProvider || choices[1].provider != funASRProvider {
		t.Fatal("choices sharing the same vendor lost their provider identities")
	}
	for _, index := range []int{0, 1, 2, 4} {
		choice := choices[index]
		icon := s.mappingVoiceMenuIcon(choice).PlatformMenuIcon()
		if icon == nil || len(icon.PNG) == 0 || icon.Template {
			t.Errorf("%q has no full-color menu mark", choice.label)
		}
	}
	if s.mappingVoiceMenuIcon(choices[0]) != s.mappingVoiceMenuIcon(choices[1]) {
		t.Error("the two Bailian presets did not reuse their shared provider mark")
	}
	if got := s.voiceSelectionLabel(); got != "Qwen3-ASR 0.6B" {
		t.Fatalf("selected local model label = %q", got)
	}
	view := mappingVoiceSelectionTester(s, s.tools)
	if err := view.Click("选择语音工具"); err != nil {
		t.Fatal(err)
	}
	if got := view.Menu(); !reflect.DeepEqual(got, want) {
		t.Fatalf("native mapping menu = %q, want %q", got, want)
	}
}

func TestMappingVoiceSelectionTracksSavedModelAndSource(t *testing.T) {
	path := voicePickerTestSettingsPath(t)
	cloud := &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	local := &voiceTool{id: localASRToolID, active: true, snapshot: voicetools.Snapshot{
		State: voicetools.Ready, ModelID: "sherpa-sensevoice-small",
		Models: []voicetools.ModelChoice{{ID: "sherpa-sensevoice-small", Name: "SenseVoiceSmall", Ready: true}},
	}}
	ime := &voiceTool{id: "voice-doubao", name: "豆包输入法", kind: voiceInputMethod, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{cloud, local, ime}, currentVoiceTool: cloud.id}}
	view := mappingVoiceSelectionTester(s, s.tools)
	for _, test := range []struct{ model, button, menu string }{
		{"FunAudioLLM/SenseVoiceSmall", "SenseVoice Small · 硅基流动", "SenseVoice Small · 硅基流动"},
		{"TeleAI/TeleSpeechASR", "TeleSpeechASR", "TeleSpeechASR · 硅基流动"},
	} {
		cfg := siliconProvider.batchConfig(openaispeech.Config{})
		cfg.Model = test.model
		settings := cloudSpeechSettings{Provider: siliconProvider.key, Batch: map[string]openaispeech.Config{siliconProvider.key: cfg}}
		if err := settings.save(path); err != nil {
			t.Fatal(err)
		}
		cloud.sequence++
		view.Frame()
		if _, ok := view.Find(test.button); !ok {
			t.Fatalf("selected %s: want %q, got %v", test.model, test.button, view.Texts())
		}
		if err := view.Click("选择语音工具"); err != nil {
			t.Fatal(err)
		}
		want := []string{test.menu, "SenseVoice Small · 本机", ime.name}
		if got := view.Menu(); !reflect.DeepEqual(got, want) {
			t.Fatalf("native menu = %q, want %q", got, want)
		}
		if err := view.ChooseMenuItem(test.menu); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMappingVoiceColumnFitsCompactChoicesAtAllTextSizes(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		t.Fatal(err)
	}
	cloud := &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	ime := &voiceTool{id: "voice-doubao", name: "豆包输入法", kind: voiceInputMethod, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{cloud, ime}}}
	s.deviceProfiles = []devicePlugin{{Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID}}
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{
		{name: "chevron.up.chevron.down", size: accessoryIconSize}: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 12, 12))),
		{name: "ellipsis", size: accessoryIconSize}:                nil,
	}
	configureMappingBatchChoices(t, s, funASRProvider, qwenProvider, groqProvider, siliconProvider)
	near := func(x, y float32) bool { return math.Abs(float64(x-y)) < 0.01 }
	for _, size := range []int{-1, 0, 1} {
		a := appAppearance(false, size)
		var want float32
		view := ui.NewTester(func(c *ui.Context) {
			c.SetTheme(&a.theme)
			want = appMenuButtonWidth(c, a, "SenseVoice Small · 硅基流动")
			settingsContentInsets(ui.Box(c).Fill()).Children(func() { s.mappingSettings(c, a) })
		}, windowMinWidth-int(sidebarWidth), windowMinHeight)
		for _, test := range []struct{ id, label string }{{cloud.id, "Fun-ASR-Flash"}, {ime.id, ime.name}} {
			s.currentVoiceTool = test.id
			view.Frame()
			if _, ok := view.Find(test.label); !ok {
				t.Fatalf("size %d: missing button text %q: %v", size, test.label, view.Texts())
			}
			button, found := view.Find("选择语音工具")
			field, fieldFound := view.Find("确认的快捷键")
			header, headerFound := view.Find("自定义")
			if !found || !fieldFound || !headerFound || !near(button.W, want) || !near(field.W, want) ||
				!near(header.W, want+spaceSM+mappingMenuWidth) || !near(field.X, button.X) || !near(header.X, button.X) {
				t.Fatalf("size %d, %s: want aligned fields of width %v, got button=%+v field=%+v header=%+v", size, test.label, want, button, field, header)
			}
			last, ok := view.Find("选择TV")
			if !ok || !near(last.H, button.H) || last.Y+last.H > windowMinHeight-settingsPaneInset {
				t.Fatalf("size %d, %s: model name pushed last mapping row out of view: %+v", size, test.label, last)
			}
		}
		original := ime.name
		ime.name = strings.Repeat("我的语音模型", 8)
		view.Frame()
		preview, hasPreview := view.Find("遥控器预览")
		button, hasButton := view.Find("选择语音工具")
		field, hasField := view.Find("确认的快捷键")
		last, hasLast := view.Find("选择TV")
		if !hasPreview || !hasButton || !hasField || !hasLast || preview.W < modelMaxWidth || !near(button.W, field.W) ||
			!near(button.X, field.X) || !near(last.H, button.H) || last.Y+last.H > windowMinHeight-settingsPaneInset {
			t.Fatalf("size %d: long name displaced controls, preview=%+v button=%+v field=%+v last=%+v", size, preview, button, field, last)
		}
		ime.name = original
	}
}

func TestMappingVoiceChoicesSortReadyLocalModelsByCaseInsensitiveName(t *testing.T) {
	local := &voiceTool{id: localASRToolID, name: "本机离线语音识别", active: true, snapshot: voicetools.Snapshot{
		State: voicetools.Ready,
		Models: []voicetools.ModelChoice{
			{ID: "qwen3-asr-0-6b", Name: "qwen3-ASR 0.6B", Ready: true},
			{ID: "sherpa-parakeet-tdt-v3", Name: "Parakeet TDT 0.6B v3", Ready: true},
			{ID: "sherpa-firered-asr2-ctc", Name: "FireRedASR2 CTC", Ready: true},
			{ID: "qwen3-asr-1-7b", Name: "Qwen3-ASR 1.7B", Ready: true},
			{ID: "sherpa-sensevoice-small", Name: "SenseVoiceSmall", Ready: true},
			{ID: "whisper-tiny", Name: "whisper tiny", Ready: true},
			{ID: "whisper-medium", Name: "Whisper medium", Ready: true},
			{ID: "sherpa-paraformer-zh", Name: "paraformer 中文", Ready: true},
			{ID: "not-ready", Name: "Aardvark not ready"},
		},
	}}
	apple := &voiceTool{id: appleSpeechToolID, name: "Apple 语音识别", kind: voiceRecognition, active: true,
		snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{local, apple}}}

	choices := s.mappingVoiceChoices(s.tools)
	got := make([]string, len(choices))
	for i, choice := range choices {
		got[i] = choice.label
	}
	want := []string{
		"FireRedASR2 CTC", "paraformer 中文", "Parakeet TDT 0.6B v3", "qwen3-ASR 0.6B",
		"Qwen3-ASR 1.7B", "SenseVoice Small · 本机", "Whisper medium", "whisper tiny", "Apple 语音识别",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mapping voice choices = %q, want %q", got, want)
	}

	view := mappingVoiceSelectionTester(s, s.tools)
	if err := view.Click("选择语音工具"); err != nil {
		t.Fatal(err)
	}
	if got := view.Menu(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Key Mapping voice menu = %q, want %q", got, want)
	}
}

func TestMappingVoicePickerKeepsReadyLocalRecognizerLabelDuringRouteRetirement(t *testing.T) {
	local := &voiceTool{id: localASRToolID, name: "本机离线语音识别", active: true, snapshot: voicetools.Snapshot{
		State: voicetools.Ready, ModelID: "fixture-model", Source: "Imported recognizer display name",
		Models: []voicetools.ModelChoice{{ID: "fixture-model", Name: "Catalog model name", Ready: true}},
	}}
	s := &shell{voiceToolsState: voiceToolsState{
		tools: []*voiceTool{local}, currentVoiceTool: local.id,
	}}
	s.liveAudio.retiring = true
	view := mappingVoiceSelectionTester(s, s.tools)
	if got := s.voiceSelectionLabel(); got != "Imported recognizer display name" || !view.HasText(got) {
		t.Fatalf("route retirement hid the concrete selected target: label=%q, texts=%v", got, view.Texts())
	}
}
