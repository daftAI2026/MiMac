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
			if target != "selected" || on || !strings.Contains(note, "转发") || d.selection.provider(d.selection.Active).connection.Protocol != protocol {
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
