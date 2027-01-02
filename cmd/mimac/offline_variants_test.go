// [INPUT] Installed and missing offline assets, with no device or network.
// [OUTPUT] Model format disclosure and independent transfer regression tests.
// [POS] Plugin and onboarding model choices.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mimac.local/mimac/internal/voicetools"
)

func TestOfflineFormatShownBeforeDownload(t *testing.T) {
	for _, id := range []string{setupSmallModel, setupLargeModel} {
		m := voicetools.ModelChoice{ID: id}
		for _, label := range []string{localASRModelStatus(m), onboardingModelHint(m, false)} {
			if !strings.Contains(label, "GGUF") {
				t.Errorf("%s: weight format missing from %q", id, label)
			}
		}
	}
}

func variantFixture() (offlineVariant, voicetools.ModelChoice) {
	v := offlineVariant{model: localasr.ModelChoice{ID: setupSmallModel, MLX: localasr.MLXModelStatus{
		Supported: true, RuntimeReady: true,
		Main: localasr.MLXAssetStatus{Bytes: 712778752}, VAD: localasr.MLXAssetStatus{Bytes: 1238000}, Draft: localasr.MLXAssetStatus{Bytes: 262453106},
	}}}
	return v, voicetools.ModelChoice{ID: setupSmallModel, Name: "Qwen3-ASR 0.6B"}
}
func TestOfflineInstallSkipsVerifiedAssetsAndNeverAddsDraft(t *testing.T) {
	for _, tc := range []struct {
		name        string
		vad, cancel bool
		want        []localasr.MLXAssetKind
	}{
		{"first", false, false, []localasr.MLXAssetKind{"vad", "main"}},
		{"reuse", true, false, []localasr.MLXAssetKind{"main"}},
		{"cancel", false, true, []localasr.MLXAssetKind{"vad"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, m := variantFixture()
			v.model.MLX.VAD.Verified = tc.vad
			if !v.firstInstall(m) {
				t.Fatal("empty install unavailable")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var got []localasr.MLXAssetKind
			var progress []int
			err := v.download(ctx, t.TempDir(), m.ID, localasr.MLXAssetMain, func(p localasr.DownloadProgress) { progress = append(progress, p.Percent) }, func(_ context.Context, root, id string, k localasr.MLXAssetKind, report func(localasr.DownloadProgress)) error {
				got = append(got, k)
				report(localasr.DownloadProgress{DownloadedBytes: v.asset(k).Bytes})
				if tc.cancel {
					cancel()
				}
				return nil
			})
			if !slices.Equal(got, tc.want) || (tc.cancel && !errors.Is(err, context.Canceled)) || !tc.cancel && (err != nil || progress[len(progress)-1] != 100) || !slices.IsSorted(progress) {
				t.Fatalf("got %v, progress %v, err %v", got, progress, err)
			}
			m.Ready = true
			if v.firstInstall(m) {
				t.Fatal("duplicated existing model")
			}
			m.Ready = false
			v.model.GGUFInstalled = true
			if v.firstInstall(m) {
				t.Fatal("an incomplete GGUF should be repairable without a second format")
			}
			v.model.GGUFInstalled = false
			v.model.MLX.RuntimeReady = false
			if v.firstInstall(m) {
				t.Fatal("offered MLX without the signed runtime")
			}
		})
	}
}

func TestOfflineDraftPreferenceRequiresVerifiedPair(t *testing.T) {
	v, m := variantFixture()
	root := t.TempDir()
	if draftPreference(t.Context(), root, m.ID) {
		t.Fatal("enabled by default")
	}
	path := draftPreferencePath(root, m.ID)
	if err := saveSpeechSettingsFile(path, []byte("on")); err != nil {
		t.Fatal(err)
	}
	v.draft = draftPreference(t.Context(), root, m.ID)
	if !v.draft || draftPreference(t.Context(), root, setupLargeModel) || v.useDraft() {
		t.Fatal("approval crossed model or assets")
	}
	v.model.MLX.BackendReady = true
	if v.useDraft() {
		t.Fatal("missing draft accepted")
	}
	v.model.MLX.Draft.Verified = true
	if !v.useDraft() {
		t.Fatal("verified draft not selected")
	}
	snap := v
	v.draft = false
	if v.useDraft() || !snap.useDraft() {
		t.Fatal("press changed after admission")
	}
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil || draftPreference(t.Context(), root, m.ID) {
		t.Fatal("invalid preference accepted", err)
	}
}

func TestOfflineOptionalErrorKeepsPrimaryAndRetryVisible(t *testing.T) {
	v, m := variantFixture()
	m.Ready = true
	v.model.MLX.BackendReady = true
	v.model.MLX.Main.Verified = true
	v.model.MLX.Main.Source = localasr.MLXAssetSourceBundle
	tool := &voiceTool{id: localASRToolID, offline: offlineVariants{m.ID: v}, snapshot: voicetools.Snapshot{Models: []voicetools.ModelChoice{m}, SettingsPath: t.TempDir()}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}}
	s.modelTransfers = map[string]*modelTransfer{m.ID: {asset: localasr.MLXAssetDraft, failed: true}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { s.localASRModelCard(c, a, tool, m) }, 385, 140)
	if _, ok := view.AccessByRole(ui.RoleButton, "使用"+m.Name); !ok || s.transferForModel(m) == nil {
		t.Fatal("failed draft hid the usable model or lost retry")
	}
	detail := ui.NewTester(func(c *ui.Context) { s.localASRModelSettings(c, a, tool, m.ID) }, 560, 1050)
	if _, ok := detail.AccessByRole(ui.RoleButton, "下载 GGUF"); !ok {
		t.Fatal("failed draft disabled GGUF")
	}
	components := ui.NewTester(func(c *ui.Context) { s.offlineComponents(c, a) }, 560, 1050)
	for _, label := range []string{"重试DFlash 草稿（" + m.Name + "）", "下载语音检测 VAD"} {
		if _, ok := components.AccessByRole(ui.RoleButton, label); !ok {
			t.Errorf("missing %s", label)
		}
	}
	if _, ok := detail.AccessByRole(ui.RoleButton, "将MLX 主模型移到废纸篓"); ok {
		t.Error("offered to delete sealed weights")
	}
}

func TestSignedOfflineInventoryWithoutGGUF(t *testing.T) {
	resources := os.Getenv("MIMAC_TEST_MLX_RESOURCES")
	if resources == "" {
		t.Skip("requires an isolated signed MLX payload")
	}
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	if err := os.WriteFile(filepath.Join(root, "selected"), []byte(setupSmallModel), 0600); err != nil {
		t.Fatal(err)
	}
	variants := offlineVariants{}
	var cfg recognitionConfig
	snap := discoverOfflineCatalog(t.Context(), resources, &cfg, variants)
	v := variants[setupSmallModel]
	if snap.State != voicetools.Ready || !managedQwen(cfg.local) || cfg.dflash || !v.model.MLX.BackendReady || v.model.GGUFReady {
		t.Fatalf("state=%v, variant=%+v", snap.State, v)
	}
	list := recordedLocalInventory(t.Context(), root, resources, snap.Models)
	if len(list) == 0 || list[0].key != "localasr/"+setupSmallModel {
		t.Fatalf("history=%v", list)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatal("discovery modified model root", err)
	}
}

func TestOfflineSharedVADRemovalAndConcurrency(t *testing.T) {
	v, m := variantFixture()
	t1 := &voiceTool{id: localASRToolID, offline: offlineVariants{setupSmallModel: v}}
	s := &shell{}
	if s.sharedVADBusy(t1, m.ID, true) {
		t.Fatal("sole user could not remove idle VAD")
	}
	v.model.MLX.Main.Verified = true
	t1.offline[setupLargeModel] = v
	if !s.sharedVADBusy(t1, m.ID, true) || s.sharedVADBusy(t1, m.ID, false) {
		t.Fatal("second installation must keep shared VAD")
	}
	s.modelTransfers = map[string]*modelTransfer{setupLargeModel: {asset: localasr.MLXAssetMain}}
	if !s.sharedVADBusy(t1, m.ID, false) {
		t.Fatal("concurrent mutation of VAD")
	}
	s.modelTransfers[setupLargeModel].failed = true
	if s.sharedVADBusy(t1, m.ID, false) {
		t.Fatal("stale failure locked the shared folder")
	}
}

func TestOfflineExternalInventoryRequiresRuntime(t *testing.T) {
	root, resources := os.Getenv("MIMAC_TEST_MLX_EXTERNAL"), os.Getenv("MIMAC_TEST_MLX_RUNTIME")
	if root == "" || resources == "" {
		t.Skip("requires pinned external data and runtime-only fixture")
	}
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	for _, tc := range []struct {
		name, path string
		ready      bool
	}{{"unavailable", t.TempDir(), false}, {"runtime-only", resources, true}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := recognitionConfig{}
			inventory := offlineVariants{}
			snap := discoverOfflineCatalog(t.Context(), tc.path, &cfg, inventory)
			v := inventory[setupSmallModel]
			if (snap.State == voicetools.Ready) != tc.ready || managedQwen(cfg.local) != tc.ready || v.model.MLX.BackendReady != tc.ready || v.model.GGUFInstalled || v.model.MLX.Main.Source != localasr.MLXAssetSourceExternal {
				t.Fatalf("state=%v, variant=%+v", snap.State, v)
			}
			if tc.ready {
				if len(recordedLocalInventory(t.Context(), root, tc.path, snap.Models)) != 1 {
					t.Fatal("MLX missing in recorded providers")
				}
				for _, kind := range []localasr.MLXAssetKind{localasr.MLXAssetMain, localasr.MLXAssetDraft, localasr.MLXAssetVAD} {
					if err := v.download(t.Context(), root, setupSmallModel, kind, nil, func(context.Context, string, string, localasr.MLXAssetKind, func(localasr.DownloadProgress)) error {
						t.Fatal("downloaded an existing validated file")
						return errors.New("unexpected request")
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestSignedOfflineWithMissingGGUFAndExistingManifest(t *testing.T) {
	resources := os.Getenv("MIMAC_TEST_MLX_RESOURCES")
	if resources == "" {
		t.Skip("requires signed MLX assets")
	}
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	rec, ok := localasr.RecommendedModel(setupSmallModel)
	if !ok {
		t.Fatal("missing recommendation")
	}
	dir := filepath.Join(root, rec.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec.ManagedManifest())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "plugin.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "selected"), []byte(rec.ID), 0600); err != nil {
		t.Fatal(err)
	}
	var cfg recognitionConfig
	inventory := offlineVariants{}
	snap := discoverOfflineCatalog(t.Context(), resources, &cfg, inventory)
	if snap.State != voicetools.Ready || !managedQwen(cfg.local) || inventory[rec.ID].model.GGUFReady {
		t.Errorf("selection=%v, %s", snap.State, snap.Source)
	}
	if p, err := localasr.InspectModelWithResources(t.Context(), root, resources, rec.ID); err != nil || !managedQwen(p) {
		t.Errorf("recorded path rejected valid MLX: %v", err)
	}
	if _, err = localasr.InspectModelWithResources(t.Context(), root, t.TempDir(), rec.ID); err == nil {
		t.Error("absent MLX and GGUF both accepted")
	}
	if err = os.WriteFile(filepath.Join(dir, "plugin.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = localasr.InspectModelWithResources(t.Context(), root, resources, rec.ID); err == nil {
		t.Error("malformed user manifest bypassed")
	}
}

func TestModelSheetKeepsFormatActionsAndOmitsSharedPreferences(t *testing.T) {
	v, m := variantFixture()
	s, a := vocabularySettingsTestShell(m.ID)
	t1 := s.voiceToolByID(localASRToolID)
	t1.offline = offlineVariants{m.ID: v}
	t1.snapshot.Models = []voicetools.ModelChoice{m}
	s.vocabulary = p0Vocabulary(t, false)
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 560, 840)
	for _, str := range []string{"个人热词", "DFlash", "语音检测 VAD", "词库总开关"} {
		if view.HasText(str) {
			t.Errorf("shared setting in model details: %s", str)
		}
	}
	for _, str := range []string{"下载MLX 主模型", "下载 GGUF", "停用语音"} {
		if _, ok := view.AccessByRole(ui.RoleButton, str); !ok {
			t.Errorf("missing %s", str)
		}
	}
	if !view.HasText("识别引擎") {
		t.Error("missing format group")
	}
}

func TestOfflineComponentsShareOneVADAndKeepDraftOwnership(t *testing.T) {
	v, m := variantFixture()
	s, a := vocabularySettingsTestShell(m.ID)
	tool := s.voiceToolByID(localASRToolID)
	large := voicetools.ModelChoice{ID: setupLargeModel, Name: "Qwen3-ASR 1.7B"}
	w := v
	w.model.ID = large.ID
	w.model.MLX.BackendReady = true
	w.model.MLX.Draft.Verified = true
	w.draft = true
	tool.offline = offlineVariants{m.ID: v, large.ID: w}
	tool.snapshot.Models = []voicetools.ModelChoice{m, large}
	if !s.hasOfflineComponents() {
		t.Fatal("no component manager")
	}
	if selected, ok := s.sharedVADModel(tool); !ok || selected.ID != m.ID {
		t.Fatal("active model should own the idle VAD row")
	}
	view := ui.NewTester(func(c *ui.Context) { s.offlineComponents(c, a) }, 520, 950)
	n := 0
	for _, str := range view.Texts() {
		if str == "语音检测 VAD" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("VAD rows=%d, %v", n, view.Texts())
	}
	for _, model := range tool.snapshot.Models {
		control, ok := view.AccessByRole(ui.RoleSwitch, "启用 DFlash（"+model.Name+"）")
		if !ok || control.Disabled != (model.ID == m.ID) {
			t.Fatalf("draft eligibility for %s: %+v", model.ID, control)
		}
	}
	cancelled := 0
	s.modelTransfers = map[string]*modelTransfer{large.ID: {asset: localasr.MLXAssetVAD, cancel: func() { cancelled++ }}}
	if selected, ok := s.sharedVADModel(tool); !ok || selected.ID != large.ID {
		t.Fatal("lost original VAD transfer owner")
	}
	view.Frame()
	if err := view.Click("取消"); err != nil || cancelled != 1 {
		t.Fatalf("cancel: %v calls=%d", err, cancelled)
	}
	s.modelTransfers = nil
	w.model.MLX.RuntimeReady = false
	tool.offline[large.ID] = w
	view.Frame()
	if _, ok := view.AccessByRole(ui.RoleSwitch, "启用 DFlash（"+large.Name+"）"); ok {
		t.Fatal("unsupported model offered a draft")
	}
	v.model.MLX.RuntimeReady = false
	tool.offline[m.ID] = v
	if s.hasOfflineComponents() {
		t.Fatal("manager should hide without any compatible runtime")
	}
}
