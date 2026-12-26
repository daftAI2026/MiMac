// [INPUT] Validated Seed-ASR configuration, credential mode, live probe policy and context.
// [OUTPUT] An authenticated WebSocket start check and stable error classification.
// [POS] Streaming ASR adapter probe, called by the host without sending audio.
package volcasr

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/voicetools"
)

const maxHandshakeBytes = 64 << 10

var errHandshakeReadLimit = errors.New("seed ASR: handshake read limit reached")

// TestConnection checks the Seed-ASR WebSocket handshake and start request.
// It does not send audio or expose provider response data.
func TestConnection(ctx context.Context, cfg Config, credentials Credentials) error {
	return defaultClient.TestConnection(ctx, cfg, credentials)
}

func (c *Client) TestConnection(ctx context.Context, cfg Config, credentials Credentials) error {
	ws, _, err := c.startWebSocket(ctx, cfg, credentials, nil, privacy.PurposeCatalogProbe, privacy.PhaseUserInitiated)
	if denied := privacy.Denial(err); denied != nil {
		return denied
	}
	if err != nil {
		return classifyConnectionProbeError(err)
	}
	// No audio, session goroutines or queue are needed for a probe.
	closeSocket(ws)
	return nil
}

func classifyConnectionProbeError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return voicetools.ErrProbeTimeout
	case errors.Is(err, ErrCredentials):
		return voicetools.ErrProbeAuthentication
	case errors.Is(err, ErrConfig):
		return voicetools.ErrProbeEndpoint
	case errors.Is(err, ErrConnect):
		if info, ok := FailureInfo(err); ok && info.HandshakeError != nil {
			return info.HandshakeError
		}
		return voicetools.ErrProbeNetwork
	case errors.Is(err, ErrTransport):
		return voicetools.ErrProbeNetwork
	case errors.Is(err, ErrServer):
		return voicetools.ErrProbeServer
	case errors.Is(err, ErrProtocol):
		return voicetools.ErrProbeProtocol
	default:
		return voicetools.ErrProbeProtocol
	}
}

func classifyProbeHandshakeStatus(status int) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return voicetools.ErrProbeAuthentication
	case status == http.StatusTooManyRequests:
		return voicetools.ErrProbeRateLimit
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return voicetools.ErrProbeTimeout
	case status >= http.StatusInternalServerError:
		return voicetools.ErrProbeServer
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return voicetools.ErrProbeEndpoint
	case status >= http.StatusMultipleChoices && status < http.StatusBadRequest:
		return voicetools.ErrProbeEndpoint
	default:
		return voicetools.ErrProbeProtocol
	}
}

func classifyDialProbeError(err error) error {
	var networkErr net.Error
	if errors.As(err, &networkErr) {
		if networkErr.Timeout() {
			return voicetools.ErrProbeTimeout
		}
		return voicetools.ErrProbeNetwork
	}
	return voicetools.ErrProbeEndpoint
}

// Mirror x/net/websocket's ws/wss dial path. The same connection and
// startup deadline cover the upgrade, start request and acknowledgement.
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
			// NewClient defers resp.Body.Close, which can drain a stalled
			// rejection body. This socket will never be reused. Stop at the
			// status line and leave all successful upgrades to NewClient.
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
