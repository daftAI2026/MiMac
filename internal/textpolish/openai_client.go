// [INPUT]: 固定端点、模型、凭据、实时出口策略和本次授权的 Request。
// [OUTPUT]: 一次不可重放的 POST，返回通过协议和后验检查的候选或安全错误。
// [POS]: 兼容聊天补全协议的网络适配器，禁止代理、重定向和自动重试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"

	"mimac.local/mimac/internal/privacy"
)

const maxResponseBytes = 64 << 10

var (
	errConfig       = errors.New("invalid_config")
	errInput        = errors.New("invalid_input")
	errUnauthorized = errors.New("unauthorized")
	errTransport    = errors.New("transport_failed")
	// Only these fixed categories may cross into the host UI. No response body.
	ErrCredential = errors.New("credential_rejected")
	ErrBalance    = errors.New("insufficient_balance")
	ErrRateLimit  = errors.New("rate_limited")
	errHTTP       = errors.New("http_failed")
	errResponse   = errors.New("invalid_response")
	errIncomplete = errors.New("incomplete")
)

// Config binds the full chat completions endpoint and exact response model.
// Stream requires strict SSE. AllowLoopbackHTTP only permits literal local
// workers and must never be used to downgrade a cloud route.
type Config struct {
	Endpoint string
	// CustomProtocol explicitly selects a cloud or local connection protocol.
	// Empty preserves exact built-in endpoint recognition and existing generic routes.
	CustomProtocol    string
	Model             string
	APIKey            string
	Stream            bool
	AllowLoopbackHTTP bool
	// CompactLocalPrompt enables the measured short prompt for experimental loopback use.
	// Requests with scoped terms use the full system prompt instead.
	CompactLocalPrompt bool
	Policy             func() privacy.EgressPolicy
	// Phase defaults to post-stop for existing completed-dictation callers.
	Phase privacy.EgressPhase
}

// Client is safe for use by concurrent callers. It stores no request history.
type Client struct {
	config    Config
	protocol  endpointProtocol
	local     bool
	transport *http.Transport
	cloud     *privacy.GuardedTransport
}

// A post-stop conversation can expire while the shared egress policy
// is being consulted. Check its owner again right before the network call.
// Cancellation still belongs to the caller once transport starts.
type postStopGenerationKey struct{}

func checkPostStopOwner(ctx context.Context) error {
	if check, ok := ctx.Value(postStopGenerationKey{}).(func() error); ok {
		return check()
	}
	return nil
}

var _ Polisher = (*Client)(nil)

var (
	hostPattern  = regexp.MustCompile(`^[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)*$`)
	pathPattern  = regexp.MustCompile(`^(/[a-zA-Z0-9._-]+)*/chat/completions$`)
	modelPattern = regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,200}$`)
)

// ValidModelID accepts the model identifier syntax used by this package.
func ValidModelID(model string) bool { return modelPattern.MatchString(model) }

func validCustomModel(model, protocol string) bool {
	if !ValidModelID(model) {
		return false
	}
	if protocol == "ollama" {
		lower := strings.ToLower(model)
		return !strings.HasSuffix(lower, ":cloud") && !strings.HasSuffix(lower, "-cloud")
	}
	return true
}

// NewClient validates configuration without making a connection.
func NewClient(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.Endpoint)
	protocol := protocolForEndpoint(cfg.Endpoint)
	knownEndpoint := knownProviderEndpoint(cfg.Endpoint)
	if err != nil || u.User != nil || strings.ContainsAny(cfg.Endpoint, "?#%") ||
		!modelPattern.MatchString(cfg.Model) || strings.ContainsAny(cfg.APIKey, "\r\n") {
		return nil, errConfig
	}
	custom := cfg.CustomProtocol != ""
	if custom {
		if err := ValidateCustomEndpoint(cfg.Endpoint, cfg.CustomProtocol); err != nil || !validCustomModel(cfg.Model, cfg.CustomProtocol) {
			return nil, errConfig
		}
		switch cfg.CustomProtocol {
		case "chat":
			protocol = protocolCustomChat
		case "responses":
			protocol = protocolCustomResponses
		case "ollama":
			protocol = protocolCustomOllama
		case "lmStudio":
			protocol = protocolCustomLMStudio
		case "magpie":
			protocol = protocolCustomMagpie
		}
		if (cfg.CustomProtocol == "ollama" || cfg.CustomProtocol == "magpie") && cfg.APIKey != "" {
			return nil, errConfig
		}
	} else if (!knownEndpoint && !pathPattern.MatchString(u.Path)) || path.Clean(u.Path) != u.Path {
		return nil, errConfig
	}
	if cfg.Stream && (protocol == protocolResponses || protocol == protocolAnthropic || protocol == protocolCustomResponses ||
		protocol == protocolCustomOllama || protocol == protocolCustomLMStudio || protocol == protocolCustomMagpie) {
		return nil, errConfig
	}
	local := u.Scheme == "http"
	if custom && local && !cfg.AllowLoopbackHTTP {
		return nil, errConfig
	}
	if cfg.CompactLocalPrompt && !local {
		return nil, errConfig
	}
	host := u.Hostname()
	if strings.HasSuffix(u.Host, ":") {
		return nil, errConfig
	}
	if local {
		if !cfg.AllowLoopbackHTTP || (host != "127.0.0.1" && host != "::1") {
			return nil, errConfig
		}
	} else {
		if u.Scheme != "https" || (!custom && u.Port() != "" && u.Port() != "443") {
			return nil, errConfig
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if !publicAddress(ip.Unmap()) {
				return nil, errConfig
			}
		} else if !hostPattern.MatchString(host) {
			return nil, errConfig
		}
	}

	dialer := restrictedDialer(cfg, local, host)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	c := &Client{config: cfg, protocol: protocol, local: local, transport: &http.Transport{
		DialContext: dialer.DialContext, Protocols: protocols,
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: maxResponseBytes,
	}}
	if !local {
		phase := cfg.Phase
		if phase == 0 {
			phase = privacy.PhasePostStop
		}
		c.cloud = &privacy.GuardedTransport{
			Base:          c.transport,
			BeforeForward: checkPostStopOwner,
			Policy:        func() privacy.EgressPolicy { return privacy.CurrentPolicy(cfg.Policy) },
			Purpose:       privacy.PurposeCloudTextPolish, Phase: phase,
		}
	}
	return c, nil
}

var benchmarkVirtualEgress = netip.MustParsePrefix("198.18.0.0/15")

// restrictedDialer pins every resolved peer at connect time. Only exact,
// built-in HTTPS provider endpoints may use the benchmark range as a virtual
// egress peer; publicAddress itself remains unchanged for all other routes.
func restrictedDialer(cfg Config, local bool, host string) *net.Dialer {
	u, parseErr := url.Parse(cfg.Endpoint)
	allowBenchmarkEgress := !local && cfg.CustomProtocol == "" && knownProviderEndpoint(cfg.Endpoint) &&
		parseErr == nil && u.Scheme == "https" && (u.Port() == "" || u.Port() == "443")

	control := func(ctx context.Context, network, address string, _ syscall.RawConn) error {
		dst, err := netip.ParseAddrPort(address)
		if err != nil {
			return errConfig
		}

		allowed := local && dst.Addr().String() == host
		if !local {
			peer := dst.Addr().Unmap()
			allowed = publicAddress(peer)
			if !allowed && allowBenchmarkEgress && dst.Port() == 443 {
				allowed = benchmarkVirtualEgress.Contains(peer)
			}
		}
		if !allowed {
			return errConfig
		}
		return ctx.Err()
	}
	return &net.Dialer{ControlContext: control}
}

// Blocked and Forwarded count cloud attempts only. Local workers are pinned
// to a literal loopback peer and require separate per-request consent.
func (c *Client) Blocked() uint64 {
	if c.local {
		return 0
	}
	return c.cloud.Blocked()
}

func (c *Client) Forwarded() uint64 {
	if c.local {
		return 0
	}
	return c.cloud.Forwarded()
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

var reservedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicAddress(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, p := range reservedNetworks {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func (c *Client) authorized(req Request) bool {
	if !req.ExplicitlyAuthorized {
		return false
	}
	switch req.Mode {
	case ModeManualConfirmOnly:
		return true
	case ModeAutoLocal:
		return c.local
	case ModeAutoCloudExplicit:
		return !c.local
	}
	return false
}

// Polish never publishes deltas. The caller may impose a shorter deadline
// than the eight-second maximum for a manual request.
func (c *Client) Polish(ctx context.Context, req Request) (resp Response, err error) {
	return c.polish(ctx, req, nil, maxRequestBytes)
}

func (c *Client) polish(ctx context.Context, req Request, history []chatMessage, requestLimit int) (resp Response, err error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	defer func() {
		if ctx.Err() != nil {
			resp, err = Response{Status: StatusFailed}, ctx.Err()
		}
		if err != nil {
			resp.RejectionReason = err.Error()
		}
		resp.LatencyMS = time.Since(start).Milliseconds()
	}()
	resp.Status = StatusRejected
	if !c.authorized(req) {
		return resp, errUnauthorized
	}
	if !validText(req.RawText) {
		return resp, errInput
	}
	payload, err := providerRequestBody(c.protocol, req, c.config.Model, c.config.Stream, history, requestLimit, c.config.CompactLocalPrompt)
	if err != nil {
		return resp, err
	}
	if c.protocol == protocolCustomMagpie {
		if err := c.checkMagpie(ctx); err != nil {
			return resp, err
		}
	}
	resp.Status = StatusFailed
	data, err := c.post(ctx, payload, len(req.ScopedTerms) > 0)
	if err != nil {
		return resp, err
	}
	candidate, finish, err := parseProviderCompletion(data, c.config.Model, c.protocol, c.config.Stream)
	resp.FinishReason = finish
	if err != nil {
		return resp, err
	}
	if key := c.config.APIKey; key != "" && strings.Contains(candidate, key) {
		return resp, errResponse
	}
	check := ValidateCandidate
	if req.dictation {
		check = validateDictation
	}
	if result := check(req.RawText, candidate); !result.Accepted {
		resp.Status = StatusRejected
		return resp, errors.New(result.RejectionReason)
	}
	resp.Status, resp.Candidate = StatusAccepted, candidate
	return resp, nil
}

func (c *Client) post(ctx context.Context, payload []byte, glossaryHint bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.Endpoint, bytes.NewReader(payload))
	if err != nil || ctx.Err() != nil {
		return nil, errTransport
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	if c.protocol == protocolCustomMagpie {
		req.Header.Set("Authorization", "Bearer "+magpieCatalogClient)
	} else if c.config.APIKey != "" {
		if c.protocol == protocolAnthropic {
			req.Header.Set("x-api-key", c.config.APIKey)
		} else {
			req.Header.Set("Authorization", "Bearer "+c.config.APIKey)
		}
	}
	if c.protocol == protocolAnthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	expected := "application/json"
	if c.config.Stream {
		expected = "text/event-stream"
	}
	req.Header.Set("Accept", expected)
	// RoundTrip has no redirect or cookie handling. A fresh HTTP/1 connection
	// and a non-replayable body also exclude transparent request retries.
	var res *http.Response
	if c.local {
		res, err = c.transport.RoundTrip(req)
	} else {
		res, err = c.cloud.Send(req, glossaryHint)
	}
	if denied := privacy.Denial(err); denied != nil {
		return nil, denied
	}
	if err != nil {
		if errors.Is(err, errPostStopGeneration) {
			return nil, err
		}
		return nil, errTransport
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if !c.local {
			switch res.StatusCode {
			case http.StatusUnauthorized, http.StatusForbidden:
				return nil, ErrCredential
			case http.StatusPaymentRequired:
				return nil, ErrBalance
			case http.StatusTooManyRequests:
				return nil, ErrRateLimit
			}
		}
		return nil, errHTTP
	}
	media, params, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != expected || len(res.Header.Values("Content-Type")) != 1 ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) ||
		res.Header.Get("Content-Encoding") != "" {
		return nil, errResponse
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return nil, errResponse
	}
	return data, nil
}
