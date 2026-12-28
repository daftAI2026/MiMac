// [INPUT]: 五个官方 HTTPS 协议及回环内存 transport 返回的合成响应。
// [OUTPUT]: 请求构造、终态、模型名、出口错误、无重试和无误投回归。
// [POS]: provider.go/OpenAI compatibility protocol regression tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/privacy"
)

func providerClient(t *testing.T, endpoint string, roundTrip func(*http.Request) (*http.Response, error)) *Client {
	t.Helper()
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	client, err := NewClient(Config{Endpoint: endpoint, Model: "fixed", APIKey: "test-key", Policy: func() privacy.EgressPolicy { return *policy }})
	if err != nil {
		t.Fatal(err)
	}
	client.cloud.Base = turnTransport(roundTrip)
	return client
}

func providerJSON(status int, data string) (*http.Response, error) {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(data)),
	}, nil
}

func TestPolishPostStopProviderEndpointProtocols(t *testing.T) {
	tests := []struct {
		name, endpoint, response string
		kind                     endpointProtocol
	}{
		{"openai_responses", openAIResponsesEndpoint,
			`{"id":"resp_1","object":"response","status":"completed","model":"fixed","access_programs":null,"output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}]}`,
			protocolResponses},
		{"anthropic_messages", anthropicMessagesEndpoint,
			`{"id":"msg_1","type":"message","role":"assistant","model":"fixed","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2}}`,
			protocolAnthropic},
		{"gemini_openai_chat", geminiChatEndpoint,
			`{"id":"chat_1","object":"chat.completion","created":1,"model":"fixed","system_fingerprint":null,"choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`,
			protocolGeminiChat},
		{"deepseek_chat", deepSeekChatEndpoint,
			`{"id":"chat_1","object":"chat.completion","created":1,"model":"fixed","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop"}]}`,
			protocolDeepSeekChat},
		{"openrouter_chat", openRouterChatEndpoint,
			`{"id":"gen_1","object":"chat.completion","created":1,"model":"fixed","provider":"OpenAI","system_fingerprint":null,"service_tier":"default","choices":[{"index":0,"message":{"role":"assistant","content":"你好"},"finish_reason":"stop","native_finish_reason":"completed","logprobs":null}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`,
			protocolOpenRouterChat},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := providerClient(t, tc.endpoint, func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.String() != tc.endpoint || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
					t.Errorf("request routed unexpectedly: %s %s headers=%v", r.Method, r.URL, r.Header)
				}
				if tc.kind == protocolAnthropic {
					if r.Header.Get("x-api-key") != "test-key" || r.Header.Get("Authorization") != "" || r.Header.Get("anthropic-version") != "2023-06-01" {
						t.Errorf("wrong Anthropic authentication headers: %v", r.Header)
					}
				} else if r.Header.Get("Authorization") != "Bearer test-key" {
					t.Errorf("wrong bearer authentication: %v", r.Header)
				}
				var wire struct {
					Model           string            `json:"model"`
					Instructions    string            `json:"instructions"`
					Input           []chatMessage     `json:"input"`
					System          string            `json:"system"`
					Messages        []chatMessage     `json:"messages"`
					Stream          *bool             `json:"stream"`
					Store           *bool             `json:"store"`
					N               int               `json:"n"`
					MaxTokens       int               `json:"max_tokens"`
					MaxOutputTokens int               `json:"max_output_tokens"`
					Thinking        map[string]string `json:"thinking"`
				}
				if err := json.UnmarshalRead(r.Body, &wire, json.RejectUnknownMembers(true)); err != nil || wire.Model != "fixed" || wire.Stream == nil || *wire.Stream {
					t.Errorf("invalid provider request: %+v, err=%v", wire, err)
					return providerJSON(http.StatusOK, tc.response)
				}
				switch tc.kind {
				case protocolResponses:
					if wire.Instructions != systemPrompt || wire.Store == nil || *wire.Store || wire.MaxOutputTokens != 1536 || len(wire.Input) != 1 || wire.Input[0].Role != "user" || wire.Thinking != nil || wire.Messages != nil {
						t.Errorf("unexpected Responses shape: %+v", wire)
					}
					var user turnsUser
					if err := json.Unmarshal([]byte(wire.Input[0].Content), &user); err != nil || user.Dictation != "你好" {
						t.Errorf("input was not preserved: %+v err=%v", user, err)
					}
				case protocolAnthropic:
					if wire.System != systemPrompt || wire.MaxTokens != 1536 || len(wire.Messages) != 1 || wire.Messages[0].Role != "user" || wire.Thinking != nil || wire.N != 0 {
						t.Errorf("unexpected Anthropic shape: %+v", wire)
					}
				case protocolGeminiChat, protocolOpenRouterChat:
					if len(wire.Messages) != 2 || wire.Messages[0] != (chatMessage{Role: "system", Content: systemPrompt}) || wire.N != 1 || wire.MaxTokens != 1536 || wire.Thinking != nil {
						t.Errorf("unexpected compatible chat shape: %+v", wire)
					}
				case protocolDeepSeekChat:
					if len(wire.Messages) != 2 || wire.N != 1 || wire.MaxTokens != 1536 || len(wire.Thinking) != 1 || wire.Thinking["type"] != "disabled" {
						t.Errorf("unexpected DeepSeek shape: %+v", wire)
					}
				}
				return providerJSON(http.StatusOK, tc.response)
			})

			opts := postStopOpts(client, 71, func() uint64 { return 71 }, "你好", nil,
				func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
			resp, err := PolishPostStop(t.Context(), opts)
			if err != nil || resp.Status != StatusAccepted || resp.Candidate != "你好" || calls.Load() != 1 {
				t.Fatalf("response=%+v calls=%d err=%v", resp, calls.Load(), err)
			}
		})
	}
}

func TestProviderHTTPErrorAndIncompleteResponsesDoNotDeliver(t *testing.T) {
	for _, endpoint := range []string{openAIResponsesEndpoint, anthropicMessagesEndpoint, geminiChatEndpoint, deepSeekChatEndpoint, openRouterChatEndpoint} {
		t.Run(endpoint, func(t *testing.T) {
			var calls atomic.Int32
			client := providerClient(t, endpoint, func(*http.Request) (*http.Response, error) {
				calls.Add(1)
				return providerJSON(http.StatusUnauthorized, `{"error":{"message":"private"}}`)
			})
			opts := postStopOpts(client, 72, func() uint64 { return 72 }, "你好", nil,
				func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
			resp, err := PolishPostStop(t.Context(), opts)
			if !errors.Is(err, ErrCredential) || resp.Candidate != "" || calls.Load() != 1 {
				t.Fatalf("HTTP error leaked or retried: response=%+v calls=%d err=%v", resp, calls.Load(), err)
			}
		})
	}

	var calls atomic.Int32
	client := providerClient(t, openAIResponsesEndpoint, func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return providerJSON(http.StatusOK, `{"id":"resp_1","object":"response","status":"incomplete","model":"fixed","output":[]}`)
	})
	opts := postStopOpts(client, 73, func() uint64 { return 73 }, "你好", nil,
		func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
	resp, err := PolishPostStop(t.Context(), opts)
	if err == nil || resp.Candidate != "" || calls.Load() != 1 {
		t.Fatalf("incomplete response reached delivery: response=%+v calls=%d err=%v", resp, calls.Load(), err)
	}
}

func TestProviderModelNamesRequireExactEquality(t *testing.T) {
	responses := `{"id":"resp_1","object":"response","status":"completed","model":"fixed-2026-01-01","output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}]}`
	if _, _, err := parseResponses([]byte(responses), "fixed"); err == nil {
		t.Fatal("Responses snapshot suffix was accepted without an exact configured model match")
	}
	anthropic := `{"id":"msg_1","type":"message","role":"assistant","model":"fixed-2026-01-01","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2}}`
	if _, _, err := parseAnthropic([]byte(anthropic), "fixed"); err == nil {
		t.Fatal("Anthropic snapshot suffix was accepted without an exact configured model match")
	}
	miniSnapshot := `{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.4-mini-2026-03-17","output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}]}`
	if candidate, finish, err := parseResponses([]byte(miniSnapshot), "gpt-5.4-mini"); err != nil || candidate != "你好" || finish != "stop" {
		t.Fatalf("documented mini snapshot was rejected: candidate=%q finish=%q err=%v", candidate, finish, err)
	}
	nanoSnapshot := strings.ReplaceAll(miniSnapshot, "gpt-5.4-mini-2026-03-17", "gpt-5.4-nano-2026-03-17")
	if _, _, err := parseResponses([]byte(nanoSnapshot), "gpt-5.4-nano"); err == nil {
		t.Fatal("deprecated nano snapshot was accepted as a model alias")
	}
}

func TestProviderEndpointsAreExactAndDoNotChangeOtherRoutes(t *testing.T) {
	for _, endpoint := range []string{
		"https://api.openai.com/v1/responses/", "https://api.openai.com/v1/responses?x=1",
		"https://api.anthropic.com/v1/messages:443", "https://openrouter.ai:8443/api/v1/chat/completions",
	} {
		if _, err := NewClient(Config{Endpoint: endpoint, Model: "fixed"}); err == nil {
			t.Errorf("accepted noncanonical provider endpoint %q", endpoint)
		}
	}
	client, err := NewClient(Config{Endpoint: "https://worker.invalid" + route, Model: "fixed"})
	if err != nil || client.protocol != protocolChat {
		t.Fatalf("generic chat behavior changed: client=%v err=%v", client, err)
	}
	lookalike, err := NewClient(Config{Endpoint: "https://api.deepseek.com.evil/chat/completions", Model: "fixed"})
	if err != nil || lookalike.protocol != protocolChat {
		t.Fatalf("lookalike host was classified as DeepSeek: client=%v err=%v", lookalike, err)
	}
	if _, err := NewClient(Config{Endpoint: openAIResponsesEndpoint, Model: "fixed", Stream: true}); err == nil {
		t.Fatal("Responses API unexpectedly accepted streaming through the non-streaming post-stop adapter")
	}
}
