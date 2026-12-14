package main

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

func TestPluginActionsUseSelectedIMEForEnhancement(t *testing.T) {
	ime := &voiceTool{id: "ime", active: true, requiredInputSource: func(string) (string, bool) { return "ime", true }}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{ime, {id: appleSpeechToolID, active: true}}}}
	for _, id := range []string{"ime", appleSpeechToolID, ""} {
		host.currentVoiceTool = id
		if host.hasEnabledExternalIME() != (id == "ime") {
			t.Errorf("input enhancement visible for %q", id)
		}
	}
}

func TestPluginActionsAppleDownloadAndCancel(t *testing.T) {
	apple := &voiceTool{id: appleSpeechToolID, name: "Apple 语音识别", active: true, snapshot: voicetools.Snapshot{State: voicetools.ConfigMissing},
		prepareAssets: func(context.Context, voicetools.Locator) voicetools.Snapshot { return voicetools.Snapshot{} }}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{apple}}}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { host.appleSpeechCard(c, a) }, 360, 120)
	if _, ok := view.AccessByRole(ui.RoleSwitch, "启用"+apple.name); ok || !view.HasText("下载") {
		t.Fatalf("missing download action: %v", view.Texts())
	}
	apple.busy = true
	apple.preparingAssets = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	apple.cancel = cancel
	view.Frame()
	if err := view.Click("取消下载" + apple.name); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || !apple.busy || !apple.cancelRequested {
		t.Fatal("must await cancellation callback")
	}
}

func TestLocalTransferProgressDoesNotSelectOrBlockOtherCards(t *testing.T) {
	model := voicetools.ModelChoice{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B"}
	tool := &voiceTool{id: localASRToolID}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: "prior"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	job := &modelTransfer{cancel: cancel, percent: 34}
	host.modelTransfers = map[string]*modelTransfer{model.ID: job}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { host.localASRModelCard(c, a, tool, model) }, 340, 118)
	_, download := view.AccessByRole(ui.RoleButton, "下载"+model.Name)
	if view.HasText("使用") || download || !view.HasText("正在下载 · 34%") {
		t.Fatalf("transfer actions: %v", view.Texts())
	}
	if err := view.Click("取消下载" + model.Name); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || host.currentVoiceTool != "prior" || !job.cancelling {
		t.Fatal("cancel request lost or changed selection")
	}
	host.modelTransfers[model.ID] = &modelTransfer{percent: 12}
	host.finishModelTransfer(model.ID, job, context.Canceled)
	if host.modelTransfers[model.ID].percent != 12 {
		t.Fatal("stale completion replaced a newer transfer")
	}
}

func TestPluginActionsInactiveIMEFailedReadKeepsPriorVoice(t *testing.T) {
	prior := &voiceTool{id: "prior", active: true}
	ime := &voiceTool{id: "ime", active: true, kind: voiceInputMethod, sequence: 3}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{prior, ime}, currentVoiceTool: prior.id}}
	s.pendingCatalogUse = &pendingCatalogUse{tool: ime, sequence: 3, previous: prior.id}
	ime.snapshot.State = voicetools.NotFound
	s.finishCatalogUse(ime, 3)
	if s.pendingCatalogUse != nil || s.currentVoiceTool != prior.id {
		t.Fatal("missing IME must leave selected voice intact")
	}
}

func TestPluginModalStopsOnlyTheSelectedTool(t *testing.T) {
	a := &voiceTool{id: appleSpeechToolID, name: "Apple", active: true}
	b := &voiceTool{id: "ime", name: "Input", active: true}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{a, b}, currentVoiceTool: a.id}}
	if s.modalVoiceTool("apple-speech") != a || s.modalVoiceTool("tool/ime") != nil || s.modalVoiceTool(deviceConnectionModalID) != nil {
		t.Fatal("stop button must target the selected tool")
	}
}

func TestModelTransferLifecycleUsesOneJobAndKeepsPriorSelection(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	tool := &voiceTool{id: localASRToolID}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: "prior"}}
	id := "qwen3-asr-0-6b"
	queued := make(chan func(), 4)
	send := func(f func()) { queued <- f }
	run := func(ctx context.Context, path, key string, report func(localasr.DownloadProgress)) error {
		if path != root || key != id {
			t.Errorf("bad destination %q %q", path, key)
		}
		report(localasr.DownloadProgress{Percent: 40})
		<-ctx.Done()
		return ctx.Err()
	}
	host.startModelTransfer(id, run, send)
	first := host.modelTransfers[id]
	host.startModelTransfer(id, run, send)
	if first == nil || host.modelTransfers[id] != first {
		t.Fatal("duplicate job")
	}
	next := func() {
		select {
		case f := <-queued:
			f()
		case <-time.After(time.Second):
			t.Fatal("missing callback")
		}
	}
	next()
	if first.percent != 40 {
		t.Fatal("lost progress")
	}
	first.cancel()
	next()
	if host.currentVoiceTool != "prior" || tool.active || len(host.modelTransfers) != 0 {
		t.Fatal("cancel changed engine or leaked job")
	}
}

func TestRecommendedModelBadgeStaysBesideName(t *testing.T) {
	for _, size := range []int{-1, 0, 1} {
		s := &shell{}
		a := appAppearance(false, size)
		s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
		model := voicetools.ModelChoice{ID: "sherpa-parakeet-tdt-v3", Name: "Parakeet TDT 0.6B v3"}
		view := ui.NewTester(func(c *ui.Context) { s.localASRModelCard(c, a, &voiceTool{id: localASRToolID}, model) }, 329, 100)
		badge, ok := view.AccessByRole(ui.RoleStatus, "推荐")
		info, infoOK := view.AccessByRole(ui.RoleButton, "查看"+model.Name+"详情")
		if !ok || !infoOK || badge.Bounds.Y >= info.Bounds.Y+info.Bounds.H || badge.Bounds.Y+badge.Bounds.H <= info.Bounds.Y || badge.Bounds.X+badge.Bounds.W > info.Bounds.X {
			t.Errorf("size %d expected the recommendation next to the name before the details button", size)
		}
	}
}

func TestCloseWindowShortcutDismissesOnlyPluginDetails(t *testing.T) {
	s := &shell{settingsState: settingsState{pageHistoryStack: pageHistoryStack{page: pageAbout}, settingsModalID: "apple-speech"}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	view.Key(ui.Cmd, ui.KeyW)
	view.Frame()
	if s.settingsModalID != "" || s.page != pageAbout {
		t.Fatal("closing the sheet discarded workspace context")
	}
}

func TestFailedTransferDoesNotBlockManualRecovery(t *testing.T) {
	model := voicetools.ModelChoice{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B", Ready: true, Installed: true}
	tool := &voiceTool{id: localASRToolID, active: true}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}}
	host.modelTransfers = map[string]*modelTransfer{model.ID: {failed: true}}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { host.localASRModelCard(c, a, tool, model) }, 340, 118)
	if _, ok := view.AccessByRole(ui.RoleButton, "使用"+model.Name); !ok {
		t.Fatal("a repaired installation was obscured by a stale transfer error")
	}
}

func TestShutdownCancelsInactiveCatalogInspection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tool := &voiceTool{id: localASRToolID, busy: true, cancel: cancel}
	host := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}}
	host.cancelModelTransfers()
	if ctx.Err() == nil {
		t.Fatal("catalog inspection survived shutdown")
	}
}

func TestModelRemovalLocksOnlyItsOwnCard(t *testing.T) {
	model := voicetools.ModelChoice{ID: "whisper-tiny", Name: "Whisper tiny", Ready: true, Installed: true}
	host := &shell{}
	tool := &voiceTool{id: localASRToolID}
	host.modelTransfers = map[string]*modelTransfer{model.ID: {removing: true, percent: -1}}
	a := appAppearance(false, 0)
	host.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { host.localASRModelCard(c, a, tool, model) }, 340, 118)
	if !view.HasText("正在移到废纸篓") || view.HasText("使用") || view.HasText("取消") {
		t.Fatalf("unexpected actions while removing an asset: %v", view.Texts())
	}
	host.finishModelTransfer(model.ID, host.modelTransfers[model.ID], context.DeadlineExceeded)
	if len(host.modelTransfers) != 0 || host.toolError == "" {
		t.Fatal("removal failure must not turn into a download retry")
	}
}
