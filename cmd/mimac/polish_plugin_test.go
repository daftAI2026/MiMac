// [INPUT] Synthetic settings and direct-final records. No real service or secret.
// [OUTPUT] Release visibility, one-use authorization, cancellation and manual-copy checks.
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

const deepSeekModal = languageModalPrefix + "deepseek"

func demoHost(t *testing.T) *shell {
	t.Helper()
	s := &shell{page: pageHistory, languageModels: newLanguagePanel(developmentAppName, localRevisionExperimentBundleID, installHostEgressPolicy())}
	s.preferencesState.value.KeepDictationText = true
	// A pure layout test has no AppKit event loop.
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	store := speechTestSecrets{}
	s.languageModels.openStore = func() (secretstore.Store, error) { return store, nil }
	s.languageModels.path = filepath.Join(t.TempDir(), "text-polish.json")
	s.languageModels.model = deepSeekFlash
	t.Cleanup(func() { s.clearLanguagePolish(); privacy.SetDefaultPolicy(nil) })
	return s
}

func TestLanguagePolishIsolation(t *testing.T) {
	defaultID := polishServiceID(localRevisionExperimentBundleID, "")
	a, b := polishServiceID(localRevisionExperimentBundleID, "/tmp/one"), polishServiceID(localRevisionExperimentBundleID, "/tmp/two")
	if defaultID != "dev.mimac.app.dev.text-polish" || a == defaultID || b == defaultID || a == b || a != polishServiceID(localRevisionExperimentBundleID, "/tmp/one") {
		t.Fatal("incorrect credential scope")
	}
}

func TestLanguagePolishPanel(t *testing.T) {
	s := demoHost(t)
	scope := s.languageModels.scope
	if newLanguagePanel("MiMac", localRevisionExperimentBundleID, scope) != nil ||
		newLanguagePanel(developmentAppName, "dev.mimac.app", scope) != nil ||
		newLanguagePanel(developmentAppName, localRevisionExperimentBundleID, nil) != nil {
		t.Fatal("unverified identity")
	}
	if newLanguagePanel("MiMac", "dev.mimac.app", scope) == nil {
		t.Fatal("missing release plugin")
	}
	s.page = pagePlugins
	for _, provider := range languageProviders {
		s.openSettingsModal(provider.modal())
		modal := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, appAppearance(false, 0)) }, 600, 440)
		d := s.languageModels
		d.draft = "synthetic-token"
		modal.Frame()
		if strings.Contains(strings.Join(modal.Texts(), " "), "synthetic-token") || s.settingsModalContent(nil, appAppearance(false, 0), provider.modal()).artwork != provider.artwork {
			t.Fatal("incorrect artwork or exposed secret")
		}
		hint := s.settingsModalContent(nil, appAppearance(false, 0), provider.modal()).footer().testHint
		if !strings.Contains(hint, demoText) || !strings.Contains(hint, provider.host) || !modal.HasText("测试连接") || strings.Contains(strings.Join(modal.Texts(), ""), demoText) {
			t.Fatal("missing sample disclosure")
		}
		// Prepare only: never submit even a synthetic credential to a real service.
		s.prepareLanguageTest()
		modal.Frame()
		p := d.probe
		if p == nil || s.manualPolish() != nil {
			t.Fatal("no sheet confirmation or leaked history control")
		}
		v := p.Snapshot()
		if v.State != ManualPolishAwaitingConfirm || v.RawText != demoText || v.TargetHost != provider.host || modal.HasText("确认发送") || !modal.HasText("保存") {
			t.Fatal("missing test preview", modal.Texts())
		}
		if _, err := os.Stat(d.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("probe persisted the draft")
		}
		testutil.NoError(t, modal.Click("取消测试"))
		if d.probe != nil || p.ConfirmAndRun(v.ReqSeq) {
			t.Fatal("old test still live")
		}
		s.dismissSettingsModal()
		if d.draft != "" {
			t.Fatal("retained unsaved credential")
		}
	}
	s.openSettingsModal(deepSeekModal)
	s.languageModels.draft = "fake\nsecret"
	s.savePolishPlugin(false, func(func()) { t.Error("should not save") })
	if s.toolError == "" || s.languageModels.saving {
		t.Fatal("injected credential")
	}
	s.dismissSettingsModal()
	if s.languageModels.draft != "" {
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
func (s *shell) configureLanguagePolish() bool {
	d := s.languageModels
	p := languageProviderFor("deepseek")
	next, err := d.selection.edit(p, d.model, false, false)
	if err != nil || commitLanguageSelection(d.path, d.openStore, next, p, d.draft, false) != nil {
		return false
	}
	d.draft = ""
	d.selection, err = readLanguageSelection(d.path)
	if err != nil {
		return false
	}
	s.bindLanguagePolish()
	return s.manualPolish() != nil
}
func probeTest(t *testing.T, s *shell) *ManualPolishController {
	t.Helper()
	s.openSettingsModal(deepSeekModal)
	s.prepareLanguageTest()
	if s.languageModels.probe == nil {
		t.Fatal("probe unavailable")
	}
	return s.languageModels.probe
}

func TestPolishPluginSharedStorage(t *testing.T) {
	s := demoHost(t)
	d := s.languageModels
	s.page = pagePlugins
	view := ui.NewTester(func(c *ui.Context) { s.languagePluginCard(c, appAppearance(false, 0), languageProviderFor("deepseek")) }, 390, 120)
	testutil.NoError(t, view.Click("配置DeepSeek语言模型"))
	if s.settingsModalID != deepSeekModal {
		t.Fatal("wrong plugin")
	}
	d.draft = "only-in-credential-store"
	finishPluginSave(t, s, false)
	data, err := os.ReadFile(d.path)
	testutil.NoError(t, err)
	if strings.Contains(string(data), "only-in") || s.manualPolish() != nil || s.currentVoiceTool != "" {
		t.Fatal("secret or recognition side effect")
	}
	saved, err := readLanguageSelection(d.path)
	testutil.NoError(t, err)
	if saved.Models["deepseek"] != deepSeekFlash {
		t.Fatal("model not persisted")
	}
	s.openSettingsModal(deepSeekModal)
	if d.draft != "" {
		t.Fatal("prefilled secret")
	}
	d.model = deepSeekPro
	finishPluginSave(t, s, false)
	s.page = pageHistory
	s.bindLanguagePolish()
	p := s.manualPolish()
	if p == nil || p.model != deepSeekPro {
		t.Fatal("model not shared")
	}
	p = probeTest(t, s)
	v := p.Snapshot()
	opts, err := p.cloud.options(context.Background(), v)
	testutil.NoError(t, err)
	if opts.Client.Forwarded() != 0 {
		t.Fatal("preview sent")
	}
	s.languageModels.cancelProbe()
	finishPluginSave(t, s, true)
	store, _ := d.openStore()
	if _, err = store.Get(deepSeekHost); !errors.Is(err, secretstore.ErrNotFound) || p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("unlinked credential still in use")
	}
	if model, err := readLanguageSelection(d.path); err != nil || model.Active != "" || len(model.Models) != 0 {
		t.Fatal("still enabled")
	}
}

func TestLanguagePolishCredentialRollback(t *testing.T) {
	s := demoHost(t)
	d := s.languageModels
	store, _ := d.openStore()
	testutil.NoError(t, store.Set(deepSeekHost, "prior"))
	testutil.NoError(t, os.Mkdir(d.path, 0700))
	provider := languageProviderFor("deepseek")
	for _, remove := range []bool{false, true} {
		next, _ := d.selection.edit(provider, deepSeekFlash, remove, false)
		if commitLanguageSelection(d.path, d.openStore, next, provider, "replacement", remove) == nil {
			t.Fatal("accepted failed write")
		}
		key, err := store.Get(deepSeekHost)
		if err != nil || key != "prior" {
			t.Fatal("rollback failed")
		}
	}
	testutil.NoError(t, store.Delete(deepSeekHost))
	next, _ := d.selection.edit(provider, deepSeekPro, false, false)
	if commitLanguageSelection(d.path, d.openStore, next, provider, "key", false) == nil {
		t.Fatal("write failure hidden")
	}
	if _, err := store.Get(deepSeekHost); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatal("orphaned secret")
	}
}

func TestLanguagePolishDemoAndHistorySeparation(t *testing.T) {
	s := demoHost(t)
	s.languageModels.draft = "synthetic-key"
	if !s.configureLanguagePolish() {
		t.Fatal("configuration")
	}
	p := s.manualPolish()
	p = probeTest(t, s)
	v := p.Snapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts, err := p.cloud.options(ctx, v)
	testutil.NoError(t, err)
	if opts.Client.Forwarded() != 0 || len(opts.Prefixes) != 0 || !opts.ReceiverStopped || opts.Generation != v.ReqSeq {
		t.Fatal("demo plan")
	}
	one := textpolish.PostStopTurn{Round: 1, Final: true}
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
	s.dismissSettingsModal()
	p = s.manualPolish()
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
	s.preferencesState.value.KeepDictationText = true
	s.historyRows[0] = row
	v = p.PrepareConfirm(row)
	s.SetManualPolish(nil)
	if p.ConfirmAndRun(v.ReqSeq) {
		t.Fatal("revoked owner")
	}
}

func TestLanguagePolishRevokedRouteDoesNotDial(t *testing.T) {
	s := demoHost(t)
	s.languageModels.draft = "synthetic"
	if !s.configureLanguagePolish() {
		t.Fatal("configuration")
	}
	p := s.manualPolish()
	p = probeTest(t, s)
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
	if !strings.Contains(languageFailure(textpolish.ErrCredential), "密钥") || strings.Contains(languageFailure(errors.New("synthetic")), "synthetic") {
		t.Fatal("unsafe error")
	}
}

func TestLanguageModelCategoryIsNotSpeech(t *testing.T) {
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
	testutil.NoError(t, view.Click("配置DeepSeek语言模型"))
	if s.settingsModalID != deepSeekModal || s.currentVoiceTool != "" {
		t.Fatal("wrong plugin or voice side effect")
	}
	s.dismissSettingsModal()
	testutil.NoError(t, view.Click("全部"))
	view.Frame()
	if !view.HasText("DeepSeek") {
		t.Fatal("missing from all plugins")
	}
	s.languageModels = nil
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

func TestLanguagePolishFailedRestoreDisablesPriorRoute(t *testing.T) {
	s := demoHost(t)
	d := s.languageModels
	store := failingPolishRestore{speechTestSecrets{deepSeekHost: "prior"}}
	d.openStore = func() (secretstore.Store, error) { return store, nil }
	d.selection, _ = d.selection.edit(languageProviderFor("deepseek"), deepSeekFlash, false, false)
	s.bindLanguagePolish()
	testutil.NoError(t, os.Mkdir(d.path, 0700))
	s.openSettingsModal(deepSeekModal)
	d.draft = "replacement"
	done := make(chan func(), 1)
	s.savePolishPlugin(false, func(f func()) { done <- f })
	select {
	case finish := <-done:
		finish()
	case <-time.After(2 * time.Second):
		t.Fatal("save hung")
	}
	if store.speechTestSecrets[deepSeekHost] != "replacement" || s.toolError == "" {
		t.Fatal("fixture never reached failed restore")
	}
	if s.manualPolish() != nil || d.selection.Active != "" || d.loadErr == nil {
		t.Fatal("old model attached to an unconfirmed credential after rollback failed")
	}
}

func TestLanguagePolishQuitWaitsForCredentialTransaction(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s := demoHost(t)
		d := s.languageModels
		if fail {
			testutil.NoError(t, os.Mkdir(d.path, 0700))
		}
		s.openSettingsModal(deepSeekModal)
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

func TestHistoryDoesNotAdvertiseLanguagePlugins(t *testing.T) {
	s := demoHost(t)
	var scroll ui.ScrollState
	view := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 660, 620)
	fresh := func() {
		view.Frame()
		for _, label := range []string{"DeepSeek 润色 · 实验", "插件配置…", "测试例句", "语言模型", "确认发送"} {
			if view.HasText(label) {
				t.Fatalf("history leaked plugin controls: %s", label)
			}
		}
	}
	fresh()
	s.languageModels.draft = "fake"
	if !s.configureLanguagePolish() {
		t.Fatal("configure")
	}
	fresh()
}

func TestLanguageProvidersStayIndependent(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	store, _ := d.openStore()
	for i, p := range languageProviders {
		s.openSettingsModal(p.modal())
		if d.editing != p || d.model != p.models[0] || d.draft != "" || providerArtwork(p.artwork) == nil {
			t.Fatalf("wrong defaults or brand for %s", p.id)
		}
		d.model = p.models[1]
		d.draft = "fixture-" + p.id
		finishPluginSave(t, s, false)
		loaded, err := readLanguageSelection(d.path)
		testutil.NoError(t, err)
		if len(loaded.Models) != i+1 || loaded.Active != "deepseek" || loaded.Models[p.id] != p.models[1] {
			t.Fatalf("wrong model or implicit provider switch for %s", p.id)
		}
		raw, err := os.ReadFile(d.path)
		testutil.NoError(t, err)
		if strings.Contains(string(raw), "fixture-") {
			t.Fatal("key persisted")
		}
	}
	for _, p := range languageProviders {
		key, err := store.Get(p.host)
		if err != nil || key != "fixture-"+p.id {
			t.Fatal("credential cross-talk")
		}
		done := make(chan func(), 1)
		s.updateLanguagePlugin(p, p.models[1], "", false, true, func(f func()) { done <- f })
		select {
		case finish := <-done:
			finish()
		case <-time.After(time.Second):
			t.Fatal("selection hung")
		}
		s.page = pageHistory
		s.bindLanguagePolish()
		current := s.manualPolish()
		if current == nil || current.host != p.host || current.model != p.models[1] || s.currentVoiceTool != "" {
			t.Fatal("selection mismatch")
		}
		current.prepareDemo()
		if current.Snapshot().State != ManualPolishIdle {
			t.Fatal("history must never accept probe")
		}
		s.clearLanguagePolish()
		s.page = pagePlugins
	}
	last := languageProviders[len(languageProviders)-1]
	s.openSettingsModal(last.modal())
	finishPluginSave(t, s, true)
	if d.selection.Active != "" || len(d.selection.Models) != len(languageProviders)-1 {
		t.Fatal("removal changed other providers or fell back")
	}
	if _, err := store.Get(last.host); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatal("removed credential still present")
	}
	s.page = pageHistory
	s.bindLanguagePolish()
	if s.manualPolish() != nil {
		t.Fatal("implicit provider fallback")
	}
}
func TestLanguageLegacyAndInvalidProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "text-polish.json")
	for _, body := range []string{`{"model":"deepseek-flash"}`, `{"model":""}`} {
		testutil.NoError(t, os.WriteFile(path, []byte(body), 0600))
		c, err := readLanguageSelection(path)
		testutil.NoError(t, err)
		if (c.Active == "deepseek") != strings.Contains(body, "flash") {
			t.Fatal("legacy binding")
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != body {
			t.Fatal("read migrated file")
		}
	}
	for _, body := range []string{`{"active":"openai","models":{"deepseek":"deepseek-flash"}}`, `{"active":"deepseek","models":{"deepseek":"gpt-5.4-mini"}}`, `{"model":"unknown"}`, `{"model":"deepseek-flash","endpoint":"other"}`} {
		testutil.NoError(t, os.WriteFile(path, []byte(body), 0600))
		if _, err := readLanguageSelection(path); err == nil {
			t.Fatal("invalid or redirected model selection")
		}
	}
}
