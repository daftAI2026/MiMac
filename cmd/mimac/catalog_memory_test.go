// [INPUT] Stubbed physical memory and managed or imported model choices.
// [OUTPUT] Exact threshold, selection stability and neutral caption coverage.
// [POS] Offline catalog logic and headless layout tests.
package main

import (
	"errors"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/voicetools"
)

func TestCatalogMemoryTiers(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		bytes               uint64
		small, large, other string
	}{
		{0, "", "", ""},
		{8 * gib, "推荐轻量版", "建议使用 16 GB 及以上内存", "轻量备选"},
		{16*gib - 1, "推荐轻量版", "建议使用 16 GB 及以上内存", "轻量备选"},
		{16 * gib, "内存占用较低", "内存占用较高", ""},
		{16*gib + 1, "内存占用较低", "内存占用较高", ""},
		{24 * gib, "内存占用较低", "内存占用较高", ""},
		{32 * gib, "内存占用较低", "内存占用较高", ""},
	} {
		for id, want := range map[string]string{setupSmallModel: tc.small, setupLargeModel: tc.large, "sherpa-paraformer-zh": tc.other, "custom": ""} {
			m := voicetools.ModelChoice{ID: id}
			if got := catalogMemoryHint(m, tc.bytes); got != want {
				t.Errorf("bytes=%d id=%s got %q want %q", tc.bytes, id, got, want)
			}
			m.Imported = true
			if got := catalogMemoryHint(m, tc.bytes); got != "" {
				t.Errorf("import inherited hint %q", got)
			}
		}
	}
}

func TestCatalogMemoryAdvisoryOnly(t *testing.T) {
	m := voicetools.ModelChoice{ID: setupLargeModel, Name: "1.7B", Ready: true}
	root := t.TempDir()
	tool := &voiceTool{id: localASRToolID, active: true, snapshot: voicetools.Snapshot{Models: []voicetools.ModelChoice{m}, ModelID: m.ID, SettingsPath: root}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	var post func()
	capture := func(f func()) { post = f }
	s.readCatalogMemory(func() (uint64, error) { return 8 << 30, errors.New("unavailable") }, capture)
	if post != nil {
		t.Fatal("published failed query")
	}
	s.readCatalogMemory(func() (uint64, error) { return 8 << 30, nil }, capture)
	if post == nil || s.modelMemoryBytes != 0 {
		t.Fatal("query did not defer to owner")
	}
	post()
	for _, dark := range []bool{true, false} {
		for _, size := range []int{-1, 0, 1} {
			a := appAppearance(dark, size)
			s.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
			render := func() *ui.Tester {
				return ui.NewTester(func(c *ui.Context) { s.localASRModelCard(c, a, tool, m) }, 329, 118)
			}
			view := render()
			if !view.HasText("当前") || !view.HasText(localASRModelStatus(m)+"  建议使用 16 GB 及以上内存") || tool.snapshot.ModelID != m.ID || s.currentVoiceTool != tool.id {
				t.Fatalf("selection or hint lost: %v", view.Texts())
			}
			tool.snapshot.ModelID = setupSmallModel
			button, ok := render().AccessByRole(ui.RoleButton, "使用"+m.Name)
			if !ok || button.Disabled || button.Offscreen || tool.snapshot.ModelID != setupSmallModel {
				t.Fatal("large model hidden, disabled or automatically selected")
			}
			tool.snapshot.ModelID = m.ID
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("hint wrote settings")
	}
}
