package openaispeech

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestConfigNormalizationAndSecret(t *testing.T) {
	for _, endpoint := range []string{"http://example.com/v1", "ftp://localhost", "https://user:secret@host/v1", "https://host/v1?key=secret", "https://host/v1#secret", "http://127.0.0.1.evil/v1", "https://host:99999/v1", "https://host/v1?"} {
		if _, err := (Config{BaseURL: endpoint}).Normalize(); !errors.Is(err, ErrInvalidConfig) || strings.Contains(err.Error(), "secret") {
			t.Errorf("endpoint %q: %v", endpoint, err)
		}
	}
	for _, endpoint := range []string{"http://localhost:8080/v1", "http://127.0.0.2/v1", "http://[::1]/v1", "https://example.com/api/v1"} {
		cfg, err := (Config{BaseURL: endpoint + "/"}).Normalize()
		if err != nil || cfg.BaseURL != endpoint || cfg.Model == "" || cfg.MaxAudioBytes <= 0 || cfg.Timeout <= 0 {
			t.Errorf("config for %s: %+v, %v", endpoint, cfg, err)
		}
	}
	cfg, err := (Config{APIKey: "synthetic-secret"}).Normalize()
	data, jsonErr := json.Marshal(cfg)
	if err != nil || jsonErr != nil || cfg.BaseURL != "https://api.openai.com/v1" || strings.Contains(string(data), "synthetic-secret") || strings.Contains(strings.TrimSpace(cfg.String()), "synthetic-secret") {
		t.Fatal("invalid defaults or leaked credentials")
	}
}

func TestTranscriptionMultipart(t *testing.T) {
	for _, tc := range []struct{ name, key, contentType, response string }{
		{"json", "synthetic-token", "application/json", `{"text":"你好"}`},
		{"local plain text", "", "text/plain; charset=utf-8", "你好\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/audio/transcriptions" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				wantAuth := ""
				if tc.key != "" {
					wantAuth = "Bearer " + tc.key
				}
				if r.Header.Get("Authorization") != wantAuth {
					t.Error("incorrect Authorization header")
				}
				reader, err := r.MultipartReader()
				if err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				fields := map[string]string{}
				for {
					part, err := reader.NextPart()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Error(err)
						return
					}
					data, err := io.ReadAll(part)
					if err != nil {
						t.Error(err)
						return
					}
					fields[part.FormName()] = string(data)
					if part.FormName() == "file" && (part.FileName() != "audio.wav" || part.Header.Get("Content-Type") != "audio/wav") {
						t.Error("incorrect WAV part metadata")
					}
				}
				if fields["model"] != "test-model" || fields["language"] != "zh" || fields["prompt"] != "词表" {
					t.Error("transcription fields missing")
				}
				checkWAV(t, []byte(fields["file"]))
				w.Header().Set("Content-Type", tc.contentType)
				fmt.Fprint(w, tc.response)
			}))
			defer srv.Close()
			sink := testSink(t, Config{BaseURL: srv.URL + "/v1", Model: "test-model", Language: "zh", Prompt: "词表", APIKey: tc.key})
			testutil.NoError(t, sink.TryWrite([]int16{-32768, 32767}))
			if _, present, _ := sink.Transcript(); present {
				t.Fatal("transcript before drain")
			}
			testutil.NoError(t, sink.Drain(t.Context()))
			if got, present, err := sink.Transcript(); got != "你好" || !present || err != nil {
				t.Fatalf("transcript = %q, %v, %v", got, present, err)
			}
		})
	}
}

func checkWAV(t *testing.T, wav []byte) {
	t.Helper()
	u16 := binary.LittleEndian.Uint16
	u32 := binary.LittleEndian.Uint32
	if len(wav) != 48 || string(wav[:4]) != "RIFF" || u32(wav[4:]) != 40 || string(wav[8:16]) != "WAVEfmt " ||
		u32(wav[16:]) != 16 || u16(wav[20:]) != 1 || u16(wav[22:]) != 1 || u32(wav[24:]) != 16000 ||
		u32(wav[28:]) != 32000 || u16(wav[32:]) != 2 || u16(wav[34:]) != 16 ||
		string(wav[36:40]) != "data" || u32(wav[40:]) != 4 || u16(wav[44:]) != 0x8000 || u16(wav[46:]) != 0x7fff {
		t.Errorf("unexpected WAV: % x", wav)
	}
}

func TestTranscriptionErrors(t *testing.T) {
	for status, expected := range map[int]error{401: ErrUnauthorized, 429: ErrRateLimited, 503: ErrServer, 400: ErrRequest, 200: ErrResponse} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Finish the upload before closing this single-use connection.
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":"synthetic-secret"}`)
			}))
			defer srv.Close()
			sink := testSink(t, Config{BaseURL: srv.URL, APIKey: "synthetic-secret"})
			_ = sink.TryWrite([]int16{1})
			if err := sink.Drain(t.Context()); !errors.Is(err, expected) || strings.Contains(err.Error(), "synthetic-secret") {
				t.Errorf("drain = %v, want sanitized %v", err, expected)
			}
		})
	}
}

func TestDrainCancellationAndTimeout(t *testing.T) {
	for _, mode := range []string{"caller", "close", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			received, disconnected := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				close(received)
				<-r.Context().Done()
				close(disconnected)
			}))
			defer srv.Close()
			timeout := 3 * time.Second
			if mode == "timeout" {
				timeout = 150 * time.Millisecond
			}
			sink := testSink(t, Config{BaseURL: srv.URL, Timeout: timeout})
			_ = sink.TryWrite([]int16{1})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- sink.Drain(ctx) }()
			waitSignal(t, received)
			expected := context.Canceled
			switch mode {
			case "caller":
				cancel()
			case "close":
				testutil.NoError(t, sink.Close())
			case "timeout":
				expected = context.DeadlineExceeded
			}
			select {
			case err := <-done:
				if !errors.Is(err, expected) || (mode == "timeout" && !errors.Is(err, ErrNetwork)) {
					t.Fatalf("Drain = %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Drain did not return")
			}
			waitSignal(t, disconnected)
			if _, present, _ := sink.Transcript(); present {
				t.Fatal("cancelled upload produced a result")
			}
		})
	}
}

func TestBoundedAudioAndRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect forwarded audio")
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/overflow/audio/transcriptions" {
			t.Error("oversize audio uploaded")
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	sink := testSink(t, Config{BaseURL: srv.URL + "/overflow", MaxAudioBytes: 4})
	testutil.NoError(t, sink.TryWrite([]int16{1, 2}))
	if err := sink.TryWrite([]int16{3}); !errors.Is(err, ErrAudioTooLong) {
		t.Fatal(err)
	}
	if err := sink.Drain(t.Context()); !errors.Is(err, ErrAudioTooLong) {
		t.Fatal(err)
	}
	redirect := testSink(t, Config{BaseURL: srv.URL})
	_ = redirect.TryWrite([]int16{1})
	if err := redirect.Drain(t.Context()); !errors.Is(err, ErrRequest) {
		t.Fatal(err)
	}
}

func testSink(t *testing.T, config Config) *Sink {
	t.Helper()
	client, err := NewClient(config)
	testutil.NoError(t, err)
	sink := client.NewSink()
	t.Cleanup(func() { _ = sink.Close() })
	return sink
}

func waitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for HTTP handler")
	}
}

func TestNetworkFailureAndBoundedResponse(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	sink := testSink(t, Config{BaseURL: closed.URL})
	_ = sink.TryWrite([]int16{1})
	if err := sink.Drain(t.Context()); !errors.Is(err, ErrNetwork) || strings.Contains(err.Error(), closed.URL) {
		t.Fatalf("network failure = %v", err)
	}

	for _, response := range []string{
		strings.Repeat("x", maxResponseBytes+1), "synthetic-secret", `{"text":"synthetic-secret"}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The client closes after each response. Consume the upload so
			// closing the test connection cannot truncate the bounded response.
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
				http.Error(w, "fixture could not read request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, response)
		}))
		sink := testSink(t, Config{BaseURL: srv.URL, APIKey: "synthetic-secret"})
		_ = sink.TryWrite([]int16{1})
		err := sink.Drain(t.Context())
		srv.Close()
		if !errors.Is(err, ErrResponse) || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatalf("response failure = %v", err)
		}
	}
}
