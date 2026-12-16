// [INPUT] Mock Seed-ASR upgrades and start acknowledgement frames.
// [OUTPUT] Authentication, deadline, and no-audio regressions for connection probes.
// [POS] Streaming cloud adapter probe tests.
package volcasr

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/voicetools"
)

func TestConnectionProbeWireCredentialsAndNoAudio(t *testing.T) {
	for _, tc := range []struct {
		name        string
		authMode    AuthMode
		credentials Credentials
	}{
		{"legacy", AuthLegacy, Credentials{AppID: "test-app", AccessToken: "legacy-token"}},
		{"api key", AuthAPIKey, Credentials{APIKey: "api-key-token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
				_ = ws.SetDeadline(time.Now().Add(2 * time.Second))
				headers := ws.Request().Header
				if tc.authMode == AuthLegacy {
					if headers.Get("X-Api-App-Key") != tc.credentials.AppID ||
						headers.Get("X-Api-Access-Key") != tc.credentials.AccessToken ||
						headers.Get("X-Api-Key") != "" || headers.Get("X-Api-Sequence") != "" {
						t.Error("legacy probe sent the wrong credential headers")
					}
				} else if headers.Get("X-Api-Key") != tc.credentials.APIKey ||
					headers.Get("X-Api-Sequence") != "-1" || headers.Get("X-Api-App-Key") != "" ||
					headers.Get("X-Api-Access-Key") != "" {
					t.Error("API-key probe sent the wrong credential headers")
				}
				if headers.Get("X-Api-Resource-Id") != DefaultResourceID ||
					headers.Get("X-Api-Connect-Id") == "" ||
					headers.Get("X-Api-Request-Id") != headers.Get("X-Api-Connect-Id") {
					t.Error("probe omitted request identity or resource headers")
				}

				start, ok := readClientFrame(t, ws, 0x11, 1)
				if !ok || !bytes.Contains(start, []byte(`"model_name":"bigmodel"`)) ||
					!bytes.Contains(start, []byte(`"format":"pcm"`)) ||
					!bytes.Contains(start, []byte(`"rate":16000`)) {
					t.Error("probe did not reuse the Seed-ASR start request")
					return
				}
				if err := websocket.Message.Send(ws, serverFrame(0x91, 1, []byte(`{}`), true)); err != nil {
					t.Errorf("send acknowledgement: %v", err)
					return
				}
				var unexpected []byte
				if err := websocket.Message.Receive(ws, &unexpected); err == nil && len(unexpected) != 0 {
					t.Error("connection probe sent an audio frame")
				}
			}))
			defer server.Close()

			endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
			err := TestConnection(t.Context(), Config{Endpoint: endpoint, AuthMode: tc.authMode}, tc.credentials)
			if err != nil {
				t.Fatalf("TestConnection() = %v", err)
			}
		})
	}
}

func TestConnectionProbeClassifiesFailures(t *testing.T) {
	t.Run("missing credentials", func(t *testing.T) {
		err := TestConnection(t.Context(), Config{}, Credentials{})
		if !errors.Is(err, voicetools.ErrProbeAuthentication) {
			t.Fatalf("TestConnection() = %v, want authentication classification", err)
		}
	})

	t.Run("invalid endpoint", func(t *testing.T) {
		err := TestConnection(t.Context(), Config{Endpoint: "https://example.com"},
			Credentials{AppID: "test-app", AccessToken: "legacy-token"})
		if !errors.Is(err, voicetools.ErrProbeEndpoint) {
			t.Fatalf("TestConnection() = %v, want endpoint classification", err)
		}
	})

	t.Run("provider error", func(t *testing.T) {
		server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
			_, _ = readClientFrame(t, ws, 0x11, 1)
			_ = websocket.Message.Send(ws, serverFrame(0xf0, 45000001, []byte("private provider body"), true))
		}))
		defer server.Close()
		endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
		err := TestConnection(t.Context(), Config{Endpoint: endpoint},
			Credentials{AppID: "test-app", AccessToken: "private-token"})
		if !errors.Is(err, voicetools.ErrProbeServer) || strings.Contains(err.Error(), "private") ||
			strings.Contains(err.Error(), "45000001") {
			t.Fatalf("TestConnection() = %v, want sanitized provider classification", err)
		}
	})

	t.Run("rejected handshake", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "private provider body", http.StatusNotFound)
		}))
		defer server.Close()
		endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
		err := TestConnection(t.Context(), Config{Endpoint: endpoint},
			Credentials{AppID: "test-app", AccessToken: "private-token"})
		if !errors.Is(err, voicetools.ErrProbeEndpoint) || strings.Contains(err.Error(), "private") ||
			strings.Contains(err.Error(), "private-token") {
			t.Fatalf("TestConnection() = %v, want sanitized endpoint classification", err)
		}
	})

	for _, tc := range []struct {
		name   string
		status int
		want   error
	}{
		{"remote authentication", http.StatusUnauthorized, voicetools.ErrProbeAuthentication},
		{"remote forbidden", http.StatusForbidden, voicetools.ErrProbeAuthentication},
		{"remote endpoint", http.StatusNotFound, voicetools.ErrProbeEndpoint},
		{"remote redirect", http.StatusTemporaryRedirect, voicetools.ErrProbeEndpoint},
		{"remote rate limit", http.StatusTooManyRequests, voicetools.ErrProbeRateLimit},
		{"remote provider", http.StatusBadGateway, voicetools.ErrProbeServer},
		{"remote timeout", http.StatusGatewayTimeout, voicetools.ErrProbeTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("private-token provider body"))
			}))
			defer server.Close()
			endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
			err := TestConnection(t.Context(), Config{Endpoint: endpoint},
				Credentials{AppID: "test-app", AccessToken: "private-token"})
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "private") {
				t.Fatalf("TestConnection() = %v, want sanitized %v", err, tc.want)
			}
		})
	}

	t.Run("network failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
		server.Close()
		err := TestConnection(t.Context(), Config{Endpoint: endpoint},
			Credentials{AppID: "test-app", AccessToken: "legacy-token"})
		if !errors.Is(err, voicetools.ErrProbeNetwork) {
			t.Fatalf("TestConnection() = %v, want network classification", err)
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		received, done := make(chan struct{}), make(chan struct{})
		server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
			defer close(done)
			_, _ = readClientFrame(t, ws, 0x11, 1)
			close(received)
			var ignored []byte
			_ = websocket.Message.Receive(ws, &ignored)
		}))
		defer server.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() {
			endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
			result <- TestConnection(ctx, Config{Endpoint: endpoint},
				Credentials{AppID: "test-app", AccessToken: "legacy-token"})
		}()
		waitConnectionProbeSignal(t, received)
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("TestConnection() = %v, want context.Canceled", err)
		}
		waitConnectionProbeSignal(t, done)
	})

	t.Run("caller timeout waiting for acknowledgement", func(t *testing.T) {
		received, done := make(chan struct{}), make(chan struct{})
		server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
			defer close(done)
			_, _ = readClientFrame(t, ws, 0x11, 1)
			close(received)
			var ignored []byte
			_ = websocket.Message.Receive(ws, &ignored)
		}))
		defer server.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		endpoint := strings.Replace(server.URL, "http://", "ws://", 1)
		err := TestConnection(ctx, Config{Endpoint: endpoint},
			Credentials{AppID: "test-app", AccessToken: "legacy-token"})
		if !errors.Is(err, voicetools.ErrProbeTimeout) {
			t.Fatalf("TestConnection() = %v, want timeout classification", err)
		}
		waitConnectionProbeSignal(t, received)
		waitConnectionProbeSignal(t, done)
	})

	t.Run("caller cancellation before dial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := TestConnection(ctx, Config{}, Credentials{AppID: "test-app", AccessToken: "legacy-token"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("TestConnection() = %v, want context.Canceled", err)
		}
	})
}

func waitConnectionProbeSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("probe did not complete the mocked handshake step")
	}
}

func TestRejectedUpgradeDoesNotWaitForBody(t *testing.T) {
	for _, mode := range []string{"live", "recorded", "probe"} {
		t.Run(mode, func(t *testing.T) {
			closed := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(closed)
				w.Header().Set("Content-Length", "4096")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("private response"))
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer srv.Close()
			cfg := Config{Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http") + "/private-path"}
			creds := Credentials{AppID: "test-app", AccessToken: "private-token"}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			start := time.Now()
			var err error
			want := ErrConnect
			switch mode {
			case "live":
				_, err = Open(ctx, cfg, creds)
			case "recorded":
				_, err = TranscribeRecorded(ctx, cfg, creds, []int16{1})
			case "probe":
				want = voicetools.ErrProbeAuthentication
				err = TestConnection(ctx, cfg, creds)
			}
			t.Logf("upgrade rejected to return %.3f ms (includes dial)", float64(time.Since(start))/float64(time.Millisecond))
			if !errors.Is(err, want) || strings.Contains(err.Error(), "private") || ctx.Err() != nil {
				t.Errorf("expected prompt, sanitized rejection, got %v", err)
			}
			waitConnectionProbeSignal(t, closed)
		})
	}
}
