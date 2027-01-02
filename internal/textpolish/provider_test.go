// [INPUT]: 五个官方 HTTPS 协议及回环内存 transport 返回的合成响应。
// [OUTPUT]: 请求构造、终态、模型名、出口错误、无重试和无误投回归。
// [POS]: provider.go/OpenAI compatibility protocol regression tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

func customProviderClient(t *testing.T, endpoint, protocol string, roundTrip func(*http.Request) (*http.Response, error)) *Client {
	t.Helper()
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	client, err := NewClient(Config{
		Endpoint: endpoint, CustomProtocol: protocol, Model: "fixed", APIKey: "test-key",
		Policy: func() privacy.EgressPolicy { return *policy },
	})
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
		t.Run(tc.name+"/dictation", func(t *testing.T) {
			const raw, want = "我们周三开会，改到周四开会。", "我们周四开会。"
			calls := 0
			client := providerClient(t, tc.endpoint, func(r *http.Request) (*http.Response, error) {
				calls++
				b, err := io.ReadAll(r.Body)
				if err != nil || r.URL.String() != tc.endpoint || r.Method != http.MethodPost || !strings.Contains(string(b), dictationPrompt) || !strings.Contains(string(b), raw) {
					t.Error("wrong destination or prompt")
				}
				return providerJSON(http.StatusOK, strings.Replace(tc.response, "你好", want, 1))
			})
			got, err := client.PolishDictation(t.Context(), Request{Mode: ModeAutoCloudExplicit, ExplicitlyAuthorized: true, RawText: raw})
			if err != nil || got.Candidate != want || got.Status != StatusAccepted || calls != 1 {
				t.Fatalf("got %v calls %d err %v", got, calls, err)
			}
		})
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

func TestValidateCustomEndpoint(t *testing.T) {
	for _, tc := range []struct {
		endpoint, protocol string
		valid              bool
	}{
		{"https://models.example/v1/chat/completions", "chat", true},
		{"https://models.example:8443/custom/v1/chat/completions", "chat", true},
		{"https://models.example/v1/responses", "responses", true},
		{"https://models.example:8443/custom/v1/responses", "responses", true},
		{"https://[2606:4700:4700::1111]:8443/openai/responses", "responses", true},
		{"http://models.example/v1/chat/completions", "chat", false},
		{"https://models.example/v1/chat/completions", "responses", false},
		{"https://models.example/v1/responses", "chat", false},
		{"https://models.example/v1/responses", "other", false},
		{"https://user@models.example/v1/responses", "responses", false},
		{"https://models.example/v1/responses?key=x", "responses", false},
		{"https://models.example/v1/responses#x", "responses", false},
		{"https://models.example/a/../responses", "responses", false},
		{"https://models.example:70000/v1/responses", "responses", false},
		{"https://127.0.0.1/v1/responses", "responses", false},
		{"https://[::1]/v1/responses", "responses", false},
	} {
		t.Run(tc.endpoint+"/"+tc.protocol, func(t *testing.T) {
			err := ValidateCustomEndpoint(tc.endpoint, tc.protocol)
			if (err == nil) != tc.valid {
				t.Fatalf("ValidateCustomEndpoint(%q, %q) = %v", tc.endpoint, tc.protocol, err)
			}
		})
	}
}

func TestCustomChatAndResponsesUseExplicitProtocols(t *testing.T) {
	t.Run("chat", func(t *testing.T) {
		endpoint := "https://models.example:8443/custom/v1/chat/completions"
		var calls atomic.Int32
		client := customProviderClient(t, endpoint, "chat", func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if r.URL.String() != endpoint || r.Header.Get("Authorization") != "Bearer test-key" {
				t.Errorf("custom endpoint misrouted: %s headers=%v", r.URL, r.Header)
			}
			var wire struct {
				Model     string         `json:"model"`
				Messages  []chatMessage  `json:"messages"`
				Stream    bool           `json:"stream"`
				N         int            `json:"n"`
				MaxTokens int            `json:"max_tokens"`
				Thinking  jsontext.Value `json:"thinking"`
			}
			if err := json.UnmarshalRead(r.Body, &wire, json.RejectUnknownMembers(true)); err != nil || wire.Model != "fixed" || wire.Stream || len(wire.Messages) != 2 || wire.N != 1 || wire.MaxTokens != 1536 || len(wire.Thinking) != 0 {
				t.Errorf("custom chat was not narrow: %+v err=%v", wire, err)
			}
			return providerJSON(http.StatusOK, reply("你好"))
		})
		opts := postStopOpts(client, 91, func() uint64 { return 91 }, "你好", nil,
			func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
		resp, err := PolishPostStop(t.Context(), opts)
		if err != nil || resp.Status != StatusAccepted || resp.Candidate != "你好" || calls.Load() != 1 {
			t.Fatalf("custom chat failed: response=%+v calls=%d err=%v", resp, calls.Load(), err)
		}
	})

	t.Run("responses", func(t *testing.T) {
		endpoint := "https://models.example:8443/gateway/v1/responses"
		var calls atomic.Int32
		client := customProviderClient(t, endpoint, "responses", func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if r.URL.String() != endpoint || r.Header.Get("Authorization") != "Bearer test-key" {
				t.Errorf("custom endpoint misrouted: %s headers=%v", r.URL, r.Header)
			}
			var wire struct {
				Model           string        `json:"model"`
				Input           []chatMessage `json:"input"`
				Instructions    string        `json:"instructions"`
				Stream          bool          `json:"stream"`
				MaxOutputTokens int           `json:"max_output_tokens"`
				Store           bool          `json:"store"`
			}
			if err := json.UnmarshalRead(r.Body, &wire, json.RejectUnknownMembers(true)); err != nil || wire.Model != "fixed" || wire.Stream || wire.Store || wire.MaxOutputTokens != 1536 || wire.Instructions != systemPrompt || len(wire.Input) != 1 {
				t.Errorf("custom Responses was not narrow: %+v err=%v", wire, err)
			}
			return providerJSON(http.StatusOK, `{"id":"r1","object":"response","status":"completed","model":"fixed","error":null,"incomplete_details":null,"safety_identifier":"safe-id","metadata":{"app":"fixture"},"reasoning":{"effort":"none"},"logprobs":null,"background":false,"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7},"output":[{"id":"m1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}]}`)
		})
		opts := postStopOpts(client, 92, func() uint64 { return 92 }, "你好", nil,
			func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
		resp, err := PolishPostStop(t.Context(), opts)
		if err != nil || resp.Status != StatusAccepted || resp.Candidate != "你好" || calls.Load() != 1 {
			t.Fatalf("custom Responses failed: response=%+v calls=%d err=%v", resp, calls.Load(), err)
		}
	})
}

func TestCustomResponsesRejectsToolsAndRequiresExactModel(t *testing.T) {
	for _, response := range []string{
		`{"id":"r1","object":"response","status":"completed","model":"fixed","output":[{"id":"f1","type":"function_call","call_id":"c1","name":"tool","arguments":"{}"}]}`,
		`{"id":"r1","object":"response","status":"completed","model":"fixed-2026-03-17","output":[{"id":"m1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}]}`,
		`{"id":"r1","object":"response","status":"completed","model":"fixed","error":{"code":"failed"},"output":[{"id":"m1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}]}`,
	} {
		if _, _, err := parseResponsesStrictModel([]byte(response), "fixed"); err == nil {
			t.Fatal("custom Responses accepted a tool or non-exact model")
		}
	}
}

func TestValidModelID(t *testing.T) {
	for _, tc := range []struct {
		model string
		valid bool
	}{
		{"qwen3:8b", true},
		{"org/model-name", true},
		{strings.Repeat("m", 200), true},
		{"", false},
		{"model with spaces", false},
		{strings.Repeat("m", 201), false},
	} {
		if ValidModelID(tc.model) != tc.valid {
			t.Errorf("ValidModelID(%q) = %t, want %t", tc.model, ValidModelID(tc.model), tc.valid)
		}
	}
}

func TestLocalCustomChatProtocolsUseNonStreamingCompatibility(t *testing.T) {
	for _, tc := range []struct {
		protocol, model, apiKey string
	}{
		{"ollama", "llama3.1:8b", ""},
		{"lmStudio", "qwen3-8b", ""},
		{"lmStudio", "qwen3-8b", "local-test-key"},
		{"magpie", "qwen3:8b", ""},
	} {
		t.Run(tc.protocol+"/key="+fmt.Sprint(tc.apiKey != ""), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.protocol == "magpie" && r.Method == http.MethodGet && r.URL.Path == "/api/hello" {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"name":"magpie","version":"test"}`)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.ProtoMajor != 1 {
					t.Errorf("unexpected local request: %s %s %s", r.Method, r.URL, r.Proto)
				}
				wantAuth := ""
				if tc.apiKey != "" {
					wantAuth = "Bearer local-test-key"
				}
				if tc.protocol == "magpie" {
					wantAuth = "Bearer magpie-mimac"
				}
				if r.Header.Get("Authorization") != wantAuth {
					t.Errorf("unexpected local auth header: %v", r.Header)
				}
				var wire struct {
					Model     string         `json:"model"`
					Messages  []chatMessage  `json:"messages"`
					Stream    bool           `json:"stream"`
					N         int            `json:"n"`
					MaxTokens int            `json:"max_tokens"`
					Thinking  jsontext.Value `json:"thinking"`
				}
				if err := json.UnmarshalRead(r.Body, &wire, json.RejectUnknownMembers(true)); err != nil || wire.Model != tc.model || wire.Stream || wire.N != 1 || wire.MaxTokens != 1536 || len(wire.Messages) != 2 || len(wire.Thinking) != 0 {
					t.Errorf("unexpected local chat payload: %+v err=%v", wire, err)
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				body := strings.ReplaceAll(reply("你好"), `"model":"fixed"`, `"model":"`+tc.model+`"`)
				io.WriteString(w, body)
			}))
			defer server.Close()
			endpoint := server.URL + "/v1/chat/completions"
			client, err := NewClient(Config{
				Endpoint: endpoint, CustomProtocol: tc.protocol, Model: tc.model, APIKey: tc.apiKey, AllowLoopbackHTTP: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Polish(t.Context(), Request{RawText: "你好", Mode: ModeAutoLocal, ExplicitlyAuthorized: true})
			if err != nil || resp.Status != StatusAccepted || resp.Candidate != "你好" {
				t.Fatalf("local compatibility failed: response=%+v err=%v", resp, err)
			}
		})
	}
}

func TestLocalCustomEndpointAndCredentialPolicies(t *testing.T) {
	for _, protocol := range []string{"ollama", "lmStudio", "magpie"} {
		if err := ValidateCustomEndpoint("http://127.0.0.1:11434/v1/chat/completions", protocol); err != nil {
			t.Errorf("valid local endpoint rejected for %s: %v", protocol, err)
		}
	}
	for _, endpoint := range []string{
		"http://127.0.0.1/v1/chat/completions",
		"http://127.0.0.2:11434/v1/chat/completions",
		"http://[::1]:11434/v1/chat/completions",
		"http://127.0.0.1:11434/custom/v1/chat/completions",
		"https://127.0.0.1:11434/v1/chat/completions",
	} {
		if err := ValidateCustomEndpoint(endpoint, "ollama"); err == nil {
			t.Errorf("noncanonical local endpoint accepted: %q", endpoint)
		}
	}

	endpoint := "http://127.0.0.1:11434/v1/chat/completions"
	for _, tc := range []struct {
		protocol, model, key string
		allow, valid         bool
	}{
		{"ollama", "llama3:8b", "", true, true},
		{"ollama", "llama3:8b", "x", true, false},
		{"magpie", "qwen3:8b", "x", true, false},
		{"lmStudio", "qwen3:8b", "", true, true},
		{"lmStudio", "qwen3:8b", "x", true, true},
		{"ollama", "gpt-oss:120b-cloud", "", true, false},
		{"ollama", "model:cloud", "", true, false},
		{"ollama", "model-cloud", "", true, false},
		{"ollama", "model:cloudy", "", true, true},
		{"ollama", "llama3:8b", "", false, false},
		{"lmStudio", "llama3:8b", "", false, false},
	} {
		_, err := NewClient(Config{Endpoint: endpoint, CustomProtocol: tc.protocol, Model: tc.model, APIKey: tc.key, AllowLoopbackHTTP: tc.allow})
		if (err == nil) != tc.valid {
			t.Errorf("NewClient(%s, %q, key=%t, allow=%t) error=%v", tc.protocol, tc.model, tc.key != "", tc.allow, err)
		}
	}
}

// Exercise the configured Flash model with an in-memory transport. No DNS,
// socket, credentials, or real history row is involved.
func TestDeepSeekFlashConfirmedFormattingIsSingleUse(t *testing.T) {
	const raw = "我们明天上午开会，改成明天下午开会。"
	for _, tc := range []struct {
		name      string
		code      int
		candidate string
	}{
		{"format", http.StatusOK, "我们明天上午开会。改成明天下午开会。"},
		{"spoken-correction", http.StatusOK, "我们明天下午开会。"},
		{"unavailable", http.StatusServiceUnavailable, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, corrected := tc.code, tc.candidate
			calls := 0
			client, err := NewClient(Config{Endpoint: deepSeekChatEndpoint, Model: "deepseek-flash", APIKey: "synthetic", Policy: func() privacy.EgressPolicy { return privacy.EgressPolicy{AllowCloudTextPolish: true} }})
			if err != nil {
				t.Fatal(err)
			}
			client.cloud.Base = turnTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body, err := io.ReadAll(r.Body)
				var wire struct {
					Model    string        `json:"model"`
					Messages []chatMessage `json:"messages"`
				}
				if err != nil || json.Unmarshal(body, &wire) != nil || r.Method != "POST" || r.URL.String() != deepSeekChatEndpoint || wire.Model != "deepseek-flash" || len(wire.Messages) != 2 || !strings.Contains(wire.Messages[1].Content, raw) {
					t.Error("unexpected model, endpoint, or request content")
				}
				if code != http.StatusOK {
					return providerJSON(code, `{"error":{"message":"fixture unavailable"}}`)
				}
				return providerJSON(code, `{"id":"example","object":"chat.completion","created":1,"model":"deepseek-flash","choices":[{"index":0,"message":{"role":"assistant","content":"`+corrected+`"},"finish_reason":"stop"}]}`)
			})
			grants := 0
			opts := postStopOpts(client, 9, func() uint64 { return 9 }, raw, nil, func(_ context.Context, turn PostStopTurn) (TurnAuthorization, error) {
				grants++
				if !turn.Final || turn.Round != 1 {
					t.Error("unexpected intermediate turn")
				}
				return postStopGrant, nil
			})
			if calls != 0 {
				t.Fatal("sent before confirmation")
			}
			reply, err := PolishPostStop(t.Context(), opts)
			if grants != 1 || calls != 1 {
				t.Fatalf("grants=%d calls=%d", grants, calls)
			}
			switch {
			case code != http.StatusOK:
				if err == nil || reply.Status == StatusAccepted || reply.Candidate != "" {
					t.Fatal("error published a correction")
				}
			case tc.name == "spoken-correction":
				// This route approves formatting only. A revision needs a separate,
				// explicitly chosen review policy; keep this original intact.
				if err == nil || reply.Status != StatusRejected || reply.RejectionReason != "edit_limit" || reply.Candidate != "" {
					t.Fatalf("revision escaped the formatting route: %+v", reply)
				}
			default:
				if err != nil || reply.Status != StatusAccepted || reply.Candidate != corrected {
					t.Fatalf("response=%+v err=%v", reply, err)
				}
			}
			t.Logf("simulated status=%d grants=%d posts=%d accepted=%v", code, grants, calls, reply.Status == StatusAccepted)
		})
	}
}
