// [INPUT] Local ASR fixture directories and the headless MyGo settings harness.
// [OUTPUT] Regression coverage for catalog groups, selection and reload.
// [POS] Voice settings tests. Update CLAUDE.md with changes to the covered contract.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

func TestLocalASRSettingsChooseInstalledModelAndPreserveChoice(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	for _, id := range []string{"first", "second"} {
		dir := filepath.Join(root, id)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"id":%q,"display_name":%q,"transport":"local_http","endpoint":"http://127.0.0.1:8764/v1/audio/transcriptions","sample_rate":16000}`, id, id)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := discoverLocalASR(context.Background(), voicetools.Locator{})
	if snapshot.State != voicetools.ConfigMissing || len(snapshot.Models) != localasr.CatalogModelCount()+2 || snapshot.ModelID != "" {
		t.Fatalf("ambiguous catalog = %+v", snapshot)
	}
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: snapshot,
		discover: func(context.Context, voicetools.Locator) voicetools.Snapshot { return voicetools.Snapshot{} }}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	a := appAppearance(false, 0)
	view := testLocalASRView(s, tool, a)
	if err := view.Click("选择模型系列"); err != nil {
		t.Fatal(err)
	}
	if err := view.ChooseMenuItem("本地导入"); err != nil {
		t.Fatal(err)
	}
	if err := view.Click("选择：second"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "selected")); err != nil || string(got) != "second\n" {
		t.Fatalf("saved choice = %q, %v", got, err)
	}
	next := discoverLocalASR(context.Background(), voicetools.Locator{})
	if next.State != voicetools.Ready || next.ModelID != "second" || next.AppPath != filepath.Join(root, "second", "plugin.json") {
		t.Fatalf("reloaded selection = %+v", next)
	}
}

func TestLocalASRCatalogKeepsAlternativesWhenSelectedAssetsAreMissing(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	dir := filepath.Join(root, "missing")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"id":"missing","display_name":"缺失模型","transport":"local_http","endpoint":"http://127.0.0.1:8764/v1/audio/transcriptions","sample_rate":16000,"model_files":[{"path":"missing.onnx"}]}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	got := discoverLocalASR(context.Background(), voicetools.Locator{})
	if got.State != voicetools.ConfigMissing || got.ModelID != "missing" || len(got.Models) != localasr.CatalogModelCount()+1 ||
		got.AppPath != "" || got.Source != "所选模型文件缺失或校验失败" {
		t.Fatalf("invalid selection advertised a ready route: %+v", got)
	}
}

func TestLocalASREmptyDirectoryShowsRecommendations(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-created")
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	snapshot := discoverLocalASR(context.Background(), voicetools.Locator{})
	if snapshot.State != voicetools.ConfigMissing || len(snapshot.Models) != localasr.CatalogModelCount() ||
		snapshot.Source != fmt.Sprintf("目录有 %d 个模型可选，尚未安装", localasr.CatalogModelCount()) || snapshot.AppPath != "" {
		t.Fatalf("empty catalog = %+v", snapshot)
	}
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: snapshot}
	if localASRToolStatus(tool) != snapshot.Source {
		t.Fatalf("card status = %q", localASRToolStatus(tool))
	}
}

func TestLocalASREmptyDirectoryMarksEveryRecommendationNotInstalled(t *testing.T) {
	root := filepath.Join(t.TempDir(), "empty-model-directory")
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	snapshot := discoverLocalASR(context.Background(), voicetools.Locator{})
	if len(snapshot.Models) != localasr.CatalogModelCount() {
		t.Fatalf("empty recommendation catalog has %d models, want %d", len(snapshot.Models), localasr.CatalogModelCount())
	}
	for _, recommendation := range localasr.RecommendedModels() {
		index := slices.IndexFunc(snapshot.Models, func(candidate voicetools.ModelChoice) bool { return candidate.ID == recommendation.ID })
		if index < 0 {
			t.Fatalf("recommendation %q missing from empty catalog", recommendation.ID)
		}
		choice := snapshot.Models[index]
		if choice.Installed || choice.Ready || choice.NeedsManifest {
			t.Errorf("empty model directory marked %q installed: %+v", recommendation.ID, choice)
		}
		if got, want := localASRModelStatus(choice), "未安装 · "+recommendation.Size; got != want || strings.Contains(got, "已下载") {
			t.Errorf("empty model %q status = %q, want %q", recommendation.ID, got, want)
		}
	}
}

func TestLocalASRCanSelectRecommendationBeforeImport(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-created")
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: discoverLocalASR(context.Background(), voicetools.Locator{}),
		discover: func(context.Context, voicetools.Locator) voicetools.Snapshot { return voicetools.Snapshot{} }}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	view := testLocalASRView(s, tool, appAppearance(false, 0))
	if err := view.Click("选择：Qwen3-ASR 0.6B"); err != nil {
		t.Fatal(err)
	}
	got := discoverLocalASR(context.Background(), voicetools.Locator{})
	if got.ModelID != "qwen3-asr-0-6b" || got.State != voicetools.ConfigMissing ||
		got.Source != "模型未安装，导入后请重新读取" || got.AppPath != "" {
		t.Fatalf("uninstalled selection = %+v", got)
	}
}

func TestLocalASRRecommendationBadgeKeepsSelectionSeparate(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	if err := os.WriteFile(filepath.Join(root, "selected"), []byte("qwen3-asr-0-6b"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := discoverLocalASR(context.Background(), voicetools.Locator{})
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: snapshot}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	for _, dark := range []bool{false, true} {
		for _, size := range []int{0, 1} {
			view := testLocalASRView(s, tool, appAppearance(dark, size))
			name, named := view.AccessByRole(ui.RoleText, "Qwen3-ASR 0.6B")
			badge, recommended := view.AccessByRole(ui.RoleText, "推荐：Qwen3-ASR 0.6B")
			selected, chosen := view.AccessByRole(ui.RoleButton, "已选：Qwen3-ASR 0.6B")
			if !named || !recommended || !chosen || name.Offscreen || badge.Offscreen || selected.Offscreen ||
				name.Bounds.X+name.Bounds.W > badge.Bounds.X || badge.Bounds.X+badge.Bounds.W > selected.Bounds.X {
				t.Fatalf("dark=%v size=%v: name=%+v badge=%+v selected=%+v", dark, size, name, badge, selected)
			}
			if _, found := view.AccessByRole(ui.RoleText, "推荐：Qwen3-ASR 1.7B"); found {
				t.Fatal("catalog-only model has a recommendation badge")
			}
		}
	}
	if localASRToolStatus(tool) != "模型未安装，导入后请重新读取" {
		t.Fatalf("installation status = %q", localASRToolStatus(tool))
	}
}

func TestLocalASRShowsAnExistingImportWithANewCatalogID(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	dir := filepath.Join(root, "whisper-medium")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"whisper-medium","display_name":"My pre-existing service","transport":"local_http","endpoint":"http://127.0.0.1:8123/audio/transcriptions","sample_rate":16000}`)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := discoverLocalASR(context.Background(), voicetools.Locator{})
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: snapshot}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	view := testLocalASRView(s, tool, appAppearance(true, 1))
	if choice, found := view.AccessByRole(ui.RoleButton, "已选：My pre-existing service"); !found || choice.Offscreen {
		t.Fatalf("existing import was hidden by the catalog: %+v", choice)
	}
	for _, label := range []string{"推荐：My pre-existing service", "模型文件"} {
		if _, found := view.AccessByRole(ui.RoleText, label); found {
			t.Errorf("the import shows built-in model details: %s", label)
		}
	}
}

func TestLocalASRGroupsNavigateAndPersistNewModel(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: discoverLocalASR(context.Background(), voicetools.Locator{}),
		discover: func(context.Context, voicetools.Locator) voicetools.Snapshot { return voicetools.Snapshot{} }}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	view := testLocalASRView(s, tool, appAppearance(false, 1))
	for _, entry := range []struct {
		group string
		model string
	}{
		{localasr.FamilyOther, "FireRedASR2 CTC"},
		{localasr.FamilyQwen, "Qwen3-ASR 1.7B"},
		{localasr.FamilyParakeet, "Parakeet TDT 0.6B v3"},
		{localasr.FamilyWhisper, "Whisper medium"},
	} {
		if err := view.Click("选择模型系列"); err != nil {
			t.Fatal(err)
		}
		want := []string{localasr.FamilyQwen, localasr.FamilyWhisper, localasr.FamilyParakeet, localasr.FamilyOther}
		if !slices.Equal(view.Menu(), want) {
			t.Fatalf("model groups = %v, want %v", view.Menu(), want)
		}
		if err := view.ChooseMenuItem(entry.group); err != nil {
			t.Fatal(err)
		}
		if choice, ok := view.AccessByRole(ui.RoleButton, "选择："+entry.model); !ok || choice.Offscreen {
			t.Fatalf("%s isn't visible in %s: %+v", entry.model, entry.group, choice)
		}
		if _, err := os.Stat(filepath.Join(root, "selected")); !os.IsNotExist(err) {
			t.Fatalf("switching groups wrote selected: %v", err)
		}
	}
	if err := view.Click("选择：Whisper base"); err != nil {
		t.Fatal(err)
	}
	tool.snapshot = discoverLocalASR(context.Background(), voicetools.Locator{})
	if tool.snapshot.ModelID != "whisper-base" || tool.snapshot.State != voicetools.ConfigMissing {
		t.Fatalf("reloaded selection = %+v", tool.snapshot)
	}
	reopened := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	restored := testLocalASRView(reopened, tool, appAppearance(false, 1))
	if choice, ok := restored.AccessByRole(ui.RoleButton, "已选：Whisper base"); !ok || choice.Offscreen {
		t.Fatalf("reopened model choice = %+v", choice)
	}
}

func testLocalASRView(s *shell, tool *voiceTool, a appearance) *ui.Tester {
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", dark: a.theme.Dark, size: accessoryIconSize}: nil}
	return ui.NewTester(func(c *ui.Context) { s.localASRSettings(c, a, tool) }, 320, 550)
}
