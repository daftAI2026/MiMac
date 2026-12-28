// [INPUT] Exact packaged Dev identity, session-only credential, explicit preview.
// [OUTPUT] Post-stop text only, never automatic editor or history writes.
// [POS] Uses the existing history controller, host egress ceiling and per-turn checks.
package main

import (
	"context"
	"errors"
	"strings"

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

type devPolishPanel struct {
	scope        *privacy.PostStopScope
	expanded     bool
	model, draft string
}

func newDevPolishPanel(name, bundleID string, scope *privacy.PostStopScope) *devPolishPanel {
	if name != developmentAppName || bundleID != localRevisionExperimentBundleID || scope == nil {
		return nil
	}
	return &devPolishPanel{scope: scope, model: devFlash}
}

// A route is immutable, belongs to one controller and cannot select an ASR key,
// alternate endpoint, fallback provider, glossary, or pre-stop phase.
type devPolishRoute struct {
	scope      *privacy.PostStopScope
	key, model string
}

func (s *shell) configureDevPolish() bool {
	d := s.devPolish
	if d == nil || s.page != pageHistory || s.closing || s.localRevision != nil || d.scope == nil ||
		(d.model != devFlash && d.model != devPro) {
		return false
	}
	key := strings.TrimSpace(d.draft)
	if len(key) == 0 || len(key) > 256 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return false
	}
	d.draft = ""
	p := &ManualPolishController{host: devPolishHost, model: d.model, cloud: &devPolishRoute{scope: d.scope, key: key, model: d.model}}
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
	return true
}

func (s *shell) clearDevPolish() {
	if d := s.devPolish; d != nil {
		d.expanded, d.draft, d.model = false, "", devFlash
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
	cfg := textpolish.Config{Endpoint: "https://" + devPolishHost + "/chat/completions", Model: r.model, APIKey: r.key,
		Phase: privacy.PhasePostStop, Policy: func() privacy.EgressPolicy {
			return privacy.EgressPolicy{PostStopScope: r.scope, AllowCloudTextPolish: ctx.Err() == nil}
		}}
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
	case errors.Is(err, textpolish.ErrCredential):
		return "密钥或模型权限无效。请清除密钥后重新配置。"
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
	d, p := s.devPolish, s.manualPolish()
	settingsGroup(c, a, func() {
		ui.Column(c).FillWidth().MinWidth(0).Padding(spaceMD, 0).Gap(spaceSM).Children(func() {
			note := func(text string) {
				ui.Text(c, text).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			}
			ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
				ui.Text(c, "DeepSeek 润色 · 实验").FontSize(a.fonts.body).TextColor(a.theme.Text)
				ui.Box(c).Grow(1)
				if p != nil {
					ui.Text(c, p.model).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
					if appButton(c, a, "测试例句", v.State == ManualPolishRunning).Clicked() {
						p.prepareDemo()
						c.Invalidate()
					}
					if appButton(c, a, "清除密钥", false).Clicked() {
						s.clearDevPolish()
						c.Invalidate()
					}
				} else if d.expanded {
					if appButton(c, a, "取消", false).Clicked() {
						s.clearDevPolish()
						c.Invalidate()
					}
				} else if appButton(c, a, "配置", false).Clicked() {
					d.expanded = true
					c.Invalidate()
				}
			})
			if p != nil {
				note("在直连定稿的更多操作中选择“润色…”。仅在确认后发送正文，结果需手动复制。离开本页会清除密钥。")
				return
			}
			if !d.expanded {
				return
			}
			note("仅整理标点和间距，每条最多 1,024 个字符。密钥仅在本页使用，配置时不会发送数据。")
			transcriptInputRow(c, a, "API Key", "输入 DeepSeek API Key", &d.draft, 257, true, false)
			ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
				for _, model := range []string{devFlash, devPro} {
					title := "Flash"
					if model == devPro {
						title = "Pro"
					}
					if model == d.model {
						title += " ✓"
					}
					if appButton(c.Key(model), a, title, false).Clicked() {
						d.model = model
						c.Invalidate()
					}
				}
				ui.Box(c).Grow(1)
				if appButton(c, a, "本页使用", strings.TrimSpace(d.draft) == "").Clicked() {
					if !s.configureDevPolish() {
						c.Toast("请检查密钥格式")
					}
					c.Invalidate()
				}
			})
		})
	})
	if p != nil && v.EntryID == demoEntry && s.manualPolish() == p {
		p.card(c, a, v, s.writeDictationClipboard)
	}
}
