// [INPUT] Explicit speech-only approval of one saved language connection.
// [OUTPUT] A revocable post-stop worker and at most one uncommitted candidate.
// [POS] The direct recognizer owns the source. Core alone settles delivery.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/textpolish"
)

const approvalAccount = "dictation-post-stop-v1"
const dictationModelBudget = 1500 * time.Millisecond

type dictationGrant struct {
	ctx    context.Context
	cancel context.CancelFunc
	route  languageRoute
	id     string
}

func (cfg languageSelection) dictationID() string {
	if cfg.SpeechProvider != "" {
		return cfg.SpeechProvider
	}
	// A sole connection may be offered by name, but still requires opt-in.
	if len(cfg.Models) == 1 {
		for id := range cfg.Models {
			return id
		}
	}
	return ""
}

func (d *languagePanel) speechRoute() (languageRoute, bool) {
	if d == nil {
		return languageRoute{}, false
	}
	return d.routeForSpeech(d.selection.dictationID())
}
func (d *languagePanel) routeForSpeech(id string) (languageRoute, bool) {
	if id == "" || d.loadErr != nil || d.scope == nil || d.openStore == nil {
		return languageRoute{}, false
	}
	p := d.selection.provider(id)
	model := d.selection.Models[p.id]
	return languageRoute{scope: d.scope, provider: p, model: model, openStore: d.openStore}, p.accepts(model)
}

func (d *languagePanel) revokeDictation() {
	if d != nil && d.auto != nil {
		d.auto.cancel()
		d.auto = nil
	}
}

func (d *languagePanel) bindDictation() {
	r, ok := d.speechRoute()
	if ok && d.auto != nil && d.auto.id == d.selection.SpeechApproval && d.auto.route.provider == r.provider && d.auto.route.model == r.model {
		return
	}
	d.revokeDictation()
	if !ok || d.selection.SpeechApproval == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.auto = &dictationGrant{ctx, cancel, r, d.selection.SpeechApproval}
}

// A restored profile alone cannot opt in, repoint a grant, or reuse a new key.
func approvalValue(id string, r languageRoute, cfg textpolish.Config) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id+"\x00"+r.provider.account()+"\x00"+cfg.Endpoint+"\x00"+cfg.Model+"\x00"+cfg.APIKey)))
}

func persistDictation(path string, selection languageSelection, r languageRoute, on bool) (languageSelection, error) {
	next := selection
	next.SpeechProvider = r.provider.id
	next.SpeechApproval = ""
	if on {
		next.SpeechApproval = rand.Text()
	}
	b, err := json.Marshal(next)
	if err != nil || !next.valid() || len(b) > languageProfileLimit || path == "" {
		return selection, errPolishCredential
	}
	commit := func() error { return saveSpeechSettingsFile(path, b) }
	if !on {
		// Disabling must work even when the keychain is locked.
		if err := commit(); err != nil {
			return selection, err
		}
		if selection.SpeechApproval == "" {
			return next, nil
		}
		if store, e := r.openStore(); e == nil && store != nil {
			_ = store.Delete(approvalAccount)
		}
		return next, nil
	}
	cfg, err := r.clientConfig(context.Background(), false)
	if err != nil {
		return selection, err
	}
	store, err := r.openStore()
	if err != nil || store == nil {
		return selection, errPolishCredential
	}
	if err = savePluginCredential(store, approvalAccount, approvalValue(next.SpeechApproval, r, cfg), false, commit); err != nil {
		return selection, err
	}
	return next, nil
}

func (s *shell) setDictationPolish(on bool, post func(func())) {
	d := s.languageModels
	if d == nil || (d.auto != nil) == on {
		return
	}
	s.saveDictationModel(d.selection.dictationID(), on, post)
}

func (s *shell) chooseDictationModel(id string, post func(func())) {
	d := s.languageModels
	if d == nil || id == "" || id == d.selection.dictationID() {
		return
	}
	s.saveDictationModel(id, d.auto != nil, post)
}

func (s *shell) saveDictationModel(id string, on bool, post func(func())) {
	d := s.languageModels
	if d == nil || d.saving || post == nil || s.closing || s.page != pageGeneral || s.settingsModalID != "" {
		return
	}
	r, ok := d.routeForSpeech(id)
	if !ok {
		return
	}
	wasOn := d.auto != nil
	d.revokeDictation()
	d.saving, d.speechError = true, ""
	path, selection := d.path, d.selection
	s.syncPreferencesForm()
	go func() {
		next, err := persistDictation(path, selection, r, on)
		post(func() {
			d.saving = false
			if resume := d.resumeQuit; resume != nil {
				d.resumeQuit = nil
				defer resume()
			}
			if s.closing || s.languageModels != d {
				return
			}
			switch {
			case err == nil:
				d.selection = next
				d.bindDictation()
			case wasOn && on && !errors.Is(err, errPluginCredentialRollback):
				// Failed switches leave the previous profile and keychain grant intact.
				// Resume it for future presses only, never revive the canceled request.
				d.bindDictation()
				d.speechError = "切换失败，仍使用原模型。"
			case wasOn && !on:
				d.speechError = "本次已关闭，未能保存。重启后请检查设置。"
			default:
				d.speechError = "未能保存，请检查连接和钥匙串。"
			}
			s.syncPreferencesForm()
		})
	}()
}

func (g *dictationGrant) run(ctx context.Context, text string) string {
	r := &g.route
	if ctx.Err() != nil || g.ctx.Err() != nil || g.id == "" {
		return ""
	}
	cfg, err := r.clientConfig(ctx, false)
	if err != nil {
		return ""
	}
	store, err := r.openStore()
	if err != nil || store == nil {
		return ""
	}
	value, err := store.Get(approvalAccount)
	if err != nil || value != approvalValue(g.id, *r, cfg) || ctx.Err() != nil || g.ctx.Err() != nil {
		return ""
	}
	client, err := textpolish.NewClient(cfg)
	if err != nil {
		return ""
	}
	mode := textpolish.ModeAutoCloudExplicit
	if r.provider.local() {
		mode = textpolish.ModeAutoLocal
	}
	res, err := client.PolishDictation(ctx, textpolish.Request{RawText: text, Mode: mode, ExplicitlyAuthorized: true})
	if err != nil || res.Status != textpolish.StatusAccepted || ctx.Err() != nil || g.ctx.Err() != nil {
		return ""
	}
	return res.Candidate
}

type dictationWork struct {
	grant   *dictationGrant
	started atomic.Bool
	choice  atomic.Pointer[revisionChoice]
}

func (a *dictationWork) choose(token bridge.SessionToken, raw string) string {
	if c := a.choice.Swap(nil); c != nil && c.token == token && c.raw == raw && a.grant.ctx.Err() == nil {
		return c.candidate
	}
	return raw
}

// Validate the press's existing preparation, without starting the final AX
// transaction. It must still be the same editor when the proposal returns.
func (s *directRecognitionSink) preparedForPolish() bool {
	s.mu.Lock()
	d, ok := s.target.(*directTranscript)
	closed := s.closed
	s.mu.Unlock()
	if closed || !ok || d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	check, ok := d.preparation.(interface{ CheckFocus() error })
	return d.checksProtection && !d.consumed && d.capture != nil && ok && check.CheckFocus() == nil
}

// Runtime calls Transcript only after EOF, successful drain and late-stop
// reconciliation. The host never waits on the main thread or inside AX.
func (s *directRecognitionSink) proposeDictation(raw string) {
	p, press := s.pipeline, s.polishOwner
	if p == nil || p.model == nil || press == nil || press.token != s.token || !press.released.Load() || press.revoked.Load() ||
		press.polishLife == nil || press.polishLife.Err() != nil || s.drainLife == nil || s.drainLife.Err() != nil ||
		raw == "" || p.model.grant.ctx.Err() != nil || !p.model.started.CompareAndSwap(false, true) {
		return
	}
	budget := dictationModelBudget
	if until, ok := s.drainLife.Deadline(); ok {
		budget = min(budget, time.Until(until)/2)
	}
	if budget <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(s.drainLife, budget)
	defer cancel()
	detach := context.AfterFunc(p.model.grant.ctx, cancel)
	defer detach()
	retire := context.AfterFunc(press.polishLife, cancel)
	defer retire()
	if !s.preparedForPolish() || ctx.Err() != nil || press.revoked.Load() {
		return
	}
	cleaned, _ := p.clean(raw)
	result := make(chan string, 1)
	// Keychain lookup itself may outlast the deadline. A late lookup cannot
	// start a request or hold the audio runtime open.
	go func() { result <- p.model.grant.run(ctx, cleaned) }()
	select {
	case <-ctx.Done():
		return
	case candidate := <-result:
		if candidate != "" && candidate != cleaned && !press.revoked.Load() && ctx.Err() == nil && s.preparedForPolish() && ctx.Err() == nil {
			p.model.choice.Store(&revisionChoice{s.token, cleaned, candidate})
		}
	}
}

func (d *languagePanel) dictationPreference() (target, note string, on, busy bool) {
	if d == nil {
		return
	}
	r, ok := d.speechRoute()
	if !ok {
		return "", d.speechError, false, d.saving
	}
	target = r.provider.id
	note = "停录后发送文字至 " + r.provider.host + "，可能计费"
	if r.provider.local() {
		note = "停录后发送文字至 " + r.provider.host + "，本机服务可能转发"
	}
	if d.speechError != "" {
		note = d.speechError
	}
	return target, note, d.auto != nil, d.saving
}
