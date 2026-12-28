package textpolish

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"mimac.local/mimac/internal/privacy"
)

type catalogRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f catalogRoundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func catalogReply(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func catalogTestConfig(endpoint, customProtocol string) Config {
	return Config{
		Endpoint:          endpoint,
		CustomProtocol:    customProtocol,
		APIKey:            "catalog-test-key",
		AllowLoopbackHTTP: customProtocol == "ollama" || customProtocol == "lmStudio" || customProtocol == "magpie",
		Policy: func() privacy.EgressPolicy {
			return privacy.EgressPolicy{AllowCatalogProbe: true}
		},
	}
}

func TestLoadModelsFixedProviderRoutesAndAuth(t *testing.T) {
	privacy.SetDefaultPolicy(nil)
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	tests := []struct {
		name, endpoint, wantPath, wantAuthHeader, wantAuth, body string
	}{
		{"openai", openAIResponsesEndpoint, "/v1/models", "Authorization", "Bearer catalog-test-key", `{"data":[{"id":"gpt-mini","name":"GPT Mini"}]}`},
		{"anthropic", anthropicMessagesEndpoint, "/v1/models", "x-api-key", "catalog-test-key", `{"data":[{"id":"claude-haiku","display_name":"Claude Haiku"}],"has_more":false}`},
		{"gemini", geminiChatEndpoint, "/v1beta/models", "x-goog-api-key", "catalog-test-key", `{"models":[{"name":"models/gemini-flash","displayName":"Gemini Flash","supportedGenerationMethods":["generateContent"]},{"name":"models/embed","supportedGenerationMethods":["embedContent"]}]}`},
		{"deepseek", deepSeekChatEndpoint, "/models", "Authorization", "Bearer catalog-test-key", `{"data":[{"id":"deepseek-flash"}]}`},
		{"openrouter", openRouterChatEndpoint, "/api/v1/models/user", "Authorization", "Bearer catalog-test-key", `{"data":[{"id":"google/gemini-flash","name":"Gemini Flash","architecture":{"input_modalities":["text"],"output_modalities":["text"]}}],"total_count":1}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			base := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodGet || req.URL.Path != tc.wantPath || req.Body != nil || req.GetBody != nil {
					t.Errorf("unexpected catalog request: method=%s url=%s body=%T", req.Method, req.URL, req.Body)
				}
				if req.Header.Get("Accept") != "application/json" || req.Header.Get(tc.wantAuthHeader) != tc.wantAuth {
					t.Errorf("unexpected headers: %v", req.Header)
				}
				if tc.name == "anthropic" && req.Header.Get("anthropic-version") != "2023-06-01" {
					t.Errorf("missing Anthropic version: %v", req.Header)
				}
				return catalogReply(http.StatusOK, tc.body), nil
			})
			models, err := loadModelsWithTransport(t.Context(), catalogTestConfig(tc.endpoint, ""), base)
			if err != nil || calls != 1 || len(models) != 1 {
				t.Fatalf("models=%+v calls=%d err=%v", models, calls, err)
			}
		})
	}
}

func TestLoadModelsPaginationAndDeduplication(t *testing.T) {
	privacy.SetDefaultPolicy(nil)
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	t.Run("anthropic cursor", func(t *testing.T) {
		calls := 0
		base := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.URL.Path != "/v1/models" || req.URL.Query().Get("limit") != "100" {
				t.Errorf("unexpected page URL %s", req.URL)
			}
			switch calls {
			case 1:
				if req.URL.Query().Get("after_id") != "" {
					t.Errorf("first page has cursor: %s", req.URL)
				}
				return catalogReply(http.StatusOK, `{"data":[{"id":"claude-a"}],"has_more":true,"last_id":"claude-a"}`), nil
			case 2:
				if req.URL.Query().Get("after_id") != "claude-a" {
					t.Errorf("second page lacks cursor: %s", req.URL)
				}
				return catalogReply(http.StatusOK, `{"data":[{"id":"claude-a"},{"id":"claude-b"}],"has_more":false}`), nil
			default:
				return nil, errors.New("unexpected extra page")
			}
		})
		models, err := loadModelsWithTransport(t.Context(), catalogTestConfig(anthropicMessagesEndpoint, ""), base)
		if err != nil || calls != 2 || len(models) != 2 || models[1].ID != "claude-b" {
			t.Fatalf("models=%+v calls=%d err=%v", models, calls, err)
		}
	})
	t.Run("Gemini token", func(t *testing.T) {
		calls := 0
		base := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.URL.Path != "/v1beta/models" || req.URL.Query().Get("pageSize") != "100" {
				t.Errorf("unexpected page URL %s", req.URL)
			}
			if calls == 1 {
				return catalogReply(http.StatusOK, `{"models":[{"name":"models/gemini-a","supportedGenerationMethods":["generateContent"]}],"nextPageToken":"token+/"}`), nil
			}
			if req.URL.Query().Get("pageToken") != "token+/" {
				t.Errorf("bad page token: %s", req.URL)
			}
			return catalogReply(http.StatusOK, `{"models":[{"name":"models/gemini-b","supportedGenerationMethods":["generateContent"]}]}`), nil
		})
		models, err := loadModelsWithTransport(t.Context(), catalogTestConfig(geminiChatEndpoint, ""), base)
		if err != nil || calls != 2 || len(models) != 2 {
			t.Fatalf("models=%+v calls=%d err=%v", models, calls, err)
		}
	})
	t.Run("OpenRouter offset", func(t *testing.T) {
		calls := 0
		base := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			wantOffset := "0"
			if calls == 2 {
				wantOffset = "1"
			}
			if req.URL.Path != "/api/v1/models/user" || req.URL.Query().Get("limit") != "100" || req.URL.Query().Get("offset") != wantOffset {
				t.Errorf("unexpected page URL %s", req.URL)
			}
			if calls == 1 {
				return catalogReply(http.StatusOK, `{"data":[{"id":"openai/a"}],"total_count":2}`), nil
			}
			return catalogReply(http.StatusOK, `{"data":[{"id":"openai/b"}],"total_count":2}`), nil
		})
		models, err := loadModelsWithTransport(t.Context(), catalogTestConfig(openRouterChatEndpoint, ""), base)
		if err != nil || calls != 2 || len(models) != 2 {
			t.Fatalf("models=%+v calls=%d err=%v", models, calls, err)
		}
	})
}

func TestLoadModelsFiltersAndValidatesEntries(t *testing.T) {
	privacy.SetDefaultPolicy(nil)
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	body := `{"data":[` +
		`{"id":"valid/text","display_name":" Valid name "},` +
		`{"id":"bad id","name":"Bad"},` +
		`{"id":"audio-only","architecture":{"input_modalities":["audio"],"output_modalities":["text"]}},` +
		`{"id":"fallback-name","display_name":"line\nbreak"}` +
		`]}`
	base := catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return catalogReply(http.StatusOK, body), nil
	})
	models, err := loadModelsWithTransport(t.Context(), catalogTestConfig(openAIResponsesEndpoint, ""), base)
	if err != nil || len(models) != 2 || models[0] != (ModelOption{ID: "valid/text", Name: "Valid name"}) ||
		models[1] != (ModelOption{ID: "fallback-name", Name: "fallback-name"}) {
		t.Fatalf("models=%+v err=%v", models, err)
	}
}

func TestLoadModelsLocalCatalogs(t *testing.T) {
	tests := []struct {
		name, endpoint, protocol, body string
		wantIDs                        []string
		wantAuth                       string
	}{
		{"ollama", "http://127.0.0.1:11434/v1/chat/completions", "ollama",
			`{"models":[{"name":"qwen2.5:latest"},{"name":"deepseek-v4:cloud"},{"name":"remote:latest","remote_model":"remote:latest"}]}`,
			[]string{"qwen2.5:latest"}, ""},
		{"lmstudio", "http://127.0.0.1:1234/v1/chat/completions", "lmStudio",
			`{"data":[{"id":"qwen-local","type":"chat"},{"id":"embed-local","type":"embedding"},{"id":"decision-local","type":"decision"}]}`,
			[]string{"qwen-local"}, "Bearer catalog-test-key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			base := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.Host != "127.0.0.1:11434" && req.URL.Host != "127.0.0.1:1234" {
					t.Errorf("unexpected local host: %s", req.URL.Host)
				}
				if tc.protocol == "ollama" && (req.URL.Path != "/api/tags" || req.Header.Get("Authorization") != "") {
					t.Errorf("unexpected Ollama request: %s headers=%v", req.URL, req.Header)
				}
				if tc.protocol == "lmStudio" && (req.URL.Path != "/v1/models" || req.Header.Get("Authorization") != tc.wantAuth) {
					t.Errorf("unexpected LM Studio request: %s headers=%v", req.URL, req.Header)
				}
				return catalogReply(http.StatusOK, tc.body), nil
			})
			cfg := catalogTestConfig(tc.endpoint, tc.protocol)
			if tc.protocol == "ollama" {
				cfg.APIKey = ""
			}
			models, err := loadModelsWithTransport(t.Context(), cfg, base)
			if err != nil || calls != 1 || len(models) != len(tc.wantIDs) {
				t.Fatalf("models=%+v calls=%d err=%v", models, calls, err)
			}
			for i, id := range tc.wantIDs {
				if models[i].ID != id {
					t.Errorf("model[%d]=%q want %q", i, models[i].ID, id)
				}
			}
		})
	}
}

func TestLoadModelsMagpieChecksIdentityBeforeCatalog(t *testing.T) {
	calls := 0
	base := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1:
			if req.URL.Path != "/api/hello" || req.Header.Get("Authorization") != "" {
				t.Errorf("identity request was not anonymous: %s headers=%v", req.URL, req.Header)
			}
			return catalogReply(http.StatusOK, `{"name":"magpie","version":"0.1"}`), nil
		case 2:
			if req.URL.Path != "/v1/models" || req.Header.Get("Authorization") != "Bearer magpie-mimac" {
				t.Errorf("catalog request was not identified: %s headers=%v", req.URL, req.Header)
			}
			return catalogReply(http.StatusOK, `{"data":[{"id":"chat-model","display_name":"Chat Model","kind":"chat"},{"id":"embed-model","kind":"embedding"}]}`), nil
		default:
			return nil, errors.New("unexpected extra request")
		}
	})
	cfg := catalogTestConfig("http://127.0.0.1:3425/v1/chat/completions", "magpie")
	cfg.APIKey = ""
	models, err := loadModelsWithTransport(t.Context(), cfg, base)
	if err != nil || calls != 2 || len(models) != 1 || models[0] != (ModelOption{ID: "chat-model", Name: "Chat Model"}) {
		t.Fatalf("models=%+v calls=%d err=%v", models, calls, err)
	}
}

func TestCheckMagpieIdentityAndContext(t *testing.T) {
	client, err := NewClient(Config{
		Endpoint: "http://127.0.0.1:3425/v1/chat/completions", CustomProtocol: "magpie", Model: "fixed", AllowLoopbackHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	transport := catalogRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path != "/api/hello" || req.Method != http.MethodGet {
			t.Errorf("unexpected identity request: %s %s", req.Method, req.URL)
		}
		return catalogReply(http.StatusOK, `{"name":"magpie","version":"test"}`), nil
	})
	if err := client.checkMagpieWithTransport(t.Context(), transport); err != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	wrong := catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return catalogReply(http.StatusOK, `{"name":"other","version":"test"}`), nil
	})
	if err := client.checkMagpieWithTransport(t.Context(), wrong); !errors.Is(err, ErrMagpieIdentity) {
		t.Fatalf("wrong service identity accepted: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cancelCalls := 0
	if err := client.checkMagpieWithTransport(ctx, catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		cancelCalls++
		return nil, errors.New("should not be called")
	})); !errors.Is(err, context.Canceled) || cancelCalls != 0 {
		t.Fatalf("cancel err=%v calls=%d", err, cancelCalls)
	}
}

func TestLoadModelsCancellationEgressAndRedirectNegativeControls(t *testing.T) {
	privacy.SetDefaultPolicy(nil)
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	t.Run("pre-cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		calls := 0
		_, err := loadModelsWithTransport(ctx, catalogTestConfig(deepSeekChatEndpoint, ""), catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return catalogReply(http.StatusOK, `{"data":[]}`), nil
		}))
		if !errors.Is(err, context.Canceled) || calls != 0 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})
	t.Run("cancel-between-pages", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		base := catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			cancel()
			return catalogReply(http.StatusOK, `{"data":[{"id":"claude-a"}],"has_more":true,"last_id":"claude-a"}`), nil
		})
		_, err := loadModelsWithTransport(ctx, catalogTestConfig(anthropicMessagesEndpoint, ""), base)
		if !errors.Is(err, context.Canceled) || calls != 1 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})
	t.Run("egress-denied", func(t *testing.T) {
		cfg := catalogTestConfig(deepSeekChatEndpoint, "")
		cfg.Policy = func() privacy.EgressPolicy {
			return privacy.EgressPolicy{StrictLocalOnly: true, AllowCatalogProbe: true}
		}
		calls := 0
		_, err := loadModelsWithTransport(t.Context(), cfg, catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return catalogReply(http.StatusOK, `{"data":[]}`), nil
		}))
		if !errors.Is(err, privacy.ErrLocalOnlyBlocked) || calls != 0 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})
	t.Run("redirect-is-not-followed", func(t *testing.T) {
		calls := 0
		_, err := loadModelsWithTransport(t.Context(), catalogTestConfig(deepSeekChatEndpoint, ""), catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://other.invalid/models"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}))
		if !errors.Is(err, ErrModelCatalogUnavailable) || calls != 1 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}
	})
}

func TestLoadModelsRejectsInvalidConfigurationAndCatalog(t *testing.T) {
	privacy.SetDefaultPolicy(nil)
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	called := false
	base := catalogRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return catalogReply(http.StatusOK, `{"data":[]}`), nil
	})
	for _, cfg := range []Config{
		catalogTestConfig("https://custom.invalid/v1/chat/completions", ""),
		{Endpoint: deepSeekChatEndpoint, CustomProtocol: "unknown", APIKey: "catalog-test-key"},
		{Endpoint: deepSeekChatEndpoint, APIKey: "bad key"},
		{Endpoint: "https://api.deepseek.com/chat/completions?x=1", APIKey: "catalog-test-key"},
		{Endpoint: openAIResponsesEndpoint, APIKey: "catalog-test-key", Model: "bad model"},
		{Endpoint: "http://127.0.0.1:11434/v1/chat/completions", CustomProtocol: "ollama"},
	} {
		called = false
		if _, err := loadModelsWithTransport(t.Context(), cfg, base); err == nil || called {
			t.Errorf("invalid configuration reached transport: cfg=%+v called=%t err=%v", cfg, called, err)
		}
	}
	ollamaCloud := Config{Endpoint: "http://127.0.0.1:11434/v1/chat/completions", CustomProtocol: "ollama", Model: "deepseek:cloud", AllowLoopbackHTTP: true}
	if _, err := loadModelsWithTransport(t.Context(), ollamaCloud, base); err == nil || called {
		t.Fatalf("Ollama cloud route reached transport: called=%t err=%v", called, err)
	}
	if _, _, err := decodeModelCatalog([]byte(`{"data":[{"id":"x"}],"has_more":true}`), catalogAnthropic, 0); !errors.Is(err, ErrInvalidModelCatalog) {
		t.Fatalf("missing Anthropic cursor accepted: %v", err)
	}
}
