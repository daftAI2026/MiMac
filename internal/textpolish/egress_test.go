// [INPUT] Synthetic completed text and a local TLS SSE receiver.
// [OUTPUT] Cloud policy, phase and explicit local-worker regressions.
// [POS] Text polishing transport boundary.
package textpolish

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/privacy"
)

func TestCloudPolishEgress(t *testing.T) {
	var hits, dials atomic.Uint64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost || r.Header.Get("Accept") != "text/event-stream" {
			t.Error("unexpected request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, event(0, `"role":"assistant","content":"你好"`, "null")+event(0, "", `"stop"`)+done)
	}))
	defer server.Close()
	// Keep the production cloud endpoint checks. Only replace the final dial
	// with a connection to the fixture using its own trusted certificate.
	u := url.URL{Scheme: "https", Host: "worker.invalid", Path: route}
	p := privacy.EgressPolicy{StrictLocalOnly: true, AllowCloudTextPolish: true}
	cfg := Config{Endpoint: u.String(), Model: "fixed", Stream: true, AllowLoopbackHTTP: true, Policy: func() privacy.EgressPolicy { return p }}
	newCloud := func(phase privacy.EgressPhase) *Client {
		t.Helper()
		cfg.Phase = phase
		c, err := NewClient(cfg)
		if err != nil {
			t.Fatal(err)
		}
		c.transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		c.transport.TLSClientConfig.ServerName = "127.0.0.1"
		c.transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}
		return c
	}
	req := authorized("你好")
	req.Mode = ModeAutoCloudExplicit
	reject := func(c *Client, want error, blocked uint64) {
		t.Helper()
		resp, err := c.Polish(t.Context(), req)
		if !errors.Is(err, want) || resp.Candidate != "" || c.Blocked() != blocked || c.Forwarded() != 0 || dials.Load() != 0 || hits.Load() != 0 {
			t.Fatalf("err=%v blocked=%d forwarded=%d dials=%d hits=%d", err, c.Blocked(), c.Forwarded(), dials.Load(), hits.Load())
		}
	}
	c := newCloud(0)
	reject(c, privacy.ErrLocalOnlyBlocked, 1)
	p = privacy.EgressPolicy{AllowCloudASR: true}
	reject(c, privacy.ErrEgressDenied, 2)
	p = privacy.EgressPolicy{AllowCloudTextPolish: true}
	for _, phase := range []privacy.EgressPhase{privacy.PhaseWarmup, privacy.PhasePreStop, privacy.PhaseUserInitiated} {
		reject(newCloud(phase), privacy.ErrEgressDenied, 1)
	}
	req.ScopedTerms = []string{"你好"}
	reject(c, privacy.ErrEgressDenied, 3)
	req.ScopedTerms = nil
	resp, err := c.Polish(t.Context(), req)
	if err != nil || resp.Candidate != "你好" || c.Blocked() != 3 || c.Forwarded() != 1 || dials.Load() != 1 || hits.Load() != 1 {
		t.Fatalf("err=%v blocked=%d forwarded=%d dials=%d hits=%d", err, c.Blocked(), c.Forwarded(), dials.Load(), hits.Load())
	}
	p.AllowCloudGlossaryHint = true
	req.ScopedTerms = []string{"你好"}
	if _, err := c.Polish(t.Context(), req); err != nil || c.Forwarded() != 2 || c.Blocked() != 3 || hits.Load() != 2 || dials.Load() != 2 {
		t.Fatalf("glossary err=%v forwarded=%d hits=%d", err, c.Forwarded(), hits.Load())
	}
}

func TestLoopbackPolishIsLocal(t *testing.T) {
	privacy.SetDefaultPolicy(func() privacy.EgressPolicy { return privacy.EgressPolicy{StrictLocalOnly: true} })
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	c, hits := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply("你好"))
	})
	req := authorized("你好")
	req.Mode = ModeAutoLocal
	if _, err := c.Polish(t.Context(), req); err != nil || hits.Load() != 1 || c.Blocked() != 0 || c.Forwarded() != 0 {
		t.Fatalf("local worker err=%v calls=%d", err, hits.Load())
	}
}
