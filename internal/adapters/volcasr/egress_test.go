// [INPUT] Local WebSocket receiver and synthetic credentials.
// [OUTPUT] Dial, TCP connection and upgrade counts under live policy changes.
// [POS] Streaming and recorded speech egress regression.
package volcasr

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/privacy"
)

func TestWebSocketEgress(t *testing.T) {
	var hits, connections atomic.Uint64
	handler := websocket.Handler(func(ws *websocket.Conn) {
		_ = ws.SetDeadline(time.Now().Add(2 * time.Second))
		if _, ok := readClientFrame(t, ws, 0x11, 1); !ok {
			return
		}
		if err := websocket.Message.Send(ws, serverFrame(0x91, 1, []byte(`{}`), true)); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler.ServeHTTP(w, r)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	cfg := Config{Endpoint: strings.Replace(server.URL, "http", "ws", 1), AuthMode: AuthAPIKey}
	creds := Credentials{APIKey: "test-key"}
	p := privacy.EgressPolicy{StrictLocalOnly: true, AllowCloudASR: true, AllowCloudGlossaryHint: true, AllowCatalogProbe: true}
	c := &Client{Policy: func() privacy.EgressPolicy { return p }}
	ctx := t.Context()
	open := func(hints bool) error {
		var s *Sink
		var err error
		if hints {
			s, err = c.OpenWithHotwords(ctx, cfg, creds, []string{"测试"})
		} else {
			s, err = c.Open(ctx, cfg, creds)
		}
		if s != nil {
			_ = s.Close()
		}
		return err
	}
	check := func(err, want error, blocked, sent uint64) {
		t.Helper()
		if !errors.Is(err, want) || c.Blocked() != blocked || c.Forwarded() != sent || hits.Load() != sent || connections.Load() != sent {
			t.Fatalf("err=%v blocked=%d forwarded=%d connections=%d hits=%d", err, c.Blocked(), c.Forwarded(), connections.Load(), hits.Load())
		}
	}
	check(open(false), privacy.ErrLocalOnlyBlocked, 1, 0)
	check(open(true), privacy.ErrLocalOnlyBlocked, 2, 0)
	check(c.TestConnection(ctx, cfg, creds), privacy.ErrLocalOnlyBlocked, 3, 0)
	_, err := c.TranscribeRecorded(ctx, cfg, creds, []int16{1})
	check(err, privacy.ErrLocalOnlyBlocked, 4, 0)
	p = privacy.EgressPolicy{AllowCloudASR: true}
	check(open(true), privacy.ErrEgressDenied, 5, 0)
	check(c.TestConnection(ctx, cfg, creds), privacy.ErrEgressDenied, 6, 0)
	check(open(false), nil, 6, 1)
	p.AllowCloudGlossaryHint = true
	check(open(true), nil, 6, 2)
	p = privacy.EgressPolicy{AllowCatalogProbe: true}
	check(open(false), privacy.ErrEgressDenied, 7, 2)
	check(c.TestConnection(ctx, cfg, creds), nil, 7, 3)
}
