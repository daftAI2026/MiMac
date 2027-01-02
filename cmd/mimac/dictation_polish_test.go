// [INPUT] Private profiles, fake keychain and loopback completion service.
// [OUTPUT] Direct PCM through release, candidate choice and one settlement.
// [POS] No history menu, external network or actual editor required.
package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

type speechPolishFocus struct {
	transcriptTargetTestStub
	fail bool
}

func (p *speechPolishFocus) CheckFocus() error {
	if p.fail {
		return errors.New("focus changed")
	}
	return nil
}

func toggleModelForTest(t *testing.T, s *shell, on bool) {
	t.Helper()
	s.page = pageGeneral
	posted := make(chan func(), 1)
	s.setDictationPolish(on, func(fn func()) { posted <- fn })
	select {
	case fn := <-posted:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("preference did not settle")
	}
	if (s.languageModels.auto != nil) != on || s.languageModels.speechError != "" {
		t.Fatal("preference did not persist")
	}
}

func speechPanelFixture(t *testing.T, url string) *languagePanel {
	t.Helper()
	return speechPanelFor(t, url, "ollama")
}

func speechPanelFor(t *testing.T, url, protocol string) *languagePanel {
	t.Helper()
	d := demoHost(t).languageModels
	d.beginDraft(languageTemplate("add-" + protocol))
	d.connection.BaseURL = url + "/v1"
	p := d.resolved()
	var err error
	d.selection, err = d.selection.edit(p, "selected", false, false)
	testutil.NoError(t, err)
	t.Cleanup(d.revokeDictation)
	return d
}

func TestDictationModelPipeline(t *testing.T) {
	const raw = "我们明天上午开会，改成明天下午开会。"
	const revised = "我们明天下午开会。"
	for _, name := range []string{"correct", "lmStudio", "unconfigured", "disabled", "late_enable", "withdraw", "switched", "changed_credential", "denied_focus", "opaque", "timeout", "failure", "bad_answer", "alias_before_model", "restored", "new_press_after_response", "cancel_inflight"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			text, answer := raw, revised
			if name == "alias_before_model" {
				text, answer = "用node js写", "用Node.js写。"
			}
			if name == "bad_answer" {
				answer = "好的，我会替你开会。"
			}
			started := make(chan struct{}, 1)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || !strings.Contains(string(body), strings.ReplaceAll(text, "node js", "Node.js")) || strings.Contains(string(body), "Google Cloud Code") || strings.Contains(string(body), "CloudCode") {
					t.Error("payload was not the cleaned final alone")
				}
				select {
				case started <- struct{}{}:
				default:
				}
				if name == "timeout" || name == "cancel_inflight" {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				if name == "failure" {
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"model":"selected","choices":[{"index":0,"message":{"role":"assistant","content":"`+answer+`"},"finish_reason":"stop"}]}`)
			}))
			defer srv.Close()
			defer close(release)
			f := newP0Fixture(t, text)
			f.preparation = &speechPolishFocus{fail: name == "denied_focus"}
			f.unknown = name == "opaque"
			protocol := "ollama"
			if name == "lmStudio" {
				protocol = name
			}
			d := speechPanelFor(t, srv.URL, protocol)
			target, note, on, _ := d.dictationPreference()
			if target != d.selection.dictationID() || on || !strings.Contains(note, "转发") || d.selection.provider(d.selection.Active).connection.Protocol != protocol {
				t.Fatalf("wrong initial route %q / %q", target, note)
			}
			f.languageModels = d
			enabled := name != "unconfigured" && name != "late_enable"
			if enabled {
				toggleModelForTest(t, f.shell, true)
			}
			switch name {
			case "disabled":
				toggleModelForTest(t, f.shell, false)
			case "switched":
				next, err := d.selection.edit(d.selection.provider(d.selection.Active), "other", false, false)
				testutil.NoError(t, err)
				d.selection = next
				d.bindDictation()
			case "restored":
				cfg, err := readLanguageSelection(d.path)
				testutil.NoError(t, err)
				d.selection = cfg
				d.bindDictation()
			case "changed_credential":
				store, _ := d.openStore()
				testutil.NoError(t, store.Set(approvalAccount, "wrong"))
			}
			press := f.start(t, 1)
			if calls.Load() != 0 {
				t.Fatal("sent before stop")
			}
			switch name {
			case "late_enable":
				toggleModelForTest(t, f.shell, true)
			case "withdraw":
				toggleModelForTest(t, f.shell, false)
			case "cancel_inflight":
				go func() {
					select {
					case <-started:
						d.auto.cancel()
					case <-t.Context().Done():
					}
				}()
			case "new_press_after_response":
				fn := f.release(t, press)
				f.revokeVoiceDesktop()
				fn()
				if len(f.editor.inserted()) != 0 || len(f.caption.finals) != 0 || calls.Load() != 1 {
					t.Fatal("old press stole delivery")
				}
				return
			}
			want, n := text, int32(0)
			switch name {
			case "correct", "lmStudio", "restored", "alias_before_model":
				want, n = answer, 1
			case "bad_answer", "timeout", "failure", "cancel_inflight":
				n = 1
			}
			f.finish(t, press, want, false)
			if calls.Load() != n {
				t.Fatalf("requests=%d want=%d", calls.Load(), n)
			}
		})
	}
}

func TestDictationGrantCannotTransfer(t *testing.T) {
	s := demoHost(t)
	d := s.languageModels
	store, _ := d.openStore()
	p := languageProviderFor("deepseek")
	testutil.NoError(t, store.Set(p.account(), "synthetic"))
	var err error
	d.selection, err = d.selection.edit(p, deepSeekFlash, false, false)
	testutil.NoError(t, err)
	if d.auto != nil || s.freezePipeline() != nil {
		t.Fatal("configuration opted in")
	}
	toggleModelForTest(t, s, true)
	grant := d.auto
	cfg, err := grant.route.clientConfig(context.Background(), false)
	testutil.NoError(t, err)
	old, err := store.Get(approvalAccount)
	testutil.NoError(t, err)
	if old != approvalValue(grant.id, grant.route, cfg) {
		t.Fatal("missing endpoint approval")
	}
	cfg.APIKey = "another"
	if old == approvalValue(grant.id, grant.route, cfg) {
		t.Fatal("approval followed a new key")
	}
	toggleModelForTest(t, s, false)
	if grant.ctx.Err() == nil || d.selection.SpeechApproval != "" {
		t.Fatal("old consent still active")
	}
}

func TestDictationDoesNotGuessAmongSavedModels(t *testing.T) {
	d := demoHost(t).languageModels
	for _, id := range []string{"deepseek", "openai", "anthropic"} {
		p := languageProviderFor(id)
		var err error
		d.selection, err = d.selection.edit(p, p.models[0], false, false)
		testutil.NoError(t, err)
	}
	if d.selection.Active != "deepseek" {
		t.Fatal("missing independent manual selection")
	}
	if r, ok := d.speechRoute(); ok {
		t.Fatalf("implicitly selected manual provider %s for speech", r.provider.id)
	}
}

func chooseSpeechForTest(t *testing.T, s *shell, id string) {
	t.Helper()
	s.page = pageGeneral
	done := make(chan func(), 1)
	s.chooseDictationModel(id, func(fn func()) { done <- fn })
	select {
	case fn := <-done:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("speech selection did not settle")
	}
	d := s.languageModels
	if d.speechError != "" || d.selection.SpeechProvider != id {
		t.Fatal("wrong speech selection")
	}
}

func addSpeechConnection(t *testing.T, d *languagePanel, url string) languageProvider {
	t.Helper()
	d.beginDraft(languageTemplate("add-ollama"))
	d.connection.BaseURL = url + "/v1"
	p := d.resolved()
	var err error
	d.selection, err = d.selection.edit(p, "selected", false, false)
	testutil.NoError(t, err)
	return p
}

func TestDictationPickerIndependentConnections(t *testing.T) {
	const raw = "我们周三开会，改到周四开会。"
	const want = "我们周四开会。"
	var hits [2]atomic.Int32
	service := func(i int) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[i].Add(1)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"model":"selected","choices":[{"index":0,"message":{"role":"assistant","content":"我们周四开会。"},"finish_reason":"stop"}]}`)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	f := newP0Fixture(t, raw)
	f.preparation = &speechPolishFocus{}
	d := speechPanelFixture(t, service(0).URL)
	f.languageModels = d
	first := d.selection.provider(d.selection.Active)
	second := addSpeechConnection(t, d, service(1).URL)
	choices := d.speechModels()
	if len(choices) != 2 || choices[0].Label == choices[1].Label || choices[0].Key != first.id || choices[1].Key != second.id {
		t.Fatalf("indistinguishable choices: %v", choices)
	}
	chooseSpeechForTest(t, f.shell, second.id)
	if d.auto != nil || d.selection.Active != first.id {
		t.Fatal("choosing a speech destination must not enable it or change the manual model")
	}
	toggleModelForTest(t, f.shell, true)
	f.finish(t, f.start(t, 1), want, false)
	if hits[0].Load() != 0 || hits[1].Load() != 1 {
		t.Fatal("request did not reach second connection only")
	}
	old := d.auto
	f.page = pagePlugins
	done := make(chan func(), 1)
	f.updateLanguagePlugin(second, "selected", "", false, true, func(fn func()) { done <- fn })
	select {
	case fn := <-done:
		fn()
	case <-time.After(time.Second):
		t.Fatal("manual route did not settle")
	}
	if d.auto != old || d.selection.Active != second.id || old.ctx.Err() != nil {
		t.Fatal("manual switch disturbed speech grant")
	}
	chooseSpeechForTest(t, f.shell, first.id)
	if d.auto == nil || old.ctx.Err() == nil || d.selection.Active != second.id {
		t.Fatal("switch while on did not replace only speech route")
	}
	var err error
	d.selection, err = readLanguageSelection(d.path)
	testutil.NoError(t, err)
	d.revokeDictation()
	d.bindDictation()
	if d.auto == nil || d.auto.route.provider.id != first.id || d.selection.Active != second.id {
		t.Fatal("selection did not survive reopen")
	}
	if got := d.auto.run(t.Context(), raw); got != want || hits[0].Load() != 1 || hits[1].Load() != 1 {
		t.Fatal("wrong service after reload")
	}
	toggleModelForTest(t, f.shell, false)
	if d.selection.SpeechProvider != first.id {
		t.Fatal("lost choice while off")
	}
	toggleModelForTest(t, f.shell, true)
	removed, err := d.selection.edit(first, "selected", true, false)
	testutil.NoError(t, err)
	if removed.SpeechApproval != "" || removed.SpeechProvider != "" || removed.Active != second.id {
		t.Fatal("removing speech destination transferred authority")
	}
}

func TestDictationPickerFailedChangeKeepsPriorAccount(t *testing.T) {
	s := demoHost(t)
	d := s.languageModels
	store, _ := d.openStore()
	p := languageProviderFor("deepseek")
	d.beginDraft(languageTemplate("add-deepseek"))
	d.connection.Name = "工作账号"
	work := d.resolved()
	if p.id == work.id || p.account() == work.account() {
		t.Fatal("same vendor accounts must be distinct")
	}
	var err error
	for _, account := range []languageProvider{p, work} {
		d.selection, err = d.selection.edit(account, deepSeekFlash, false, false)
		testutil.NoError(t, err)
	}
	testutil.NoError(t, store.Set(work.account(), "synthetic-work"))
	chooseSpeechForTest(t, s, work.id)
	toggleModelForTest(t, s, true)
	before := d.auto
	// The other account has no credential. Its activation must fail.
	done := make(chan func(), 1)
	s.chooseDictationModel(p.id, func(fn func()) { done <- fn })
	select {
	case fn := <-done:
		fn()
	case <-time.After(time.Second):
		t.Fatal("switch did not complete")
	}
	saved, err := readLanguageSelection(d.path)
	testutil.NoError(t, err)
	if d.speechError == "" || d.auto == nil || d.auto == before || before.ctx.Err() == nil || d.auto.id != saved.SpeechApproval || d.auto.route.provider != work || saved.SpeechProvider != work.id || saved.Active != p.id {
		t.Fatal("failed switch diverged from account and activation on disk")
	}
	next, err := saved.edit(p, deepSeekFlash, true, false)
	testutil.NoError(t, err)
	if next.SpeechProvider != work.id || next.SpeechApproval != saved.SpeechApproval {
		t.Fatal("deleting another account disturbed dictation")
	}
	next, err = saved.edit(work, deepSeekPro, false, false)
	testutil.NoError(t, err)
	if next.SpeechApproval != "" || next.SpeechProvider != work.id {
		t.Fatal("changing active model reused its old approval")
	}
	toggleModelForTest(t, s, false)
}
