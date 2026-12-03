package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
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
	if snapshot.State != voicetools.ConfigMissing || len(snapshot.Models) != 2 || snapshot.ModelID != "" {
		t.Fatalf("ambiguous catalog = %+v", snapshot)
	}
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: snapshot,
		discover: func(context.Context, voicetools.Locator) voicetools.Snapshot { return voicetools.Snapshot{} }}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	a := appAppearance(false, 0)
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", size: accessoryIconSize}: nil}
	view := ui.NewTester(func(c *ui.Context) { s.localASRSettings(c, a, tool) }, 485, 94)
	if err := view.Click("选择离线识别模型：选择模型"); err != nil {
		t.Fatal(err)
	}
	if got := view.Menu(); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("model menu = %v", got)
	}
	if err := view.ChooseMenuItem("second"); err != nil {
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
	if got.State != voicetools.ConfigMissing || got.ModelID != "missing" || len(got.Models) != 1 ||
		got.AppPath != "" || got.Source != "所选模型文件缺失或校验失败" {
		t.Fatalf("invalid selection advertised a ready route: %+v", got)
	}
}
