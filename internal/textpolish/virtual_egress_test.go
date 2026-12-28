package textpolish

import (
	"context"
	"net/netip"
	"net/url"
	"testing"
)

func controlContextDecision(t *testing.T, config Config, address string) error {
	t.Helper()
	client, err := NewClient(config)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	u, err := url.Parse(client.config.Endpoint)
	if err != nil {
		t.Fatalf("parse validated endpoint: %v", err)
	}
	return restrictedDialer(client.config, client.local, u.Hostname()).ControlContext(context.Background(), "tcp", address, nil)
}

func TestKnownCloudEndpointsAllowBenchmarkVirtualEgress(t *testing.T) {
	endpoints := []string{
		openAIResponsesEndpoint,
		anthropicMessagesEndpoint,
		geminiChatEndpoint,
		deepSeekChatEndpoint,
		openRouterChatEndpoint,
	}
	for _, endpoint := range endpoints {
		t.Run(endpoint, func(t *testing.T) {
			if err := controlContextDecision(t, Config{Endpoint: endpoint, Model: "fixed"}, "198.18.0.1:443"); err != nil {
				t.Fatalf("known cloud endpoint rejected virtual egress: %v", err)
			}
		})
	}
}

func TestBenchmarkVirtualEgressExceptionIsNarrow(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		address  string
		wantPass bool
	}{
		{
			name:     "ordinary public peer remains allowed",
			config:   Config{Endpoint: "https://worker.invalid/v1/chat/completions", Model: "fixed"},
			address:  "8.8.8.8:443",
			wantPass: true,
		},
		{
			name:    "custom protocol cannot use virtual egress exception",
			config:  Config{Endpoint: deepSeekChatEndpoint, CustomProtocol: "chat", Model: "fixed"},
			address: "198.18.0.1:443",
		},
		{
			name:    "generic provider lookalike cannot use exception",
			config:  Config{Endpoint: "https://api.deepseek.com:443/chat/completions", Model: "fixed"},
			address: "198.18.0.1:443",
		},
		{
			name:    "custom nonstandard port cannot use exception",
			config:  Config{Endpoint: "https://worker.invalid:8443/v1/chat/completions", CustomProtocol: "chat", Model: "fixed"},
			address: "198.18.0.1:443",
		},
		{
			name:    "virtual range is limited to destination port 443",
			config:  Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"},
			address: "198.18.0.1:8443",
		},
		{
			name:     "adjacent benchmark range follows existing public policy",
			config:   Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"},
			address:  "198.17.255.254:443",
			wantPass: true,
		},
		{
			name:     "adjacent public range follows existing public policy",
			config:   Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"},
			address:  "198.20.0.1:443",
			wantPass: true,
		},
		{
			name:    "documentation range stays denied",
			config:  Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"},
			address: "192.0.2.1:443",
		},
		{
			name:    "other reserved range stays denied",
			config:  Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"},
			address: "198.51.100.1:443",
		},
		{
			name:    "loopback does not gain cloud exception",
			config:  Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"},
			address: "127.0.0.1:443",
		},
		{
			name: "local route remains pinned to its configured loopback peer",
			config: Config{
				Endpoint: "http://127.0.0.1:11434/v1/chat/completions", CustomProtocol: "ollama",
				Model: "fixed", AllowLoopbackHTTP: true,
			},
			address:  "127.0.0.1:11434",
			wantPass: true,
		},
		{
			name: "local route cannot use virtual egress exception",
			config: Config{
				Endpoint: "http://127.0.0.1:11434/v1/chat/completions", CustomProtocol: "ollama",
				Model: "fixed", AllowLoopbackHTTP: true,
			},
			address: "198.18.0.1:443",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotErr := controlContextDecision(t, tc.config, tc.address)
			if tc.wantPass && gotErr != nil {
				t.Fatalf("expected peer to pass ControlContext, got %v", gotErr)
			}
			if !tc.wantPass && gotErr == nil {
				t.Fatal("expected peer to be rejected by ControlContext")
			}
		})
	}
}

func TestPublicAddressStillRejectsBenchmarkVirtualEgress(t *testing.T) {
	if publicAddress(netip.MustParseAddr("198.18.0.1")) {
		t.Fatal("publicAddress must continue to reject 198.18.0.0/15")
	}
	if err := controlContextDecision(t, Config{Endpoint: openAIResponsesEndpoint, Model: "fixed"}, "198.18.0.1:443"); err != nil {
		t.Fatalf("known endpoint ControlContext should independently permit the virtual peer: %v", err)
	}
}
