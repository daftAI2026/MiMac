// [INPUT] Mock HTTP transcription providers and a quiet synthetic PCM tone.
// [OUTPUT] Wire-contract, cancellation and credential-safe result assertions.
// [POS] Batch cloud adapter probe tests.
package openaispeech

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestConnectionProbeUsesProtocolAndQuietTone(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		protocol   Protocol
		response   string
	}{
		{"OpenAI", "/v1/audio/transcriptions", "", `{"text":""}`},
		{"Groq", "/openai/v1/audio/transcriptions", "", `{"text":""}`},
		{"SiliconFlow", "/v1/audio/transcriptions", "", `{"text":""}`},
		{"custom", "/custom/audio/transcriptions", "", `{"text":""}`},
		{"DashScope Qwen", "/v1/chat/completions", ProtocolQwen, `{"choices":[{"finish_reason":"stop","message":{"content":""}}]}`},
		{"DashScope FunASR", "/v1/services/aigc/multimodal-generation/generation", ProtocolFunASR, `{"output":{"text":"","sentence":{"sentence_end":true}}}`},
		{"ElevenLabs", "/v1/speech-to-text", ProtocolElevenLabs, `{"text":""}`},
		{"Deepgram", "/v1/listen", ProtocolDeepgram, `{"results":{"channels":[{"alternatives":[{"transcript":""}]}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != tc.path {
					t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, tc.path)
				}
				wantAuth := "Bearer synthetic-secret"
				if tc.protocol == ProtocolDeepgram {
					wantAuth = "Token synthetic-secret"
				}
				if tc.protocol == ProtocolElevenLabs {
					wantAuth = ""
				}
				if r.Header.Get("Authorization") != wantAuth ||
					tc.protocol == ProtocolElevenLabs && r.Header.Get("xi-api-key") != "synthetic-secret" {
					t.Error("probe used the wrong authorization scheme")
				}
				var wav []byte
				switch tc.protocol {
				case ProtocolDeepgram:
					if r.Header.Get("Content-Type") != "audio/wav" || r.URL.Query().Get("model") != "probe-model" {
						t.Error("Deepgram protocol settings were not used")
					}
					wav, _ = io.ReadAll(r.Body)
				case ProtocolQwen, ProtocolFunASR:
					var payload any
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Errorf("decode DashScope request: %v", err)
					}
					data := findProbeAudio(payload)
					if !strings.HasPrefix(data, "data:audio/wav;base64,") {
						t.Fatal("DashScope request omitted inline WAV")
					}
					wav, _ = base64.StdEncoding.DecodeString(strings.TrimPrefix(data, "data:audio/wav;base64,"))
				default:
					reader, err := r.MultipartReader()
					testutil.NoError(t, err, "multipart request")
					for {
						part, err := reader.NextPart()
						if err == io.EOF {
							break
						}
						testutil.NoError(t, err, "multipart part")
						data, err := io.ReadAll(part)
						testutil.NoError(t, err, "multipart content")
						if part.FormName() == "file" {
							wav = data
						}
						if part.FormName() == "prompt" {
							t.Error("connection probe sent the configured user prompt")
						}
					}
				}
				checkProbeWAV(t, wav)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()

			baseURL := server.URL
			if tc.protocol == "" {
				baseURL += strings.TrimSuffix(tc.path, "/audio/transcriptions")
			} else {
				baseURL += strings.TrimSuffix(tc.path, map[Protocol]string{
					ProtocolQwen:       "/chat/completions",
					ProtocolFunASR:     "/services/aigc/multimodal-generation/generation",
					ProtocolElevenLabs: "/speech-to-text",
					ProtocolDeepgram:   "/listen",
				}[tc.protocol])
			}
			client, err := NewClient(Config{Protocol: tc.protocol, BaseURL: baseURL, Model: "probe-model", Prompt: "private prompt", APIKey: "synthetic-secret", Timeout: time.Second})
			testutil.NoError(t, err)
			if err := client.TestConnection(t.Context()); err != nil {
				t.Fatalf("TestConnection() = %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("probe sent %d requests, want 1", got)
			}
		})
	}
}

func findProbeAudio(value any) string {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if key == "data" {
				if data, ok := child.(string); ok && strings.HasPrefix(data, "data:audio/wav;base64,") {
					return data
				}
			}
			if found := findProbeAudio(child); found != "" {
				return found
			}
		}
	case []any:
		for _, child := range value {
			if found := findProbeAudio(child); found != "" {
				return found
			}
		}
	}
	return ""
}

func checkProbeWAV(t *testing.T, wav []byte) {
	t.Helper()
	const samples = 8000
	if len(wav) != 44+samples*2 || string(wav[:4]) != "RIFF" ||
		binary.LittleEndian.Uint16(wav[20:22]) != 1 || binary.LittleEndian.Uint16(wav[22:24]) != 1 ||
		binary.LittleEndian.Uint32(wav[24:28]) != 16000 || binary.LittleEndian.Uint16(wav[34:36]) != 16 ||
		binary.LittleEndian.Uint32(wav[40:44]) != samples*2 {
		t.Errorf("probe WAV is not 500 ms of 16 kHz mono PCM16 (%d bytes)", len(wav))
		return
	}
	sample := func(i int) int {
		return int(int16(binary.LittleEndian.Uint16(wav[44+i*2:])))
	}
	if sample(0) != 0 || sample(samples-1) != 0 {
		t.Error("probe tone does not start and end at zero")
	}
	var crossings, peak, edgePeak int
	for i := 1; i < samples; i++ {
		value := sample(i)
		magnitude := max(value, -value)
		peak = max(peak, magnitude)
		if i < 80 || i >= samples-80 {
			edgePeak = max(edgePeak, magnitude)
		}
		if i >= 800 && i < 7200 && sample(i-1) <= 0 && value > 0 {
			crossings++
		}
	}
	if peak < 256 || peak > 512 || edgePeak >= peak/4 || crossings != 176 {
		t.Errorf("probe tone peak=%d edge peak=%d crossings=%d, want quiet 440 Hz tone with fades", peak, edgePeak, crossings)
	}
}

func TestConnectionProbeClassifiesFailuresWithoutProviderBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   error
	}{
		{"credential", http.StatusUnauthorized, voicetools.ErrProbeAuthentication},
		{"forbidden credential", http.StatusForbidden, voicetools.ErrProbeAuthentication},
		{"model", http.StatusBadRequest, voicetools.ErrProbeModel},
		{"unprocessable model", http.StatusUnprocessableEntity, voicetools.ErrProbeModel},
		{"endpoint", http.StatusNotFound, voicetools.ErrProbeEndpoint},
		{"redirect", http.StatusTemporaryRedirect, voicetools.ErrProbeEndpoint},
		{"timeout status", http.StatusGatewayTimeout, voicetools.ErrProbeTimeout},
		{"rate limit", http.StatusTooManyRequests, voicetools.ErrProbeRateLimit},
		{"provider", http.StatusBadGateway, voicetools.ErrProbeServer},
		{"malformed success", http.StatusOK, voicetools.ErrProbeProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var targetRequests atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				targetRequests.Add(1)
				if r.Header.Get("Authorization") != "" {
					t.Error("redirect forwarded credentials")
				}
			}))
			defer target.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Finish the upload before responding so the client observes the
				// chosen status, not a peer closing mid-write.
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Errorf("read synthetic probe: %v", err)
					return
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", target.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":"synthetic-secret provider details"}`)
			}))
			defer server.Close()

			client, err := NewClient(Config{BaseURL: server.URL, APIKey: "synthetic-secret", Timeout: time.Second})
			testutil.NoError(t, err)
			err = client.TestConnection(t.Context())
			if !errors.Is(err, tc.want) || strings.Contains(fmt.Sprint(err), "synthetic-secret") {
				t.Fatalf("TestConnection() = %v, want %v without provider details", err, tc.want)
			}
			if got := targetRequests.Load(); got != 0 {
				t.Fatalf("redirect received %d requests", got)
			}
		})
	}
}

func TestConnectionProbeCancellationTimeoutAndBoundedResponse(t *testing.T) {
	t.Run("caller cancellation", func(t *testing.T) {
		received := make(chan struct{})
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(received)
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(time.Second):
			}
		}))
		defer server.Close()
		defer close(release)
		client, err := NewClient(Config{BaseURL: server.URL, Timeout: 5 * time.Second})
		testutil.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- client.TestConnection(ctx) }()
		waitProbeSignal(t, received)
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("TestConnection() = %v, want context.Canceled", err)
			}
		case <-time.After(time.Second):
			t.Fatal("TestConnection did not return after cancellation")
		}
	})

	t.Run("configured timeout", func(t *testing.T) {
		received := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(received)
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		}))
		defer server.Close()
		client, err := NewClient(Config{BaseURL: server.URL, Timeout: 60 * time.Millisecond})
		testutil.NoError(t, err)
		if err := client.TestConnection(t.Context()); !errors.Is(err, voicetools.ErrProbeTimeout) {
			t.Fatalf("TestConnection() = %v, want timeout classification", err)
		}
		waitProbeSignal(t, received)
	})

	t.Run("bounded response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Finish the upload before sending a large response on a connection
			// that closes after one request. This test exercises the read limit.
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
				http.Error(w, "fixture could not read request", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, strings.Repeat("x", maxResponseBytes+128))
		}))
		defer server.Close()
		client, err := NewClient(Config{BaseURL: server.URL})
		testutil.NoError(t, err)
		if err := client.TestConnection(t.Context()); !errors.Is(err, voicetools.ErrProbeProtocol) {
			t.Fatalf("TestConnection() = %v, want protocol classification", err)
		}
	})
}

func waitProbeSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("probe did not reach the mocked provider")
	}
}
