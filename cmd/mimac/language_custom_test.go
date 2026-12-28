// [INPUT] Synthetic plugin sheets, credentials and model catalogs.
// [OUTPUT] Connection isolation, protocol locks, no stale grants and key-free local routes.
// [POS] Host-level language plugin tests. Never connect to a real endpoint.
package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/textpolish"
)

func TestLanguageCustomRoundTripAndAddressLock(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	store, _ := d.openStore()
	var providers []languageProvider
	for _, item := range []struct{ name, kind, suffix string }{{"个人", "chat", "/chat/completions"}, {"工作", "responses", "/responses"}, {"专用", "chat", "/chat/completions"}} {
		s.openSettingsModal(languageTemplate("add-custom").modal())
		d.connection.Name = item.name
		d.connection.Protocol = item.kind
		d.connection.BaseURL = "https://service.example.com:8443/v1/"
		d.model = "vendor/model:free"
		d.draft = "fake-" + item.kind
		p := d.resolved()
		if p.id == "" || p.endpoint() != "https://service.example.com:8443/v1"+item.suffix {
			t.Fatal("wrong route")
		}
		for _, old := range providers {
			if p.account() == old.account() {
				t.Fatal("colliding accounts")
			}
		}
		providers = append(providers, p)
		s.prepareLanguageTest()
		if d.probe == nil || d.probe.Snapshot().TargetHost != p.target() {
			t.Fatal("no destination preview")
		}
		cfg, err := d.probe.cloud.clientConfig(context.Background(), false)
		testutil.NoError(t, err)
		if cfg.Endpoint != p.endpoint() || cfg.CustomProtocol != item.kind || cfg.APIKey != d.draft {
			t.Fatal("incorrect request binding")
		}
		d.cancelProbe()
		finishPluginSave(t, s, false)
		got, err := store.Get(p.account())
		if err != nil || got != "fake-"+item.kind {
			t.Fatal("wrong saved key")
		}
	}
	data, err := os.ReadFile(d.path)
	testutil.NoError(t, err)
	if strings.Contains(string(data), "fake-") {
		t.Fatal("secret in settings")
	}
	cfg, err := readLanguageSelection(d.path)
	testutil.NoError(t, err)
	if len(cfg.Connections) != 3 || cfg.Active != providers[0].id {
		t.Fatal("wrong default")
	}
	for _, p := range providers {
		if p != cfg.provider(p.id) {
			t.Fatal("wrong restored connection")
		}
		changed := p.connection
		changed.BaseURL = "https://other.example.org"
		if _, err := cfg.edit(changed.provider(), cfg.Models[p.id], false, false); err == nil {
			t.Fatal("changed destination")
		}
		if changed.provider().account() == p.account() {
			t.Fatal("unsafe shared account")
		}
	}
	done := make(chan func(), 1)
	p := providers[1]
	s.updateLanguagePlugin(p, cfg.Models[p.id], "", false, true, func(f func()) { done <- f })
	select {
	case f := <-done:
		f()
	case <-time.After(2 * time.Second):
		t.Fatal("switch timeout")
	}
	s.page = pageHistory
	s.bindLanguagePolish()
	if current := s.manualPolish(); current == nil || current.cloud.provider != p {
		t.Fatal("history did not bind active connection")
	}
	s.clearLanguagePolish()
	s.page = pagePlugins
	s.openSettingsModal(p.modal())
	finishPluginSave(t, s, true)
	if _, err := store.Get(p.account()); !errors.Is(err, secretstore.ErrNotFound) || d.selection.Active != "" || len(d.selection.Connections) != 2 {
		t.Fatal("did not remove only selected route")
	}
	if _, err := store.Get(providers[2].account()); err != nil {
		t.Fatal("sibling removed")
	}
}
func TestLanguageCustomFormAndInvalidDestinations(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	s.openSettingsModal(languageTemplate("add-custom").modal())
	modal := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, appAppearance(false, 0)) }, 600, 550)
	modal.Frame()
	for _, k := range []string{"接口协议", "连接名称", "服务地址", "模型 ID", "API Key", "保存", "测试连接"} {
		if !modal.HasText(k) {
			t.Fatalf("missing %s in %v", k, modal.Texts())
		}
	}
	if modal.HasText("加载模型") {
		t.Fatal("custom route should not probe a catalog")
	}
	d.draft = "fake-key"
	d.connection.Name = "My Route"
	d.model = "model"
	for _, invalid := range []string{"http://127.0.0.1:1234/v1", "https://user:key@invalid.example", "https://api.example/v1?password=x", "https://api.example/v1/chat/completions", "https://localhost:0", "https://api.example/v1/../v2"} {
		d.connection.BaseURL = invalid
		s.prepareLanguageTest()
		if d.probe != nil || d.resolved().registered() {
			t.Fatal("unsafe route accepted")
		}
	}
	s.dismissSettingsModal()
	if d.draft != "" || d.connection.ID != "" {
		t.Fatal("draft retained")
	}
}
func TestLanguageLocalConnections(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	for _, kind := range []string{"ollama", "magpie", "lmStudio"} {
		s.openSettingsModal(languageTemplate("add-" + kind).modal())
		d.model = "local/model:4b"
		p := d.resolved()
		if !p.local() || !p.accepts(d.model) || kind == "ollama" && p.accepts("bad:cloud") {
			t.Fatal(kind)
		}
		s.prepareLanguageTest()
		if d.probe == nil {
			t.Fatal(kind, "preview")
		}
		cfg, err := d.probe.cloud.clientConfig(context.Background(), false)
		testutil.NoError(t, err)
		if !cfg.AllowLoopbackHTTP || cfg.CustomProtocol != kind || cfg.APIKey != "" || !strings.HasPrefix(cfg.Endpoint, "http://127.0.0.1:") {
			t.Fatal(kind, "route")
		}
		_, err = textpolish.NewClient(cfg)
		testutil.NoError(t, err)
		d.cancelProbe()
		finishPluginSave(t, s, false)
		s.openSettingsModal(p.modal())
		if kind == "lmStudio" {
			d.draft = "synthetic-lm-token"
			finishPluginSave(t, s, false)
			s.openSettingsModal(p.modal())
			s.prepareLanguageTest()
			cfg, err = d.probe.cloud.clientConfig(context.Background(), false)
			testutil.NoError(t, err)
			if cfg.APIKey != "synthetic-lm-token" {
				t.Fatal("lost optional token")
			}
			d.cancelProbe()
		}
		finishPluginSave(t, s, true)
	}
}
func TestLanguageCatalogOwnedByDraft(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	s.openSettingsModal(deepSeekModal)
	d.draft = "synthetic"
	done := make(chan func(), 1)
	load := func(ctx context.Context, cfg textpolish.Config) ([]textpolish.ModelOption, error) {
		policy := privacy.CurrentPolicy(cfg.Policy)
		if !policy.AllowCatalogProbe || policy.AllowCloudTextPolish || cfg.Model != "" || cfg.APIKey != "synthetic" {
			t.Error("wrong catalog scope")
		}
		return []textpolish.ModelOption{{ID: "new-model", Name: "Another"}}, nil
	}
	run := func() func() {
		s.loadLanguageCatalog(load, func(f func()) { done <- f })
		select {
		case f := <-done:
			return f
		case <-time.After(2 * time.Second):
			t.Fatal("no response")
		}
		return nil
	}
	f := run()
	d.draft = "other"
	f()
	if len(d.catalog.options) != 0 {
		t.Fatal("accepted wrong key catalog")
	}
	d.draft = "synthetic"
	f = run()
	s.dismissSettingsModal()
	s.openSettingsModal(deepSeekModal)
	d.draft = "synthetic"
	f()
	if len(d.catalog.options) != 0 {
		t.Fatal("accepted old sheet")
	}
	run()()
	if len(d.catalog.options) != 1 || d.model != deepSeekFlash || d.probe != nil {
		t.Fatal("catalog did not load independently")
	}
	s.dismissSettingsModal()
}
func TestLanguagePresetTwoAccounts(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	s.openSettingsModal(deepSeekModal)
	d.draft = "first"
	finishPluginSave(t, s, false)
	s.openSettingsModal(languageTemplate("add-deepseek").modal())
	d.connection.Name = "Second"
	d.draft = "second"
	d.model = "user-entered-model"
	p := d.resolved()
	if p.host != deepSeekHost || p.account() == p.host {
		t.Fatal("misbound second preset")
	}
	finishPluginSave(t, s, false)
	store, _ := d.openStore()
	one, _ := store.Get(deepSeekHost)
	two, _ := store.Get(p.account())
	if one != "first" || two != "second" || d.selection.Active != "deepseek" {
		t.Fatal("same-host credential isolation")
	}
}

func TestLanguageLocalPanelThroughCatalogAndConfirmedInference(t *testing.T) {
	for _, kind := range []string{"ollama", "magpie", "lmStudio"} {
		t.Run(kind, func(t *testing.T) {
			s := demoHost(t)
			s.page = pagePlugins
			d := s.languageModels
			var posts, gets, identities atomic.Int32
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if kind == "magpie" && r.URL.Path == "/api/hello" && r.Method == "GET" {
					identities.Add(1)
					io.WriteString(w, `{"name":"magpie","version":"1"}`)
					return
				}
				key := map[string]string{"magpie": "Bearer magpie-mimac", "lmStudio": "Bearer synthetic"}[kind]
				if r.Header.Get("Authorization") != key {
					t.Error("unexpected token")
				}
				if r.Method == "GET" {
					gets.Add(1)
					if kind == "ollama" && r.URL.Path == "/api/tags" {
						io.WriteString(w, `{"models":[{"name":"selected"}]}`)
						return
					}
					if kind != "ollama" && r.URL.Path == "/v1/models" {
						io.WriteString(w, `{"data":[{"id":"selected"}]}`)
						return
					}
				} else if r.Method == "POST" && r.URL.Path == "/v1/chat/completions" {
					posts.Add(1)
					raw, _ := io.ReadAll(r.Body)
					if !strings.Contains(string(raw), demoText) || !strings.Contains(string(raw), `"model":"selected"`) {
						t.Error("wrong sample")
					}
					io.WriteString(w, `{"model":"selected","choices":[{"index":0,"message":{"role":"assistant","content":"今天下午三点开会。请带上会议资料。"},"finish_reason":"stop"}]}`)
					return
				}
				t.Error("unrecognized request", r.Method, r.URL.Path)
				w.WriteHeader(404)
			}))
			defer service.Close()
			s.openSettingsModal(languageTemplate("add-" + kind).modal())
			d.connection.BaseURL = service.URL + "/v1"
			if kind == "lmStudio" {
				d.draft = "synthetic"
			}
			done := make(chan func(), 1)
			s.loadLanguageCatalog(textpolish.LoadModels, func(f func()) { done <- f })
			select {
			case f := <-done:
				f()
			case <-time.After(3 * time.Second):
				t.Fatal("catalog timed out")
			}
			if len(d.catalog.options) != 1 || gets.Load() != 1 || d.model != "" {
				t.Fatal("catalog failed", d.catalog.message)
			}
			d.model = d.catalog.options[0].ID
			s.prepareLanguageTest()
			if d.probe == nil || posts.Load() != 0 {
				t.Fatal("confirmation gate")
			}
			v := d.probe.Snapshot()
			if !d.probe.ConfirmAndRun(v.ReqSeq) {
				t.Fatal("not confirmed")
			}
			deadline := time.Now().Add(3 * time.Second)
			for d.probe.Snapshot().State == ManualPolishRunning && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			v = d.probe.Snapshot()
			if v.State != ManualPolishReady || posts.Load() != 1 || kind == "magpie" && identities.Load() != 2 {
				t.Fatal("test failed", v.Reason, posts.Load(), identities.Load())
			}
			provider := d.resolved()
			d.cancelProbe()
			if kind == "lmStudio" {
				d.draft = "replacement"
			}
			finishPluginSave(t, s, false)
			if d.tested[provider.id] != (kind != "lmStudio") {
				t.Fatal("test result did not follow the exact draft")
			}
			s.openSettingsModal(provider.modal())
			d.model = "changed"
			finishPluginSave(t, s, false)
			if d.tested[provider.id] {
				t.Fatal("model change inherited readiness")
			}
		})
	}
}

func TestLanguageSavedDoesNotImplyTested(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	d := s.languageModels
	s.openSettingsModal(deepSeekModal)
	d.draft = "fixture-only"
	finishPluginSave(t, s, false)
	p := languageProviderFor("deepseek")
	view := ui.NewTester(func(c *ui.Context) { s.languagePluginCard(c, appAppearance(false, 0), p) }, 360, 90)
	view.Frame()
	t.Log(view.Texts())
	if view.HasText("✓") || view.HasText("已就绪") {
		t.Fatal("saved but untested key has a ready mark")
	}
}
