// [INPUT] Synthetic settings and direct-final records. No real service or secret.
// [OUTPUT] Dev visibility, one-use authorization, cancellation and manual-copy checks.
// [POS] History panel and its scoped post-stop route.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/textpolish"
)

func demoHost(t *testing.T) *shell {
	t.Helper()
	s := &shell{page: pageHistory, devPolish: newDevPolishPanel(developmentAppName, localRevisionExperimentBundleID, installHostEgressPolicy())}
	s.preferencesState.value.KeepDictationText = true
	// A pure layout test has no AppKit event loop.
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "text.bubble", size: settingsIconSize}: nil}
	store := speechTestSecrets{}
	s.devPolish.openStore = func() (secretstore.Store, error) { return store, nil }
	s.devPolish.path = filepath.Join(t.TempDir(), "text-polish.json")
	s.devPolish.model = devFlash
	t.Cleanup(func() { s.clearDevPolish(); privacy.SetDefaultPolicy(nil) })
	return s
}

func TestDevPolishIsolation(t *testing.T) {
	defaultID := polishServiceID(localRevisionExperimentBundleID, "")
	a, b := polishServiceID(localRevisionExperimentBundleID, "/tmp/one"), polishServiceID(localRevisionExperimentBundleID, "/tmp/two")
	if defaultID != "dev.mimac.app.dev.text-polish" || a == defaultID || b == defaultID || a == b || a != polishServiceID(localRevisionExperimentBundleID, "/tmp/one") {
		t.Fatal("incorrect credential scope")
	}
}

func TestDevPolishPanel(t *testing.T) {
	s := demoHost(t)
	scope := s.devPolish.scope
	if newDevPolishPanel("MiMac", localRevisionExperimentBundleID, scope) != nil ||
		newDevPolishPanel(developmentAppName, "dev.mimac.app", scope) != nil ||
		newDevPolishPanel(developmentAppName, localRevisionExperimentBundleID, nil) != nil {
		t.Fatal("unverified identity")
	}
	var scroll ui.ScrollState
	view := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 660, 630)
	click := func(label string) { t.Helper(); testutil.NoError(t, view.Click(label)); view.Frame() }
	click("插件配置…")
	if s.settingsModalID != devPolishModal {
		t.Fatal("shared settings shortcut")
	}
	modal := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, appAppearance(false, 0)) }, 600, 440)
	testutil.NoError(t, modal.Click("Pro"))
	s.devPolish.draft = "synthetic-token"
	modal.Frame()
	if strings.Contains(strings.Join(modal.Texts(), " "), "synthetic-token") {
		t.Fatal("plaintext credential")
	}
	finishPluginSave(t, s, false)
	view.Frame()
	p := s.manualPolish()
	if p == nil || p.model != devPro || s.devPolish.draft != "" || p.Snapshot().State != ManualPolishIdle {
		t.Fatal("configuration")
	}
	click("测试例句")
	v := p.Snapshot()
	if v.State != ManualPolishAwaitingConfirm || v.RawText != demoText || v.TargetHost != devPolishHost || !view.HasText(v.Risk) || !view.HasText("确认发送") {
		t.Fatal("missing preview", view.Texts())
	}
	click("插件配置…")
	finishPluginSave(t, s, true)
	view.Frame()
	if s.manualPolish() != nil || p.ConfirmAndRun(v.ReqSeq) || view.HasText("确认发送") {
		t.Fatal("stale confirmation")
	}
	click("插件配置…")
	s.devPolish.draft = "fake\nsecret"
	s.savePolishPlugin(false, nil)
	if s.toolError == "" || s.devPolish.saving {
		t.Fatal("injected credential")
	}
	s.dismissSettingsModal()
	if s.devPolish.draft != "" {
		t.Fatal("draft survived close")
	}
}

func finishPluginSave(t *testing.T, s *shell, remove bool) {
	t.Helper()
	done := make(chan func(), 1)
	s.savePolishPlugin(remove, func(f func()) { done <- f })
	if !s.modalSaving() {
		t.Fatal("expected pending keychain operation")
	}
	select {
	case finish := <-done:
		finish()
	case <-time.After(2 * time.Second):
		t.Fatal("save hung")
	}
	if s.settingsModalID != "" || s.toolError != "" {
		t.Fatal("save failed", s.toolError)
	}
}

// Seed a synthetic store without touching a user's Keychain.
func (s *shell) configureDevPolish() bool {
	d := s.devPolish
	if commitPolishSelection(d.path, d.openStore, d.model, d.draft, false) != nil {
		return false
	}
	d.draft = ""
	var err error
	d.saved, err = readPolishSelection(d.path)
	if err != nil {
		return false
	}
	s.bindDevPolish()
	return s.manualPolish() != nil
}

func TestPolishPluginSharedStorage(t *testing.T) {
	s := demoHost(t)
	d := s.devPolish
	s.page = pagePlugins
	view := ui.NewTester(func(c *ui.Context) { s.polishPluginCard(c, appAppearance(false, 0)) }, 390, 120)
	testutil.NoError(t, view.Click("配置DeepSeek"))
	if s.settingsModalID != devPolishModal {
		t.Fatal("wrong plugin")
	}
	d.draft = "only-in-credential-store"
	finishPluginSave(t, s, false)
	data, err := os.ReadFile(d.path)
	testutil.NoError(t, err)
	if strings.Contains(string(data), "only-in") || s.manualPolish() != nil || s.currentVoiceTool != "" {
		t.Fatal("secret or recognition side effect")
	}
	saved, err := readPolishSelection(d.path)
	testutil.NoError(t, err)
	if saved != devFlash {
		t.Fatal("model not persisted")
	}
	s.openSettingsModal(devPolishModal)
	if d.draft != "" {
		t.Fatal("prefilled secret")
	}
	d.model = devPro
	finishPluginSave(t, s, false)
	s.page = pageHistory
	s.bindDevPolish()
	p := s.manualPolish()
	if p == nil || p.model != devPro {
		t.Fatal("model not shared")
	}
	p.prepareDemo()
	v := p.Snapshot()
	opts, err := p.cloud.options(context.Background(), v)
	testutil.NoError(t, err)
	if opts.Client.Forwarded() != 0 {
		t.Fatal("preview sent")
	}
	s.openSettingsModal(devPolishModal)
	finishPluginSave(t, s, true)
	store, _ := d.openStore()
	if _, err = store.Get(devPolishHost); !errors.Is(err, secretstore.ErrNotFound) || p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("unlinked credential still in use")
	}
	if model, err := readPolishSelection(d.path); err != nil || model != "" {
		t.Fatal("still enabled")
	}
}

func TestDevPolishCredentialRollback(t *testing.T) {
	s := demoHost(t)
	d := s.devPolish
	store, _ := d.openStore()
	testutil.NoError(t, store.Set(devPolishHost, "prior"))
	testutil.NoError(t, os.Mkdir(d.path, 0700))
	for _, remove := range []bool{false, true} {
		if commitPolishSelection(d.path, d.openStore, devFlash, "replacement", remove) == nil {
			t.Fatal("accepted failed write")
		}
		key, err := store.Get(devPolishHost)
		if err != nil || key != "prior" {
			t.Fatal("rollback failed")
		}
	}
	testutil.NoError(t, store.Delete(devPolishHost))
	if commitPolishSelection(d.path, d.openStore, devPro, "key", false) == nil {
		t.Fatal("write failure hidden")
	}
	if _, err := store.Get(devPolishHost); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatal("orphaned secret")
	}
}

func TestDevPolishDemoAndHistorySeparation(t *testing.T) {
	s := demoHost(t)
	s.devPolish.draft = "synthetic-key"
	if !s.configureDevPolish() {
		t.Fatal("configuration")
	}
	p := s.manualPolish()
	p.prepareDemo()
	v := p.Snapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts, err := p.cloud.options(ctx, v)
	testutil.NoError(t, err)
	if opts.Client.Forwarded() != 0 || len(opts.Prefixes) != 1 || opts.Prefixes[0] != demoPrefix || !opts.ReceiverStopped || opts.Generation != v.ReqSeq {
		t.Fatal("demo plan")
	}
	one := textpolish.PostStopTurn{Round: 1}
	two := textpolish.PostStopTurn{Round: 2, Final: true}
	if _, err := opts.Authorize(ctx, two); err == nil {
		t.Fatal("out of order")
	}
	grant, err := opts.Authorize(ctx, one)
	testutil.NoError(t, err)
	if !grant.ExplicitlyAuthorized || grant.Phase != privacy.PhasePostStop || grant.Mode != textpolish.ModeManualConfirmOnly || len(grant.ScopedTerms) != 0 {
		t.Fatal("scope")
	}
	if _, err := opts.Authorize(ctx, one); err == nil {
		t.Fatal("replayed turn")
	}
	cancel()
	if _, err := opts.Authorize(context.Background(), two); err == nil || opts.CurrentGeneration() != 0 {
		t.Fatal("revoked")
	}
	v.RawText += "x"
	if _, err := p.cloud.options(context.Background(), v); err == nil {
		t.Fatal("changed demo")
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	testutil.NoError(t, store.Save(dictationhistory.Record{ID: "row", Transcript: demoText, TranscriptSource: dictationhistory.TranscriptSourceProvider}, nil))
	r, err := store.Get("row")
	testutil.NoError(t, err)
	row := historyRow(r)
	s.historyRows = []historyPanelEntry{row}
	v = p.PrepareConfirm(row)
	opts, err = p.cloud.options(context.Background(), v)
	testutil.NoError(t, err)
	if len(opts.Prefixes) != 0 || opts.Original != demoText || v.EntryID != "row" || !strings.Contains(v.Risk, "计费") {
		t.Fatal("history treated as example")
	}
	long := row
	long.Text = strings.Repeat("字", 1025)
	if got := p.PrepareConfirm(long); got.State != ManualPolishFailed || p.ConfirmAndRun(got.ReqSeq) {
		t.Fatal("oversized")
	}
	v = p.PrepareConfirm(row)
	s.historyRows[0].temporary = true
	if p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("temporary record")
	}
	s.historyRows[0] = row
	v = p.PrepareConfirm(row)
	s.preferencesState.value.KeepDictationText = false
	if p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("retention disabled")
	}
	p.prepareDemo()
	v = p.Snapshot()
	s.SetManualPolish(nil)
	if p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("revoked owner")
	}
}

func TestDevPolishRevokedRouteDoesNotDial(t *testing.T) {
	s := demoHost(t)
	s.devPolish.draft = "synthetic"
	if !s.configureDevPolish() {
		t.Fatal("configuration")
	}
	p := s.manualPolish()
	p.prepareDemo()
	v := p.Snapshot()
	privacy.SetDefaultPolicy(func() privacy.EgressPolicy { return privacy.EgressPolicy{StrictLocalOnly: true} })
	done := make(chan struct{}, 2)
	p.invalidate = func() { done <- struct{}{} }
	if !p.ConfirmAndRun(v.ReqSeq) || p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("one confirm")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("missing completion")
	}
	if got := p.Snapshot(); got.State != ManualPolishFailed || got.Candidate != "" || strings.Contains(got.Reason, "synthetic") {
		t.Fatal("invalid failure")
	}
	if !strings.Contains(devPolishFailure(textpolish.ErrCredential), "密钥") || strings.Contains(devPolishFailure(errors.New("synthetic")), "synthetic") {
		t.Fatal("unsafe error")
	}
}

func TestDevLanguageModelCategoryIsNotSpeech(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	s.pluginFilter = pluginCategoryCloud
	s.cloudProviderStatusesLoaded = true
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	s.navigationSymbols[symbolKey{name: "text.bubble", size: settingsIconSize}] = nil
	view := ui.NewTester(func(c *ui.Context) { s.pluginSettings(c, a) }, 660, 610)
	view.Frame()
	if view.HasText("DeepSeek") || !view.HasText("火山引擎") {
		t.Fatal("cloud speech must not include text models")
	}
	testutil.NoError(t, view.Click("语言模型"))
	view.Frame()
	if !view.HasText("DeepSeek") || view.HasText("火山引擎") || view.HasText("Apple 语音识别") {
		t.Fatal("language models must not list speech engines")
	}
	testutil.NoError(t, view.Click("配置DeepSeek"))
	if s.settingsModalID != devPolishModal || s.currentVoiceTool != "" {
		t.Fatal("wrong plugin or voice side effect")
	}
	s.dismissSettingsModal()
	testutil.NoError(t, view.Click("全部"))
	view.Frame()
	if !view.HasText("DeepSeek") {
		t.Fatal("missing from all plugins")
	}
	s.devPolish = nil
	view.Frame()
	if view.HasText("语言模型") || view.HasText("DeepSeek") {
		t.Fatal("unavailable plugin filter leaked")
	}
}

type failingPolishRestore struct{ speechTestSecrets }

func (s failingPolishRestore) Set(account, value string) error {
	if value == "prior" {
		return errors.New("fixture restore failed")
	}
	return s.speechTestSecrets.Set(account, value)
}

func TestDevPolishFailedRestoreDisablesPriorRoute(t *testing.T) {
	s := demoHost(t)
	d := s.devPolish
	store := failingPolishRestore{speechTestSecrets{devPolishHost: "prior"}}
	d.openStore = func() (secretstore.Store, error) { return store, nil }
	d.saved = devFlash
	s.bindDevPolish()
	testutil.NoError(t, os.Mkdir(d.path, 0700))
	s.openSettingsModal(devPolishModal)
	d.draft = "replacement"
	done := make(chan func(), 1)
	s.savePolishPlugin(false, func(f func()) { done <- f })
	select {
	case finish := <-done:
		finish()
	case <-time.After(2 * time.Second):
		t.Fatal("save hung")
	}
	if store.speechTestSecrets[devPolishHost] != "replacement" || s.toolError == "" {
		t.Fatal("fixture never reached failed restore")
	}
	if s.manualPolish() != nil || d.saved != "" || d.loadErr == nil {
		t.Fatal("old model attached to an unconfirmed credential after rollback failed")
	}
}

func TestDevPolishQuitWaitsForCredentialTransaction(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s := demoHost(t)
		d := s.devPolish
		if fail {
			testutil.NoError(t, os.Mkdir(d.path, 0700))
		}
		s.openSettingsModal(devPolishModal)
		d.draft = "synthetic"
		done := make(chan func(), 1)
		s.savePolishPlugin(false, func(f func()) { done <- f })
		prevented, resumed := 0, 0
		prevent := func() { prevented++ }
		quit := func() {
			if d.saving || d.resumeQuit != nil {
				t.Fatal("resumed before completion")
			}
			resumed++
		}
		if !s.deferPolishQuit(prevent, quit) || !s.deferPolishQuit(prevent, quit) || prevented != 2 || resumed != 0 {
			t.Fatal("quit bypassed saving gate")
		}
		select {
		case finish := <-done:
			finish()
		case <-time.After(2 * time.Second):
			t.Fatal("save hung")
		}
		if (s.toolError != "") != fail || resumed != 1 || s.deferPolishQuit(prevent, quit) {
			t.Fatal("wrong quit or save outcome")
		}
	}
}
