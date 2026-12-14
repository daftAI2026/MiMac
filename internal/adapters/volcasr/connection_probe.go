// [INPUT] Validated Seed-ASR configuration, credential mode and cancelable context.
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
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/voicetools"
)

const maxProbeHandshakeBytes = 64 << 10

var errProbeHandshakeReadLimit = errors.New("seed ASR: handshake read limit reached")

// TestConnection checks the Seed-ASR WebSocket handshake and start request.
// It does not send audio or expose provider response data.
func TestConnection(ctx context.Context, cfg Config, credentials Credentials) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()

	sink, err, status, dialErr := open(probeCtx, cfg, credentials, true)
	if err != nil {
		return classifyConnectionProbeError(err, dialErr, status)
	}
	if err := sink.Close(); err != nil {
		return classifyConnectionProbeError(err, nil, 0)
	}
	return nil
}

func classifyConnectionProbeError(err, dialErr error, status int) error {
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
		if status != 0 {
			return classifyProbeHandshakeStatus(status)
		}
		return classifyDialProbeError(dialErr)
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
	var dialErr *websocket.DialError
	if !errors.As(err, &dialErr) {
		return voicetools.ErrProbeEndpoint
	}
	if errors.Is(dialErr.Err, websocket.ErrBadStatus) {
		// A malformed or absent status line cannot be safely classified further.
		return voicetools.ErrProbeEndpoint
	}
	var networkErr net.Error
	if errors.As(dialErr.Err, &networkErr) {
		if networkErr.Timeout() {
			return voicetools.ErrProbeTimeout
		}
		return voicetools.ErrProbeNetwork
	}
	return voicetools.ErrProbeEndpoint
}

// dialProbeContext mirrors x/net/websocket's ws/wss dial path, then uses its
// exported NewClient handshake while capturing only the HTTP status line. The
// wrapper retains no headers, body, or credential data.
func dialProbeContext(ctx context.Context, config *websocket.Config) (*websocket.Conn, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, &websocket.DialError{Config: config, Err: err}
	}
	address, err := websocketAddress(config.Location)
	if err != nil {
		return nil, 0, &websocket.DialError{Config: config, Err: err}
	}
	dialer := config.Dialer
	if dialer == nil {
		dialer = &net.Dialer{}
	}
	var conn net.Conn
	switch config.Location.Scheme {
	case "ws":
		conn, err = dialer.DialContext(ctx, "tcp", address)
	case "wss":
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: config.TlsConfig}).DialContext(ctx, "tcp", address)
	default:
		err = websocket.ErrBadScheme
	}
	if err != nil {
		return nil, 0, &websocket.DialError{Config: config, Err: err}
	}

	statusConn := &probeStatusConn{Conn: conn}
	if deadline, ok := ctx.Deadline(); ok {
		if err := statusConn.SetDeadline(deadline); err != nil {
			_ = statusConn.Close()
			return nil, 0, &websocket.DialError{Config: config, Err: err}
		}
	}
	cancelDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		_ = statusConn.SetDeadline(time.Now())
		close(cancelDone)
	})
	ws, handshakeErr := websocket.NewClient(config, statusConn)
	if !stopCancel() {
		<-cancelDone
	}
	status := statusConn.status
	if handshakeErr != nil {
		_ = statusConn.Close()
		return nil, status, &websocket.DialError{Config: config, Err: handshakeErr}
	}
	if err := ctx.Err(); err != nil {
		_ = statusConn.Close()
		return nil, status, &websocket.DialError{Config: config, Err: err}
	}
	if err := statusConn.SetDeadline(time.Time{}); err != nil {
		_ = statusConn.Close()
		return nil, status, &websocket.DialError{Config: config, Err: err}
	}
	statusConn.unlimited = true
	return ws, status, nil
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

type probeStatusConn struct {
	net.Conn
	line           []byte
	status         int
	lineParsed     bool
	handshakeBytes int
	unlimited      bool
}

func (c *probeStatusConn) Read(p []byte) (int, error) {
	if !c.unlimited {
		remaining := maxProbeHandshakeBytes - c.handshakeBytes
		if remaining <= 0 {
			return 0, errProbeHandshakeReadLimit
		}
		if len(p) > remaining {
			p = p[:remaining]
		}
	}
	n, err := c.Conn.Read(p)
	if !c.unlimited {
		c.handshakeBytes += n
	}
	if c.lineParsed || n == 0 {
		return n, err
	}
	for _, b := range p[:n] {
		if b == '\n' {
			c.parseStatusLine()
			c.lineParsed = true
			c.line = nil
			break
		}
		if len(c.line) == 256 {
			c.lineParsed = true
			c.line = nil
			break
		}
		c.line = append(c.line, b)
	}
	return n, err
}

func (c *probeStatusConn) parseStatusLine() {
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
