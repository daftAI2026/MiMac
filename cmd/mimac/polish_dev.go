// [INPUT] Exact packaged Dev identity, shared plugin selection, explicit preview.
// [OUTPUT] Post-stop text only, never automatic editor or history writes.
// [POS] Uses the existing history controller, host egress ceiling and per-turn checks.
package main

import (
	"context"
	"errors"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/textpolish"
)

const (
	devPolishHost = "api.deepseek.com"
	devFlash      = "deepseek-flash"
	devPro        = "deepseek-v4-pro"
	// Not a valid persisted record ID. Never infer demo consent from text equality.
	demoEntry  = ":dev-example:"
	demoPrefix = "今天下午三点开会。"
	demoText   = demoPrefix + "请带上会议资料"
)

func newDevPolishPanel(name, bundleID string, scope *privacy.PostStopScope) *devPolishPanel {
	if name != developmentAppName || bundleID != localRevisionExperimentBundleID || scope == nil {
		return nil
	}
	return &devPolishPanel{scope: scope, openStore: polishStore(bundleID, "")}
}

// A route is immutable, belongs to one controller and cannot select an ASR key,
// alternate endpoint, fallback provider, glossary, or pre-stop phase.
type devPolishRoute struct {
	scope     *privacy.PostStopScope
	model     string
	openStore polishStoreOpener
}

func (s *shell) bindDevPolish() {
	d := s.devPolish
	if d == nil || s.page != pageHistory || s.closing || s.localRevision != nil || d.saving || !validPolishModel(d.saved) || s.manualPolish() != nil {
		return
	}
	p := &ManualPolishController{host: devPolishHost, model: d.saved, cloud: &devPolishRoute{scope: d.scope, model: d.saved, openStore: d.openStore}}
	p.eligible = func(id string, rev dictationhistory.Revision) bool {
		if s.closing || s.page != pageHistory || s.manualPolish() != p {
			return false
		}
		if id == demoEntry {
			return rev.Matches(dictationhistory.Revision{})
		}
		return s.eligibleHistoryRevision(id, rev)
	}
	s.SetManualPolish(p)
}

func (s *shell) clearDevPolish() {
	if d := s.devPolish; d != nil {
		d.draft = ""
		if p := s.manualPolish(); p != nil && p.cloud != nil {
			s.SetManualPolish(nil)
		}
	}
}

func (p *ManualPolishController) prepareDemo() {
	if p.cloud == nil {
		return
	}
	p.PrepareConfirm(historyPanelEntry{ID: demoEntry, Text: demoText, TranscriptSource: "内置例句"})
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view.EntryID == demoEntry {
		p.view.Risk = "仅发送内置例句，分两次请求。第二次携带上轮原文和回复。可能计费，不发送听写记录。"
	}
}

func (r *devPolishRoute) run(ctx context.Context, v ManualPolishPreview) (textpolish.Response, error) {
	// The main thread cancels this exact context when the row, page, press or
	// controller changes. No background reads of mutable window state.
	opts, err := r.options(ctx, v)
	if err != nil {
		return textpolish.Response{}, err
	}
	return textpolish.PolishPostStop(ctx, opts)
}

func (r *devPolishRoute) options(ctx context.Context, v ManualPolishPreview) (textpolish.PostStopOptions, error) {
	var opts textpolish.PostStopOptions
	if v.State != ManualPolishAwaitingConfirm || v.ReqSeq == 0 || v.TargetHost != devPolishHost || v.Model != r.model || v.EntryID == "" || r.scope == nil || ctx.Err() != nil {
		return opts, privacy.ErrEgressDenied
	}
	if v.EntryID == demoEntry {
		if v.RawText != demoText {
			return opts, privacy.ErrEgressDenied
		}
		opts.Prefixes = []string{demoPrefix}
	} else if v.storeRevision.Matches(dictationhistory.Revision{}) {
		return opts, privacy.ErrEgressDenied
	}
	if !validPolishModel(r.model) || r.openStore == nil {
		return opts, privacy.ErrEgressDenied
	}
	policy := func() privacy.EgressPolicy {
		return privacy.EgressPolicy{PostStopScope: r.scope, AllowCloudTextPolish: ctx.Err() == nil}
	}
	if err := privacy.CurrentPolicy(policy).Check(privacy.PurposeCloudTextPolish, privacy.PhasePostStop); err != nil {
		return opts, err
	}
	store, err := r.openStore()
	if err != nil || store == nil {
		return opts, errPolishCredential
	}
	key, err := store.Get(devPolishHost)
	if err != nil || !validPolishKey(key) {
		return opts, errPolishCredential
	}
	if ctx.Err() != nil {
		return opts, ctx.Err()
	}
	cfg := textpolish.Config{Endpoint: "https://" + devPolishHost + "/chat/completions", Model: r.model, APIKey: key, Phase: privacy.PhasePostStop, Policy: policy}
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
	// Only the already confirmed one- or two-request plan can be consumed.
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

func devPolishFailure(err error) string {
	switch {
	case errors.Is(err, errPolishCredential):
		return "无法从钥匙串读取密钥，请在插件中重新配置。"
	case errors.Is(err, textpolish.ErrCredential):
		return "密钥或模型权限无效。请检查插件配置。"
	case errors.Is(err, textpolish.ErrBalance):
		return "DeepSeek 账户余额不足。"
	case errors.Is(err, textpolish.ErrRateLimit):
		return "DeepSeek 请求过于频繁，请稍后再试。"
	case errors.Is(err, privacy.ErrEgressDenied), errors.Is(err, privacy.ErrLocalOnlyBlocked):
		return "当前网络授权不允许发送。"
	}
	return "未收到可用结果。请核对网络、密钥和模型。不会自动重试。"
}

func (s *shell) devPolishHeader(c *ui.Context, a appearance, v ManualPolishPreview) {
	p := s.manualPolish()
	ui.Column(c).FillWidth().Gap(spaceSM).Children(func() {
		settingsGroup(c, a, func() {
			ui.Row(c).FillWidth().Padding(spaceMD, 0).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
				ui.Text(c, "DeepSeek 润色 · 实验").FontSize(a.fonts.body).TextColor(a.theme.Text)
				ui.Box(c).Grow(1)
				if p != nil {
					ui.Text(c, p.model).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
					if appButton(c, a, "测试例句", v.State == ManualPolishRunning).Clicked() {
						p.prepareDemo()
						c.Invalidate()
					}
				}
				if appButton(c, a, "插件配置…", s.devPolish.saving).Clicked() {
					s.openSettingsModal(devPolishModal)
				}
			})
		})
		if p != nil && v.EntryID == demoEntry {
			p.card(c, a, v, s.writeDictationClipboard)
		}
	})
}
