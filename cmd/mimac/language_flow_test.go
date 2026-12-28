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

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/textpolish"
)

func TestLanguageInlineProbeFlow(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || !strings.Contains(string(raw), demoText) {
			t.Error("wrong sample")
		}
		if calls.Add(1) == 1 {
			started <- struct{}{}
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"chosen","choices":[{"index":0,"message":{"role":"assistant","content":"今天下午三点开会。请带上会议资料。"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	defer close(release)
	s.openSettingsModal(languageTemplate("add-lmStudio").modal())
	defer s.dismissSettingsModal()
	d := s.languageModels
	d.draft = "fixture-only"
	d.connection.BaseURL = srv.URL + "/v1"
	d.model = "chosen"
	a := appAppearance(false, 0)
	modal := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 600, 510)
	modal.Frame()
	if calls.Load() != 0 {
		t.Fatal("request before click")
	}
	testutil.NoError(t, modal.Click("测试连接"))
	modal.Frame()
	if !modal.HasText("模型 ID") || !modal.HasText("保存") || modal.HasText("确认发送") || modal.HasText("返回配置") {
		t.Fatal("test replaced configuration", modal.Texts())
	}
	old := d.probe
	if old == nil || old.Snapshot().State != ManualPolishRunning || !modal.HasText("取消测试") {
		t.Fatal("test not running in place", modal.Texts())
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("test never arrived")
	}
	if !s.settingsModalContent(nil, a, s.settingsModalID).footer().primaryDisabled {
		t.Fatal("save enabled during probe")
	}
	d.model = "changed"
	modal.Frame()
	if d.probe != nil || old.Snapshot().State != ManualPolishIdle || calls.Load() != 1 {
		t.Fatal("stale confirmation")
	}
}

func TestLanguageDirectoryState(t *testing.T) {
	s := demoHost(t)
	s.page = pagePlugins
	s.openSettingsModal(deepSeekModal)
	defer s.dismissSettingsModal()
	d := s.languageModels
	d.draft = "fixture-only"
	run := func(e error) {
		done := make(chan func(), 1)
		s.loadLanguageCatalog(func(context.Context, textpolish.Config) ([]textpolish.ModelOption, error) {
			return []textpolish.ModelOption{{ID: "demo-model"}}, e
		}, func(f func()) { done <- f })
		select {
		case f := <-done:
			f()
		case <-time.After(2 * time.Second):
			t.Fatal("no result")
		}
	}
	run(nil)
	d.model = "hand-picked"
	d.manualID = true
	run(nil)
	if !d.manualID || d.model != "hand-picked" {
		t.Error("catalog replaced manual edit")
	}
	for _, tt := range []struct {
		err  error
		want string
	}{{textpolish.ErrCredential, "密钥"}, {textpolish.ErrRateLimit, "频繁"}, {context.DeadlineExceeded, "超时"}, {textpolish.ErrInvalidModelCatalog, "格式"}, {errors.New("private input"), "网络"}} {
		run(tt.err)
		if !strings.Contains(d.catalog.message, tt.want) || strings.Contains(d.catalog.message, "private input") || len(d.catalog.options) != 1 {
			t.Errorf("unexpected catalog error/eviction: %q options=%d", d.catalog.message, len(d.catalog.options))
		}
	}
}
