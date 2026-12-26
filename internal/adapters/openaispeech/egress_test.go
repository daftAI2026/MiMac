// [INPUT] Synthetic PCM and a local multipart receiver.
// [OUTPUT] Independent ASR, glossary and probe request counts.
// [POS] HTTP speech adapter egress regression.
package openaispeech

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/privacy"
)

func TestSpeechEgress(t *testing.T) {
	var hits atomic.Uint64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost {
			t.Error("expected POST")
		}
		io.WriteString(w, `{"text":"ok"}`)
	}))
	defer server.Close()
	c, err := NewClient(Config{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	p := privacy.EgressPolicy{StrictLocalOnly: true, AllowCloudASR: true, AllowCatalogProbe: true}
	c.Policy = func() privacy.EgressPolicy { return p }
	check := func(err, want error, blocked, sent uint64) {
		t.Helper()
		if !errors.Is(err, want) || c.Blocked() != blocked || c.Forwarded() != sent || hits.Load() != sent {
			t.Fatalf("err=%v blocked=%d forwarded=%d hits=%d", err, c.Blocked(), c.Forwarded(), hits.Load())
		}
	}
	check(drainHotwords(t, c.NewSink()), privacy.ErrLocalOnlyBlocked, 1, 0)
	check(c.TestConnection(t.Context()), privacy.ErrLocalOnlyBlocked, 2, 0)
	p = privacy.EgressPolicy{AllowCloudASR: true}
	check(c.TestConnection(t.Context()), privacy.ErrEgressDenied, 3, 0)
	check(drainHotwords(t, c.NewSink()), nil, 3, 1)
	p = privacy.EgressPolicy{AllowCatalogProbe: true}
	check(drainHotwords(t, c.NewSink()), privacy.ErrEgressDenied, 4, 1)
	check(c.TestConnection(t.Context()), nil, 4, 2)
}

func TestSpeechGlossaryEgress(t *testing.T) {
	var hits atomic.Uint64
	c := hotwordClient(t, Config{}, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.FormValue("keywords[]") != "测试" {
			t.Error("missing glossary")
		}
		io.WriteString(w, `{"text":"ok"}`)
	})
	upload := func() error {
		return drainHotwords(t, c.NewSinkWithHotwords(HotwordOptions{Words: []string{"测试"}}))
	}
	p := privacy.EgressPolicy{AllowCloudASR: true}
	c.Policy = func() privacy.EgressPolicy { return p }
	if err := upload(); !errors.Is(err, privacy.ErrEgressDenied) {
		t.Fatal(err)
	}
	p = privacy.EgressPolicy{AllowCloudGlossaryHint: true}
	if err := upload(); !errors.Is(err, privacy.ErrEgressDenied) {
		t.Fatal(err)
	}
	p.AllowCloudASR = true
	reads := 0
	c.Policy = func() privacy.EgressPolicy {
		reads++
		p.AllowCloudGlossaryHint = reads != 2
		return p
	}
	if err := upload(); !errors.Is(err, privacy.ErrEgressDenied) || hits.Load() != 0 || c.Blocked() != 3 || c.Forwarded() != 0 {
		t.Fatalf("err=%v blocked=%d forwarded=%d hits=%d", err, c.Blocked(), c.Forwarded(), hits.Load())
	}
	if err := upload(); err != nil || hits.Load() != 1 || c.Forwarded() != 1 || c.Blocked() != 3 {
		t.Fatalf("err=%v blocked=%d forwarded=%d hits=%d", err, c.Blocked(), c.Forwarded(), hits.Load())
	}
}
