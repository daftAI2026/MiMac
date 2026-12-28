// [INPUT] Packaged identity, shared plugin selection, explicit preview.
// [OUTPUT] Post-stop text only, never automatic editor or history writes.
// [POS] Uses the existing history controller, host egress ceiling and per-turn checks.
package main

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo"

	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/textpolish"
)

const (
	// Not a valid persisted record ID. Never infer demo consent from text equality.
	demoEntry = ":language-probe:"
	demoText  = "今天下午三点开会。请带上会议资料"
)

func newLanguagePanel(name, bundleID string, scope *privacy.PostStopScope) *languagePanel {
	if scope == nil || !((name == developmentAppName && bundleID == localRevisionExperimentBundleID) || (name == "MiMac" && bundleID == "dev.mimac.app")) {
		return nil
	}
	return &languagePanel{scope: scope, openStore: polishStore(bundleID, "")}
}

// A route is immutable, belongs to one controller and cannot select an ASR key,
// alternate endpoint, fallback provider, glossary, or pre-stop phase.
type languageRoute struct {
	scope     *privacy.PostStopScope
	model     string
	provider  languageProvider
	probe     bool
	draftKey  string
	openStore polishStoreOpener
}

func (s *shell) bindLanguagePolish() {
	d := s.languageModels
	if d == nil || s.page != pageHistory || s.closing || s.localRevision != nil || d.saving || s.manualPolish() != nil {
		return
	}
	provider := d.selection.provider(d.selection.Active)
	model := d.selection.Models[provider.id]
	if !provider.accepts(model) {
		return
	}
	p := &ManualPolishController{host: provider.target(), model: model, cloud: &languageRoute{scope: d.scope, provider: provider, model: model, openStore: d.openStore}}
	p.eligible = func(id string, rev dictationhistory.Revision) bool {
		if s.closing || s.page != pageHistory || s.manualPolish() != p {
			return false
		}
		return s.eligibleHistoryRevision(id, rev)
	}
	s.SetManualPolish(p)
}

func (s *shell) clearLanguagePolish() {
	if d := s.languageModels; d != nil {
		d.cancelProbe()
		d.resetCatalog()
		d.draft = ""
		d.revealKey = false
		if p := s.manualPolish(); p != nil && p.cloud != nil {
			s.SetManualPolish(nil)
		}
	}
}

func (p *ManualPolishController) prepareDemo() {
	if p.cloud == nil || !p.cloud.probe {
		return
	}
	p.PrepareConfirm(historyPanelEntry{ID: demoEntry, Text: demoText, TranscriptSource: "内置例句"})
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view.EntryID == demoEntry {
		p.view.Risk = "仅发送一次内置例句，可能计费，不发送听写记录。"
		if p.cloud.provider.local() {
			p.view.Risk = "仅发送内置例句到所选本机接口。服务可能转发到云端，请核对服务设置。"
		}
	}
}

func (r *languageRoute) run(ctx context.Context, v ManualPolishPreview) (textpolish.Response, error) {
	// The main thread cancels this exact context when the row, page, press or
	// controller changes. No background reads of mutable window state.
	opts, err := r.options(ctx, v)
	if err != nil {
		return textpolish.Response{}, err
	}
	if r.provider.local() {
		return opts.Client.Polish(ctx, textpolish.Request{RawText: v.RawText, Mode: textpolish.ModeManualConfirmOnly, ExplicitlyAuthorized: true})
	}
	return textpolish.PolishPostStop(ctx, opts)
}

func (r *languageRoute) options(ctx context.Context, v ManualPolishPreview) (textpolish.PostStopOptions, error) {
	var opts textpolish.PostStopOptions
	if v.State != ManualPolishAwaitingConfirm || v.ReqSeq == 0 || v.TargetHost != r.provider.target() || v.Model != r.model || v.EntryID == "" || r.scope == nil || ctx.Err() != nil {
		return opts, privacy.ErrEgressDenied
	}
	if v.EntryID == demoEntry {
		if !r.probe || v.RawText != demoText {
			return opts, privacy.ErrEgressDenied
		}
	} else if r.probe || r.draftKey != "" || v.storeRevision.Matches(dictationhistory.Revision{}) {
		return opts, privacy.ErrEgressDenied
	}
	if !r.provider.accepts(r.model) {
		return opts, privacy.ErrEgressDenied
	}
	cfg, err := r.clientConfig(ctx, false)
	if err != nil {
		return opts, err
	}
	client, err := textpolish.NewClient(cfg)
	if err != nil {
		return opts, err
	}
	opts.Client, opts.Original, opts.ReceiverStopped = client, v.RawText, true
	opts.Generation = v.ReqSeq
	opts.CurrentGeneration = func() uint64 {
		if ctx.Err() != nil {
			return 0
		}
		return v.ReqSeq
	}
	// A settings sample and a confirmed history row each authorize exactly one request.
	next, last := 1, 1+len(opts.Prefixes)
	opts.Authorize = func(turnCtx context.Context, turn textpolish.PostStopTurn) (textpolish.TurnAuthorization, error) {
		if ctx.Err() != nil || turnCtx.Err() != nil || turn.Round != next || next > last || turn.Final != (next == last) {
			return textpolish.TurnAuthorization{}, privacy.ErrEgressDenied
		}
		next++
		return textpolish.TurnAuthorization{Mode: textpolish.ModeManualConfirmOnly, ExplicitlyAuthorized: true, Phase: privacy.PhasePostStop}, nil
	}
	return opts, nil
}

// A catalog load and a confirmed request use the same destination and credential
// lookup. The catalog never sees a history row or a request payload.
func (r *languageRoute) clientConfig(ctx context.Context, catalog bool) (textpolish.Config, error) {
	var cfg textpolish.Config
	p := r.provider
	if !p.registered() || r.scope == nil || ctx.Err() != nil {
		return cfg, privacy.ErrEgressDenied
	}
	policy := func() privacy.EgressPolicy {
		return privacy.EgressPolicy{PostStopScope: r.scope, AllowCloudTextPolish: !catalog && ctx.Err() == nil, AllowCatalogProbe: catalog && ctx.Err() == nil}
	}
	if !p.local() {
		purpose, phase := privacy.PurposeCloudTextPolish, privacy.PhasePostStop
		if catalog {
			purpose, phase = privacy.PurposeCatalogProbe, privacy.PhaseUserInitiated
		}
		if err := privacy.CurrentPolicy(policy).Check(purpose, phase); err != nil {
			return cfg, err
		}
	}
	key := r.draftKey
	if key == "" && p.allowsKey() && r.openStore != nil {
		store, err := r.openStore()
		if err != nil || store == nil {
			return cfg, errPolishCredential
		}
		key, err = store.Get(p.account())
		if err != nil && !(p.local() && errors.Is(err, secretstore.ErrNotFound)) {
			return cfg, errPolishCredential
		}
	}
	if key != "" && (!p.allowsKey() || !validPolishKey(key)) || key == "" && !p.local() {
		return cfg, errPolishCredential
	}
	if ctx.Err() != nil {
		return cfg, ctx.Err()
	}
	return textpolish.Config{Endpoint: p.endpoint(), Model: r.model, CustomProtocol: p.connection.Protocol, APIKey: key, Phase: privacy.PhasePostStop, Policy: policy, AllowLoopbackHTTP: p.local()}, nil
}

func languageFailure(err error) string {
	switch {
	case errors.Is(err, errPolishCredential):
		return "无法从钥匙串读取密钥，请在插件中重新配置。"
	case errors.Is(err, textpolish.ErrCredential):
		return "密钥或模型权限无效。请检查插件配置。"
	case errors.Is(err, textpolish.ErrBalance):
		return "账户余额不足。"
	case errors.Is(err, textpolish.ErrRateLimit):
		return "请求过于频繁，请稍后再试。"
	case errors.Is(err, privacy.ErrEgressDenied), errors.Is(err, privacy.ErrLocalOnlyBlocked):
		return "当前网络授权不允许发送。"
	}
	return "未收到可用结果。请核对网络、密钥和模型。不会自动重试。"
}

func (d *languagePanel) probeBusy() bool {
	if d.probe == nil {
		return false
	}
	st := d.probe.Snapshot().State
	return st == ManualPolishAwaitingConfirm || st == ManualPolishRunning
}

// The main thread owns the edited fields. Drop stale options and retire any
// in-flight example when its connection, model or credential changes.
func (d *languagePanel) reconcileLanguageDraft() {
	if d.catalog.owner.id != "" && !d.catalogMatches() {
		d.resetCatalog()
	}
	if p := d.probe; p != nil {
		r := p.cloud
		if r == nil || r.provider != d.resolved() || r.model != d.model || r.draftKey != strings.TrimSpace(d.draft) {
			d.cancelProbe()
			d.receipt = languageTestReceipt{}
		}
	}
}

// The test is sheet-owned, never registered as a history or dictation consumer.
func (s *shell) testLanguageConnection() {
	if test := s.prepareLanguageTest(); test != nil {
		test.ConfirmAndRun(test.Snapshot().ReqSeq)
		s.invalidateSettingsModal()
	}
}

func (s *shell) prepareLanguageTest() *ManualPolishController {
	d := s.languageModels
	if d == nil || d.saving || d.probeBusy() || d.confirmRemove || d.catalog.cancel != nil || s.closing || s.settingsModalID != d.editing.modal() || !d.resolved().accepts(d.model) {
		return nil
	}
	key := strings.TrimSpace(d.draft)
	if !d.keyReady(d.resolved()) {
		return nil
	}
	r := &languageRoute{scope: d.scope, model: d.model, provider: d.resolved(), openStore: d.credentialReader(), probe: true, draftKey: key}
	p := &ManualPolishController{host: r.provider.target(), model: r.model, cloud: r}
	p.eligible = func(id string, rev dictationhistory.Revision) bool {
		return !s.closing && s.languageModels == d && d.probe == p && s.settingsModalID == d.editing.modal() && d.model == r.model && d.resolved() == r.provider && strings.TrimSpace(d.draft) == r.draftKey && id == demoEntry && rev.Matches(dictationhistory.Revision{})
	}
	if sh := s.sheet; sh != nil && sh.window != nil {
		p.invalidate = func() {
			mygo.RunOnMain(func() {
				if s.sheet == sh && d.probe == p {
					s.invalidateSettingsModal()
				}
			})
		}
	}
	s.toolError = ""
	d.cancelProbe()
	d.catalog.message = ""
	d.revealKey = false
	d.receipt = languageTestReceipt{}
	if r.draftKey == "" && r.model == d.selection.Models[r.provider.id] && r.provider == d.selection.provider(r.provider.id) {
		d.setTested(r.provider.id, false)
	}
	d.probe = p
	p.prepareDemo()
	return p
}
