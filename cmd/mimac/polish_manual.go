// [INPUT] One selected history revision or demo and a verified, fixed destination.
// [OUTPUT] A one-use preview and an ephemeral, read-only candidate.
// [POS] History only. No recognition, delivery, storage or automatic clipboard access.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/textpolish"
)

type ManualPolishState uint8

const (
	ManualPolishIdle ManualPolishState = iota
	ManualPolishAwaitingConfirm
	ManualPolishRunning
	ManualPolishReady
	ManualPolishFailed
)

type ManualPolishPreview struct {
	State                               ManualPolishState
	ReqSeq                              uint64
	EntryID, RawText, TargetHost, Model string
	Characters                          int
	LatencyMS                           int64
	Risk, Candidate, Reason             string
	DiffLines                           []string
	revision                            uint64
	storeRevision                       dictationhistory.Revision
}

// ManualPolishController binds one immutable backend to one history panel.
// eligible is a synchronous host check of direct-final provenance and current
// protection. It must fail closed on unknown revisions, without I/O or probes.
// Only the caller (normally the main thread) invokes it, never the worker.
type ManualPolishController struct {
	polisher    textpolish.Polisher
	cloud       *languageRoute
	grant       context.Context
	host, model string
	eligible    func(string, dictationhistory.Revision) bool

	mu         sync.Mutex
	view       ManualPolishPreview
	cancel     context.CancelFunc
	inFlight   bool
	invalidate func()
}

// NewManualPolishController only accepts a verified local worker. A persisted
// row cannot authorize cloud use. Derive the label from the exact client config.
func NewManualPolishController(cfg textpolish.Config, eligible func(string, dictationhistory.Revision) bool) (*ManualPolishController, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme != "http" || !cfg.AllowLoopbackHTTP || cfg.Stream || eligible == nil {
		return nil, errors.New("手动润色需要已核验的本机服务和记录来源")
	}
	client, err := textpolish.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &ManualPolishController{polisher: client, host: u.Host, model: cfg.Model, eligible: eligible}, nil
}

func (p *ManualPolishController) permits(e historyPanelEntry) bool {
	return p != nil && (p.polisher != nil || p.cloud != nil) && p.eligible != nil && e.ID != "" && strings.TrimSpace(e.Text) != "" &&
		!e.manual && !e.transcribing && !e.RecordingIncomplete && e.outcome.Reason == "" &&
		e.TranscriptSource != "" && e.retranscribedBy == "" && p.eligible(e.ID, e.storeRevision)
}

// PrepareConfirm replaces any previous grant, including one for the same row.
func (p *ManualPolishController) PrepareConfirm(e historyPanelEntry) ManualPolishPreview {
	ok := p.permits(e)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetLocked()
	if ok {
		p.view = ManualPolishPreview{
			State: ManualPolishAwaitingConfirm, ReqSeq: p.view.ReqSeq,
			EntryID: e.ID, revision: e.revision, storeRevision: e.storeRevision, RawText: e.Text,
			TargetHost: p.host, Model: p.model, Characters: utf8.RuneCountInString(e.Text),
			Risk: "仅将这条正文发送到本机服务。润色可能改变原意，请核对后再复制。",
		}
	}
	if ok && p.cloud != nil && !textpolish.ValidPostStopText(e.Text) {
		p.view.State, p.view.Reason = ManualPolishFailed, "正文超过 1,024 个字符或包含不支持的字符，未发送。"
	} else if ok && p.cloud != nil && p.cloud.provider.local() {
		p.view.Risk = "将正文和整理指令发送到所选本机接口。服务可能转发到云端，请核对服务设置。"
	} else if ok && p.cloud != nil {
		p.view.Risk = "仅向" + p.cloud.provider.name + "发送这条正文和整理指令，可能计费。已发送的内容无法撤回。"
	}
	return p.view
}

func (p *ManualPolishController) Snapshot() ManualPolishPreview {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.view
	v.DiffLines = slices.Clone(v.DiffLines)
	return v
}

func (p *ManualPolishController) resetLocked() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.view = ManualPolishPreview{ReqSeq: p.view.ReqSeq + 1}
}

func (p *ManualPolishController) Cancel() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.resetLocked()
	invalidate := p.invalidate
	p.mu.Unlock()
	if invalidate != nil {
		invalidate()
	}
}

// ConfirmAndRun consumes this preview exactly once, before starting the worker.
func (p *ManualPolishController) ConfirmAndRun(seq uint64) bool {
	v := p.Snapshot()
	if v.State != ManualPolishAwaitingConfirm || v.ReqSeq != seq {
		return false
	}
	allowed := p.eligible(v.EntryID, v.storeRevision)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view.ReqSeq != seq || p.view.State != ManualPolishAwaitingConfirm {
		return false
	}
	if !allowed {
		p.resetLocked()
		return false
	}
	if p.inFlight {
		p.view.State, p.view.Reason = ManualPolishFailed, "正在结束上次请求，请稍后重试。"
		return false
	}
	parent := p.grant
	if parent == nil {
		parent = context.Background()
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if p.cloud != nil {
		// The language client starts its request timer after Keychain returns.
		// Retain the grant and UI cancellation across both phases.
		ctx, cancel = context.WithCancel(parent)
	} else {
		ctx, cancel = context.WithTimeout(parent, 8*time.Second)
	}
	p.cancel, p.inFlight, p.view.State = cancel, true, ManualPolishRunning
	go p.run(ctx, v)
	return true
}

func (p *ManualPolishController) run(ctx context.Context, v ManualPolishPreview) {
	seq, raw := v.ReqSeq, v.RawText
	var resp textpolish.Response
	err := ctx.Err()
	if err == nil && p.cloud != nil {
		resp, err = p.cloud.run(ctx, v)
	} else if err == nil {
		resp, err = p.polisher.Polish(ctx, textpolish.Request{RawText: raw, Mode: textpolish.ModeManualConfirmOnly, ExplicitlyAuthorized: true})
	}
	var reason string
	var diff []string
	switch {
	case p.cloud != nil && err != nil && resp.Status != textpolish.StatusRejected:
		reason = languageFailure(err)
	case resp.Status == textpolish.StatusRejected:
		reason = "润色稿未通过校验，已保留原稿。"
	case err != nil || resp.Status != textpolish.StatusAccepted:
		reason = "润色未完成，已保留原稿。"
	case resp.FinishReason != "stop" || resp.RejectionReason != "" || !textpolish.ValidateCandidate(raw, resp.Candidate).Accepted:
		reason = "润色稿未通过校验，已保留原稿。"
	default:
		diff = manualPolishDiff(raw, resp.Candidate)
	}
	p.mu.Lock()
	p.inFlight = false
	if p.view.ReqSeq != seq || p.view.State != ManualPolishRunning {
		p.mu.Unlock()
		return
	}
	timedOut := ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded)
	if timedOut {
		reason = "润色超时，已保留原稿。"
	}
	if p.cloud != nil && p.cloud.probe {
		switch {
		case timedOut:
			reason = "连接超时，请检查网络和服务状态。"
		case resp.Status == textpolish.StatusRejected || reason != "" && err == nil:
			reason = "模型回复未通过例句校验，请检查模型设置。"
		}
	}
	p.cancel()
	p.cancel = nil
	if reason != "" {
		p.view.State, p.view.Reason = ManualPolishFailed, reason
	} else {
		p.view.LatencyMS = resp.LatencyMS
		p.view.State, p.view.Candidate, p.view.DiffLines = ManualPolishReady, resp.Candidate, diff
	}
	invalidate := p.invalidate
	p.mu.Unlock()
	if invalidate != nil {
		invalidate()
	}
}

// The guard only permits formatting edits within lines. Keep their original
// numbering and whitespace, and omit unchanged lines from the comparison.
func manualPolishDiff(raw, candidate string) []string {
	before, after := strings.Split(raw, "\n"), strings.Split(candidate, "\n")
	var lines []string
	for i := 0; i < max(len(before), len(after)); i++ {
		if i < len(before) && i < len(after) && before[i] == after[i] {
			continue
		}
		if i < len(before) {
			lines = append(lines, fmt.Sprintf("− 第 %d 行　%s", i+1, before[i]))
		}
		if i < len(after) {
			lines = append(lines, fmt.Sprintf("＋ 第 %d 行　%s", i+1, after[i]))
		}
	}
	return lines
}

// CopyCandidate is invoked only by the explicit copy action on the UI thread.
func (p *ManualPolishController) CopyCandidate(seq uint64, write func(string) error) bool {
	v := p.Snapshot()
	if write == nil || v.ReqSeq != seq || v.State != ManualPolishReady {
		return false
	}
	allowed := p.eligible(v.EntryID, v.storeRevision)
	p.mu.Lock()
	if p.view.ReqSeq != seq || p.view.State != ManualPolishReady {
		p.mu.Unlock()
		return false
	}
	if !allowed {
		p.resetLocked()
		p.mu.Unlock()
		return false
	}
	p.mu.Unlock()
	return write(v.Candidate) == nil
}

// The workspace has a single history page. This optional main-thread binding
// lives only for its window. Unbind on disable or before replacing the backend.
var historyPolish struct {
	owner      *shell
	controller *ManualPolishController
	detach     func()
}

func (s *shell) manualPolish() *ManualPolishController {
	if historyPolish.owner == s {
		return historyPolish.controller
	}
	return nil
}

// SetManualPolish is called on the main thread after creating the window.
// Passing nil revokes consent and removes the menu item immediately.
func (s *shell) SetManualPolish(p *ManualPolishController) {
	if p == nil && historyPolish.owner != s {
		return
	}
	if historyPolish.detach != nil {
		historyPolish.detach()
	}
	if p == nil {
		return
	}
	historyPolish.owner, historyPolish.controller = s, p
	w := s.window
	var off []func()
	if w != nil {
		off = []func(){
			w.OnHide(p.Cancel),
			w.OnClose(func(*mygo.CloseEvent) { p.Cancel() }),
			w.OnClosed(func() { s.SetManualPolish(nil) }),
		}
		p.mu.Lock()
		p.invalidate = w.Invalidate
		p.mu.Unlock()
		w.Invalidate()
	}
	if p.grant != nil {
		stop := context.AfterFunc(p.grant, p.Cancel)
		off = append(off, func() { stop() })
	}
	historyPolish.detach = func() {
		for _, stop := range off {
			stop()
		}
		p.mu.Lock()
		p.resetLocked()
		p.invalidate = nil
		p.mu.Unlock()
		historyPolish.owner, historyPolish.controller, historyPolish.detach = nil, nil, nil
		if w != nil && !w.IsDestroyed() {
			w.Invalidate()
		}
	}
}

// Reconcile even when the selected row has scrolled out of the virtual list.
func (p *ManualPolishController) reconcile(snapshot historyPanelSnapshot) ManualPolishPreview {
	v := p.Snapshot()
	if v.State == ManualPolishIdle {
		return v
	}
	for _, e := range snapshot.Entries {
		if e.ID == v.EntryID && e.ID != snapshot.ActiveRecordID && e.revision == v.revision &&
			e.storeRevision.Matches(v.storeRevision) && e.Text == v.RawText && p.permits(e) {
			return v
		}
	}
	p.Cancel()
	return ManualPolishPreview{}
}

// An action or text selection on a different record leaves this preview.
func (p *ManualPolishController) focusEntry(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view.State != ManualPolishIdle && p.view.EntryID != id {
		p.resetLocked()
		if p.invalidate != nil {
			p.invalidate()
		}
	}
}

func (p *ManualPolishController) card(c *ui.Context, a appearance, v ManualPolishPreview, write func(string) error) {
	label, action := "取消", ""
	switch v.State {
	case ManualPolishAwaitingConfirm:
		action = "仅此次润色"
		if p.cloud != nil {
			action = "确认发送"
		}
	case ManualPolishReady:
		label, action = "关闭", "复制润色稿"
	case ManualPolishFailed:
		label = "关闭"
	}
	key := struct {
		Controller *ManualPolishController
		Seq        uint64
		State      ManualPolishState
	}{p, v.ReqSeq, v.State}
	ui.Column(c.Key(key)).FillWidth().MinWidth(0).Padding(spaceMD).Gap(spaceSM).Background(a.theme.SurfaceHover).Radius(settingsGroupRadius).Children(func() {
		note := func(text string) {
			ui.Text(c, text).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		}
		body := func(text string) {
			ui.Text(c, text).FillWidth().MinWidth(0).FontSize(a.fonts.body).TextColor(a.theme.Text)
		}
		switch v.State {
		case ManualPolishAwaitingConfirm:
			label := "本机服务"
			if p.cloud != nil {
				label = "云端服务"
			}
			note(fmt.Sprintf("%s %s · 模型 %s · %d 个字符", label, v.TargetHost, v.Model, v.Characters))
			body(v.RawText)
			note(v.Risk)
		case ManualPolishRunning:
			if p.cloud != nil {
				note("正在等待" + p.cloud.provider.name + "返回…")
			} else {
				note("正在本机润色…")
			}
		case ManualPolishReady:
			if p.cloud != nil {
				note(fmt.Sprintf("%s · 已完成 · %d 毫秒", v.Model, v.LatencyMS))
			}
			if len(v.DiffLines) == 0 {
				note("与原稿相同")
			} else {
				note("改动对照（− 原稿，＋ 润色稿）")
				body(strings.Join(v.DiffLines, "\n"))
			}
			note("润色稿")
			body(v.Candidate)
			note("复制后，系统可能将剪贴板同步到其他设备。")
		case ManualPolishFailed:
			note(v.Reason)
		}
		ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
			ui.Box(c).Grow(1)
			if appButton(c, a, label, false).Clicked() {
				p.Cancel()
				c.Invalidate()
			}
			if action != "" && appButton(c, a, action, false).Clicked() {
				if v.State == ManualPolishAwaitingConfirm {
					p.ConfirmAndRun(v.ReqSeq)
				} else if p.CopyCandidate(v.ReqSeq, write) {
					c.Toast("已复制润色稿")
				} else {
					c.Toast("未能复制润色稿")
				}
				c.Invalidate()
			}
		})
	})
}

// bindHistoryRevision exposes a local action only for the explicitly configured
// Dev process. Each request still needs a fresh preview and confirmation.
func (s *shell) bindHistoryRevision() {
	s.bindLanguagePolish()
	cfg := s.localRevision
	if cfg == nil || cfg.manual == nil || cfg.grant == nil || cfg.grant.Err() != nil || !cfg.options.Authorized {
		return
	}
	p, err := NewManualPolishController(*cfg.manual, func(id string, rev dictationhistory.Revision) bool {
		return s.localRevision == cfg && cfg.grant.Err() == nil && s.eligibleHistoryRevision(id, rev)
	})
	if err != nil {
		return
	}
	p.grant = cfg.grant
	s.SetManualPolish(p)
}

func (s *shell) eligibleHistoryRevision(id string, rev dictationhistory.Revision) bool {
	if s.closing || s.page != pageHistory || !s.preferencesState.value.KeepDictationText || s.historyTranscribing() || rev.Matches(dictationhistory.Revision{}) {
		return false
	}
	for _, e := range s.historyRows {
		if e.ID == id {
			return e.directFinal && !e.temporary && !e.manual && !e.RecordingIncomplete && e.outcome == (dictationhistory.Outcome{}) && e.storeRevision.Matches(rev)
		}
	}
	return false
}
