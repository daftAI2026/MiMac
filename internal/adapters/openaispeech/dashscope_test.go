package openaispeech

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestDashScopeBatchContracts(t *testing.T) {
	for _, test := range []struct {
		protocol                     Protocol
		language, path, model, reply string
	}{
		{ProtocolQwen, "", "/chat/completions", QwenDefaultModel, `{"choices":[{"finish_reason":"stop","message":{"content":"开始 the review"}}]}`},
		{ProtocolQwen, "yue", "/chat/completions", QwenDefaultModel, `{"choices":[{"finish_reason":"stop","message":{"content":"开始 the review"}}]}`},
		{ProtocolFunASR, "", "/services/aigc/multimodal-generation/generation", FunASRDefaultModel, `{"output":{"text":"开始 the review","sentence":{"text":"the review","sentence_end":true}}}`},
		{ProtocolFunASR, "zh", "/services/aigc/multimodal-generation/generation", FunASRDefaultModel, `{"output":{"text":"开始 the review","sentence":{"text":"the review","sentence_end":true}}}`},
	} {
		t.Run(string(test.protocol)+"/"+test.language, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/fixture"+test.path ||
					r.Header.Get("Authorization") != "Bearer mock-token" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("wrong DashScope URL, headers or method")
				}
				type input struct {
					Messages []struct {
						Role    string
						Content []struct {
							Type  string
							Audio struct{ Data string } `json:"input_audio"`
						}
					}
				}
				var request struct {
					input
					Input      input
					Model      string
					Stream     *bool
					ASROptions map[string]any `json:"asr_options"`
					Parameters struct {
						Format        string
						Rate          string   `json:"sample_rate"`
						LanguageHints []string `json:"language_hints"`
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != test.model {
					t.Errorf("invalid DashScope request: %v", err)
				}
				audio := request.input
				if test.protocol == ProtocolFunASR {
					audio = request.Input
					hints := request.Parameters.LanguageHints
					if r.Header.Get("X-DashScope-SSE") != "disable" || request.Parameters.Format != "wav" ||
						request.Parameters.Rate != "16000" || strings.Join(hints, ",") != test.language || request.Stream != nil {
						t.Error("wrong Fun-ASR language or non-streaming audio parameters")
					}
				} else {
					language, supplied := request.ASROptions["language"]
					if r.Header.Get("X-DashScope-SSE") != "" || request.Stream == nil || *request.Stream ||
						supplied != (test.language != "") || supplied && language != test.language {
						t.Error("wrong Qwen language or mode")
					}
				}
				if len(audio.Messages) != 1 || audio.Messages[0].Role != "user" || len(audio.Messages[0].Content) != 1 {
					t.Error("missing audio message")
					return
				}
				part := audio.Messages[0].Content[0]
				b64, prefixed := strings.CutPrefix(part.Audio.Data, "data:audio/wav;base64,")
				wav, err := base64.StdEncoding.DecodeString(b64)
				if part.Type != "input_audio" || !prefixed || err != nil || len(wav) != 48 ||
					string(wav[:4]) != "RIFF" || !bytes.Equal(wav[44:], []byte{42, 0, 255, 255}) {
					t.Error("WAV data did not preserve the submitted PCM")
				}
				_, _ = w.Write([]byte(test.reply))
			}))
			defer server.Close()
			client, err := NewClient(Config{Protocol: test.protocol, BaseURL: server.URL + "/fixture", Language: test.language, APIKey: "mock-token"})
			testutil.NoError(t, err)
			sink := client.NewSink()
			defer sink.Close()
			if err := sink.TryWrite([]int16{42, -1}); err != nil || requests.Load() != 0 {
				t.Fatalf("unexpected upload while recording: %v", err)
			}
			testutil.NoError(t, sink.Drain(t.Context()))
			if transcript, err := sink.FinalText(); err != nil || transcript != "开始 the review" || requests.Load() != 1 {
				t.Fatalf("transcript = %q, requests = %d, error = %v", transcript, requests.Load(), err)
			}
		})
	}
}

func TestDashScopeRejectsIncompleteOrInvalidResults(t *testing.T) {
	for _, test := range []struct {
		parse func([]byte) (string, error)
		data  string
	}{
		{parseQwenTranscript, `{"choices":[{"finish_reason":"length","message":{"content":"partial"}}]}`},
		{parseQwenTranscript, `{"choices":[{"finish_reason":"stop","message":{"content":"\u0000"}}]}`},
		{parseFunASRTranscript, `{"output":{"text":"partial","sentence":{"sentence_end":false}}}`},
		{parseFunASRTranscript, `{"code":"InvalidApiKey","message":"untrusted"}`},
	} {
		if text, err := test.parse([]byte(test.data)); text != "" || !errors.Is(err, ErrResponse) {
			t.Fatalf("invalid response yielded %q, %v", text, err)
		}
	}
}
