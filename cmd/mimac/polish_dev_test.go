// [INPUT] Synthetic settings and direct-final records. No real service or secret.
// [OUTPUT] Dev visibility, one-use authorization, cancellation and manual-copy checks.
// [POS] History panel and its scoped post-stop route.
package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/textpolish"
)

func demoHost(t *testing.T) *shell {
	t.Helper()
	s := &shell{page: pageHistory, devPolish: newDevPolishPanel(developmentAppName, localRevisionExperimentBundleID, installHostEgressPolicy())}
	s.preferencesState.value.KeepDictationText = true
	t.Cleanup(func() { s.clearDevPolish(); privacy.SetDefaultPolicy(nil) })
	return s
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
	click("配置")
	click("Pro")
	s.devPolish.draft = "synthetic-token"
	view.Frame()
	if strings.Contains(strings.Join(view.Texts(), " "), "synthetic-token") {
		t.Fatal("plaintext credential")
	}
	click("本页使用")
	p := s.manualPolish()
	if p == nil || p.model != devPro || s.devPolish.draft != "" || p.Snapshot().State != ManualPolishIdle {
		t.Fatal("configuration")
	}
	click("测试例句")
	v := p.Snapshot()
	if v.State != ManualPolishAwaitingConfirm || v.RawText != demoText || v.TargetHost != devPolishHost || !view.HasText(v.Risk) || !view.HasText("确认发送") {
		t.Fatal("missing preview", view.Texts())
	}
	click("清除密钥")
	if s.manualPolish() != nil || p.ConfirmAndRun(v.ReqSeq) || view.HasText("确认发送") {
		t.Fatal("stale confirmation")
	}
	click("配置")
	s.devPolish.draft = "fake\nsecret"
	if s.configureDevPolish() {
		t.Fatal("injected credential")
	}
	s.closeHistoryPage()
	if s.devPolish.draft != "" || s.devPolish.expanded {
		t.Fatal("draft survived close")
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
