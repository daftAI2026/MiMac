package main

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/vocabulary"
	"mimac.local/mimac/internal/voicetools"
)

func TestSharedPersonalHotwordsEditor(t *testing.T) {
	s, a := vocabularySettingsTestShell("qwen3-asr-0-6b")
	s.vocabulary = p0Vocabulary(t, false)
	posts := installVocabularyTestDispatcher(s)
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 620, 720)
	if view.HasText("个人热词") {
		t.Fatal("shared vocabulary leaked back into the model sheet")
	}
	s.openSettingsModal(vocabularyModalID)
	waitVocabularyTestPost(t, posts)
	view.Frame()
	if !view.HasText("词库总开关") || !view.HasText("保存") || !view.HasText("取消") ||
		!view.HasText("项目词及已获云端授权的词条") {
		t.Fatalf("hotwords editor is missing its global switch or save/cancel actions: %v", view.Texts())
	}
	if s.vocabularyEditor.draft == nil || s.vocabularyEditor.draft.Enabled {
		t.Fatal("opening the editor changed the disabled fresh dictionary switch")
	}
	s.vocabularyEditor.newTerm = "显式启用词"
	view.Frame()
	if !view.HasText("先点“添加”再保存") {
		t.Fatalf("unadded text has no save guidance: %v", view.Texts())
	}
	testutil.NoError(t, view.Click("添加"))
	switchControl, ok := view.AccessByRole(ui.RoleSwitch, "词库总开关")
	if !ok || switchControl.Offscreen {
		t.Fatalf("global switch is not available: %+v", switchControl)
	}
	view.ClickAt(switchControl.Bounds.X+switchControl.Bounds.W/2, switchControl.Bounds.Y+switchControl.Bounds.H/2)
	if !s.vocabularyEditor.draft.Enabled {
		t.Fatal("the explicit global switch did not enable the dictionary draft")
	}
	testutil.NoError(t, view.Click("保存"))
	waitVocabularyTestPost(t, posts)
	saved, err := s.vocabulary.snapshot()
	testutil.NoError(t, err)
	if !saved.Enabled || len(saved.Entries) != 1 || saved.Entries[0].Term != "显式启用词" {
		t.Fatalf("explicit enable was not saved: %+v", saved)
	}
}

func TestNonQwenModelDetailsDoNotClaimPersonalHotwordSupport(t *testing.T) {
	s, a := vocabularySettingsTestShell("whisper-base")
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 620, 720)
	if view.HasText("个人热词") || view.HasText("管理个人热词") {
		t.Fatalf("non-Qwen model details claim hotword support: %v", view.Texts())
	}
}

func vocabularySettingsTestShell(modelID string) (*shell, appearance) {
	tool := &voiceTool{
		id:     localASRToolID,
		name:   "本机离线语音识别",
		active: true,
		snapshot: voicetools.Snapshot{
			ModelID: modelID,
			Models:  []voicetools.ModelChoice{{ID: modelID, Name: modelID}},
		},
	}
	s := &shell{
		settingsState: settingsState{settingsModalID: "offline/" + modelID},
		voiceToolsState: voiceToolsState{
			tools:            []*voiceTool{tool},
			currentVoiceTool: localASRToolID,
		},
	}
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{
		{name: "text.book.closed", size: settingsIconSize}: nil,
		{name: "waveform", size: settingsIconSize}:         nil,
	}
	return s, appAppearance(false, 1)
}

func TestPersonalHotwordEditsPreserveComplexEntriesAndRequireExplicitEnable(t *testing.T) {
	host := p0Vocabulary(t, true)
	document, err := host.snapshot()
	testutil.NoError(t, err)
	active := "work"
	document.Projects = []vocabulary.Project{{ID: active, Name: "工作项目"}}
	document.ActiveProject = &active
	document.Entries = append(document.Entries,
		vocabulary.Entry{ID: "local-disabled", Scope: vocabulary.Global, Term: "保留关闭词", Hint: true, Replace: vocabulary.None, Priority: 3},
		vocabulary.Entry{ID: "local-delete", Scope: vocabulary.Global, Term: "待删除词", Hint: true, Replace: vocabulary.None, Enabled: true},
		vocabulary.Entry{ID: "project-word", Scope: "project:work", Term: "项目词条", Hint: true, Replace: vocabulary.None, Enabled: true},
	)
	testutil.NoError(t, host.save(document))
	before, err := host.snapshot()
	testutil.NoError(t, err)
	complexBefore := before.Entries[0]
	projectBefore := before.Entries[len(before.Entries)-1]

	s, a := vocabularySettingsTestShell("qwen3-asr-0-6b")
	s.vocabulary = host
	posts := installVocabularyTestDispatcher(s)
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 720, 860)
	s.openSettingsModal(vocabularyModalID)
	waitVocabularyTestPost(t, posts)
	view.Frame()

	s.vocabularyEditor.newTerm = "MiMac"
	view.Frame()
	testutil.NoError(t, view.Click("添加"))
	testutil.NoError(t, view.Click("启用热词：保留关闭词"))
	testutil.NoError(t, view.Click("删除热词：待删除词"))

	added := slices.IndexFunc(s.vocabularyEditor.draft.Entries, func(entry vocabulary.Entry) bool { return entry.Term == "MiMac" })
	if added < 0 {
		t.Fatal("new personal hotword is missing from the draft")
	}
	newEntry := s.vocabularyEditor.draft.Entries[added]
	if newEntry.Scope != vocabulary.Global || !newEntry.Hint || !newEntry.Enabled || newEntry.Priority != newPersonalHotwordPriority ||
		newEntry.Replace != vocabulary.None || len(newEntry.Aliases) != 0 || len(newEntry.Cloud) != 0 || newEntry.Protect {
		t.Fatalf("new hotword policy = %+v", newEntry)
	}
	if !s.vocabularyEditor.draft.Enabled {
		t.Fatal("the global dictionary switch changed while editing an entry")
	}

	testutil.NoError(t, view.Click("保存"))
	waitVocabularyTestPost(t, posts)
	saved, err := host.snapshot()
	testutil.NoError(t, err)
	if !saved.Enabled {
		t.Fatal("save changed the existing global dictionary switch")
	}
	if !reflect.DeepEqual(saved.Entries[0], complexBefore) {
		t.Fatalf("complex/cloud entry changed: before=%+v after=%+v", complexBefore, saved.Entries[0])
	}
	if got := slices.IndexFunc(saved.Entries, func(entry vocabulary.Entry) bool { return entry.ID == "project-word" }); got < 0 || !reflect.DeepEqual(saved.Entries[got], projectBefore) {
		t.Fatalf("project entry was lost or changed: index=%d document=%+v", got, saved.Entries)
	}
	if got := slices.IndexFunc(saved.Entries, func(entry vocabulary.Entry) bool { return entry.ID == "local-disabled" }); got < 0 || !saved.Entries[got].Enabled {
		t.Fatalf("explicitly enabled local term was not saved: %+v", saved.Entries)
	}
	if slices.ContainsFunc(saved.Entries, func(entry vocabulary.Entry) bool { return entry.ID == "local-delete" }) {
		t.Fatal("deleted local term remains after save")
	}
}

func TestAddingFirstHotwordDoesNotEnablePreviouslyDisabledDictionary(t *testing.T) {
	host := p0Vocabulary(t, false)
	s, a := vocabularySettingsTestShell("qwen3-asr-0-6b")
	s.vocabulary = host
	posts := installVocabularyTestDispatcher(s)
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 720, 860)
	s.openSettingsModal(vocabularyModalID)
	waitVocabularyTestPost(t, posts)
	view.Frame()
	s.vocabularyEditor.newTerm = "首个热词"
	view.Frame()
	testutil.NoError(t, view.Click("添加"))
	testutil.NoError(t, view.Click("保存"))
	waitVocabularyTestPost(t, posts)
	saved, err := host.snapshot()
	testutil.NoError(t, err)
	if saved.Enabled || len(saved.Entries) != 1 || !saved.Entries[0].Enabled || saved.Entries[0].Priority != newPersonalHotwordPriority ||
		len(saved.Entries[0].Cloud) != 0 || saved.Entries[0].Scope != vocabulary.Global {
		t.Fatalf("first new word unexpectedly changed global or cloud policy: %+v", saved)
	}
}

func TestCancelingHotwordEditDiscardsDraft(t *testing.T) {
	host := p0Vocabulary(t, false)
	s, a := vocabularySettingsTestShell("qwen3-asr-0-6b")
	s.vocabulary = host
	posts := installVocabularyTestDispatcher(s)
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 720, 860)
	s.openSettingsModal(vocabularyModalID)
	waitVocabularyTestPost(t, posts)
	view.Frame()
	s.vocabularyEditor.newTerm = "取消的热词"
	view.Frame()
	testutil.NoError(t, view.Click("添加"))
	testutil.NoError(t, view.Click("取消"))
	document, err := host.snapshot()
	testutil.NoError(t, err)
	if document.Enabled || len(document.Entries) != 0 {
		t.Fatalf("cancel committed the draft: %+v", document)
	}
}

// Match MyGo's single-threaded UI dispatch. The loading worker can post
// during a click, but cannot mutate the editor while the tester is drawing.
func installVocabularyTestDispatcher(s *shell) <-chan func() {
	posts := make(chan func(), 4)
	s.vocabularyEditor.postMain = func(fn func()) {
		posts <- fn
	}
	return posts
}

func waitVocabularyTestPost(t *testing.T, posts <-chan func()) {
	t.Helper()
	select {
	case fn := <-posts:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("vocabulary configuration worker did not return to the UI")
	}
}

func TestPersonalHotwordOrderAtSmallModelBoundary(t *testing.T) {
	host := p0Vocabulary(t, false)
	d, err := host.snapshot()
	testutil.NoError(t, err)
	d.Enabled = true
	for i := 0; i <= 30; i++ {
		testutil.NoError(t, addPersonalHotword(&d, fmt.Sprintf("自定义%d", i)))
	}
	testutil.NoError(t, host.save(d))
	got := strings.Split(host.current.Load().localContext, "\n")
	if len(got) != 31 || got[0] != "自定义30" || got[29] != "自定义1" {
		t.Fatal("latest hotword lost outside decoder budget")
	}
	if err := addPersonalHotword(&d, "<|audio_pad|>"); err == nil {
		t.Fatal("reserved token accepted")
	}
}

func TestVocabularyLateLoadCannotTakeOverAnotherSheet(t *testing.T) {
	s, _ := vocabularySettingsTestShell(setupSmallModel)
	s.vocabulary = p0Vocabulary(t, false)
	posts := installVocabularyTestDispatcher(s)
	s.openSettingsModal(vocabularyModalID)
	s.openSettingsModal(offlineComponentsModalID)
	waitVocabularyTestPost(t, posts)
	if s.settingsModalID != offlineComponentsModalID || s.vocabularyEditor.draft != nil || s.vocabularyEditor.open {
		t.Fatal("late vocabulary load leaked into components")
	}
}

func TestVocabularyHintStatusFollowsTheSelectedRoute(t *testing.T) {
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	check := func(want string) {
		t.Helper()
		if text := vocabularyHintStatus(tool); !strings.Contains(text, want) {
			t.Fatalf("expected %q in %q", want, text)
		}
	}
	check("不接收")
	for id, limit := range map[string]string{setupSmallModel: "30", setupLargeModel: "500"} {
		rec, ok := localasr.RecommendedModel(id)
		if !ok {
			t.Fatal(id)
		}
		tool.local = &localasr.Plugin{Manifest: rec.ManagedManifest()}
		tool.offline = nil
		check("最多提示 8 个词")
		v, _ := variantFixture()
		v.model.ID = id
		v.model.MLX.BackendReady = true
		tool.offline = offlineVariants{id: v}
		check("最多提示 " + limit + " 个词")
	}
	tool.id = openAISpeechToolID
	tool.cloud = cloudSpeechSelection{provider: qwenLiveProvider, batch: qwenLiveProvider.batchConfig(openaispeech.Config{})}
	check("已授权")
	tool.cloud.batch.BaseURL = qwenLiveProvider.dashScopeEndpoint(dashScopeSingapore)
	check("不接收")
	tool.busy = true
	check("尚未就绪")
	tool.active = false
	check("尚未启用")
}
