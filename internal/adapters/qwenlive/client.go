package qwenlive

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/voicetools"
)

const maxHandshakeBytes = 64 << 10

var errHandshakeReadLimit = errors.New("qwen live: handshake read limit reached")

// Client performs Qwen WebSocket requests. Configure Policy before use.
type Client struct {
	Policy             func() privacy.EgressPolicy
	blocked, forwarded atomic.Uint64
}

func (c *Client) Blocked() uint64   { return c.blocked.Load() }
func (c *Client) Forwarded() uint64 { return c.forwarded.Load() }

var defaultClient Client

// Open starts one live recognition session. The context bounds only the
// handshake and task/session initialization; Close owns the returned Sink.
func Open(ctx context.Context, cfg Config, credentials Credentials) (*Sink, error) {
	return defaultClient.Open(ctx, cfg, credentials)
}

func (c *Client) Open(ctx context.Context, cfg Config, credentials Credentials) (*Sink, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := cfg.Normalize()
	if err != nil {
		return nil, err
	}
	if !credentials.valid() {
		return nil, ErrCredentials
	}
	openCtx, cancel := context.WithTimeout(ctx, OpenTimeout)
	defer cancel()
	ws, _, err := c.connect(openCtx, cfg, credentials, privacy.PurposeCloudASR, privacy.PhasePreStop, len(cfg.Hotwords) > 0)
	if err != nil {
		return nil, err
	}
	closeOnError := true
	defer func() {
		if closeOnError {
			closeSocket(ws)
		}
	}()
	deadline, ok := openCtx.Deadline()
	if !ok {
		deadline = time.Now().Add(OpenTimeout)
	}
	if err := c.authorize(cfg, privacy.PurposeCloudASR, privacy.PhasePreStop, len(cfg.Hotwords) > 0); err != nil {
		return nil, err
	}
	if err := openCtx.Err(); err != nil {
		return nil, err
	}
	protocol := protocolFor(cfg)
	taskID, err := newTaskID()
	if err != nil {
		return nil, ErrConnect
	}
	stopped := make(chan struct{})
	stopStart := context.AfterFunc(openCtx, func() {
		_ = ws.SetDeadline(time.Now())
		close(stopped)
	})
	startErr := protocol.start(openCtx, ws, cfg, taskID, deadline)
	if !stopStart() {
		<-stopped
	}
	if startErr != nil {
		if openCtx.Err() != nil {
			return nil, openCtx.Err()
		}
		return nil, startErr
	}
	if err := openCtx.Err(); err != nil {
		return nil, err
	}
	if err := ws.SetDeadline(time.Time{}); err != nil {
		return nil, ErrTransport
	}
	session, sessionCancel := context.WithCancel(context.Background())
	s := newSink(session, sessionCancel, ws, protocol, taskID, cfg.MaxAudioBytes)
	closeOnError = false
	return s, nil
}

// Probe checks only the authenticated WebSocket upgrade. It sends no
// application event or audio data.
func Probe(ctx context.Context, cfg Config, credentials Credentials) error {
	return defaultClient.Probe(ctx, cfg, credentials)
}

func (c *Client) Probe(ctx context.Context, cfg Config, credentials Credentials) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, err := cfg.Normalize()
	if err != nil {
		return voicetools.ErrProbeEndpoint
	}
	if !credentials.valid() {
		return voicetools.ErrProbeAuthentication
	}
	openCtx, cancel := context.WithTimeout(ctx, OpenTimeout)
	defer cancel()
	ws, status, err := c.connect(openCtx, cfg, credentials, privacy.PurposeCatalogProbe, privacy.PhaseUserInitiated, false)
	if denied := privacy.Denial(err); denied != nil {
		return denied
	}
	if err != nil {
		return classifyProbeError(openCtx, status, err)
	}
	closeSocket(ws)
	return nil
}

func (c *Client) connect(ctx context.Context, cfg Config, credentials Credentials, purpose privacy.EgressPurpose, phase privacy.EgressPhase, glossary bool) (*websocket.Conn, int, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u == nil || u.Host == "" {
		return nil, 0, ErrConfig
	}
	policy := privacy.CurrentPolicy(c.Policy)
	if _, err := privacy.Authorize(policy, purpose, phase, u.Host); err != nil {
		c.blocked.Add(1)
		return nil, 0, err
	}
	if glossary {
		if _, err := privacy.Authorize(policy, privacy.PurposeCloudGlossaryHint, phase, u.Host); err != nil {
			c.blocked.Add(1)
			return nil, 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	endpoint, err := endpointWithModel(cfg.Endpoint, cfg.Model)
	if err != nil {
		return nil, 0, err
	}
	originScheme := "https"
	if strings.HasPrefix(cfg.Endpoint, "ws://") {
		originScheme = "http"
	}
	origin := originScheme + "://" + u.Host
	wsConfig, err := websocket.NewConfig(endpoint, origin)
	if err != nil {
		return nil, 0, ErrConfig
	}
	wsConfig.Header = make(http.Header)
	wsConfig.Header.Set("Authorization", "Bearer "+credentials.APIKey)
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(OpenTimeout)
	}
	c.forwarded.Add(1)
	conn, err := dialContext(ctx, wsConfig)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, ErrConnect
	}
	handshake := &handshakeConn{Conn: conn}
	if err := handshake.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, 0, ErrConnect
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = handshake.SetDeadline(time.Now())
		close(stopped)
	})
	ws, err := websocket.NewClient(wsConfig, handshake)
	if !stop() {
		<-stopped
	}
	wsConfig.Header = nil
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, handshake.status, ctx.Err()
		}
		return nil, handshake.status, ErrConnect
	}
	handshake.unlimited = true
	ws.MaxPayloadBytes = maxResponseBytes
	return ws, handshake.status, nil
}

func (c *Client) authorize(cfg Config, purpose privacy.EgressPurpose, phase privacy.EgressPhase, glossary bool) error {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u == nil || u.Host == "" {
		return ErrConfig
	}
	policy := privacy.CurrentPolicy(c.Policy)
	if _, err := privacy.Authorize(policy, purpose, phase, u.Host); err != nil {
		c.blocked.Add(1)
		return err
	}
	if glossary {
		if _, err := privacy.Authorize(policy, privacy.PurposeCloudGlossaryHint, phase, u.Host); err != nil {
			c.blocked.Add(1)
			return err
		}
	}
	return nil
}

func classifyProbeError(ctx context.Context, status int, err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
		return voicetools.ErrProbeTimeout
	}
	if errors.Is(err, ErrCredentials) {
		return voicetools.ErrProbeAuthentication
	}
	if errors.Is(err, ErrConfig) {
		return voicetools.ErrProbeEndpoint
	}
	if status != 0 {
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return voicetools.ErrProbeAuthentication
		case status == http.StatusTooManyRequests:
			return voicetools.ErrProbeRateLimit
		case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
			return voicetools.ErrProbeTimeout
		case status >= http.StatusInternalServerError:
			return voicetools.ErrProbeServer
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status >= 300 && status < 400:
			return voicetools.ErrProbeEndpoint
		default:
			return voicetools.ErrProbeProtocol
		}
	}
	var networkErr net.Error
	if errors.As(err, &networkErr) && networkErr.Timeout() {
		return voicetools.ErrProbeTimeout
	}
	if errors.Is(err, ErrConnect) || errors.Is(err, ErrTransport) {
		return voicetools.ErrProbeNetwork
	}
	if errors.Is(err, ErrServer) {
		return voicetools.ErrProbeServer
	}
	if errors.Is(err, ErrProtocol) {
		return voicetools.ErrProbeProtocol
	}
	return voicetools.ErrProbeProtocol
}

func classifyDialError(err error) error {
	var networkErr net.Error
	if errors.As(err, &networkErr) {
		if networkErr.Timeout() {
			return voicetools.ErrProbeTimeout
		}
		return voicetools.ErrProbeNetwork
	}
	return voicetools.ErrProbeEndpoint
}

func dialContext(ctx context.Context, config *websocket.Config) (net.Conn, error) {
	address, err := websocketAddress(config.Location)
	if err != nil {
		return nil, err
	}
	dialer := config.Dialer
	if dialer == nil {
		dialer = &net.Dialer{}
	}
	switch config.Location.Scheme {
	case "ws":
		return dialer.DialContext(ctx, "tcp", address)
	case "wss":
		return (&tls.Dialer{NetDialer: dialer, Config: config.TlsConfig}).DialContext(ctx, "tcp", address)
	default:
		return nil, websocket.ErrBadScheme
	}
}

func websocketAddress(location *url.URL) (string, error) {
	if location == nil || location.Hostname() == "" {
		return "", websocket.ErrBadWebSocketLocation
	}
	if _, _, err := net.SplitHostPort(location.Host); err == nil {
		return location.Host, nil
	}
	port := ""
	switch location.Scheme {
	case "ws":
		port = "80"
	case "wss":
		port = "443"
	default:
		return "", websocket.ErrBadScheme
	}
	return net.JoinHostPort(location.Hostname(), port), nil
}

type handshakeConn struct {
	net.Conn
	line           []byte
	status         int
	lineParsed     bool
	handshakeBytes int
	unlimited      bool
}

func (c *handshakeConn) Read(p []byte) (int, error) {
	if c.unlimited {
		return c.Conn.Read(p)
	}
	remaining := maxHandshakeBytes - c.handshakeBytes
	if remaining <= 0 {
		return 0, errHandshakeReadLimit
	}
	n, err := c.Conn.Read(p[:min(len(p), remaining)])
	c.handshakeBytes += n
	if c.lineParsed || n == 0 {
		return n, err
	}
	for _, b := range p[:n] {
		if b == '\n' || len(c.line) == 256 {
			c.parseStatusLine()
			c.lineParsed = true
			c.line = nil
			if c.status != 0 && c.status != http.StatusSwitchingProtocols {
				return 0, websocket.ErrBadStatus
			}
			break
		}
		c.line = append(c.line, b)
	}
	return n, err
}

func (c *handshakeConn) parseStatusLine() {
	line := strings.TrimSuffix(string(c.line), "\r")
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return
	}
	if _, _, valid := http.ParseHTTPVersion(fields[0]); !valid {
		return
	}
	status, err := strconv.Atoi(fields[1])
	if err == nil && status >= 100 && status <= 599 {
		c.status = status
	}
}

func closeSocket(ws *websocket.Conn) {
	if ws == nil {
		return
	}
	_ = ws.SetDeadline(time.Now().Add(50 * time.Millisecond))
	_ = ws.Close()
}
