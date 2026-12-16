// Package volcasr provides a session-scoped client for Volcengine streaming ASR.
package volcasr

import (
	"errors"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultEndpoint   = "wss://openspeech.bytedance.com/api/v3/sauc/bigmodel_async"
	DefaultResourceID = "volc.seedasr.sauc.duration"
	OpenTimeout       = 5 * time.Second
	FinalTimeout      = 8 * time.Second
	MaxAppIDBytes     = 256
	MaxTokenBytes     = 3800
)

type AuthMode string

const (
	// Keep the zero value compatible with older settings and Keychain items.
	AuthLegacy AuthMode = ""
	AuthAPIKey AuthMode = "api_key"
)

var (
	ErrConfig      = errors.New("streaming ASR: invalid settings")
	ErrCredentials = errors.New("streaming ASR: credentials for the selected authentication mode are required")
	ErrConnect     = errors.New("streaming ASR: WebSocket handshake failed")
	ErrTransport   = errors.New("streaming ASR: connection closed before the final result")
	ErrProtocol    = errors.New("streaming ASR: invalid protocol response")
	ErrServer      = errors.New("streaming ASR: provider rejected the session")
	errEnded       = errors.New("streaming ASR: session ended")
)

// Config contains only non-secret settings. The host owns plugin enablement.
type Config struct {
	Endpoint   string   `json:"endpoint"`
	ResourceID string   `json:"resource_id"`
	AuthMode   AuthMode `json:"auth_mode,omitempty"`
}

func (c Config) Normalize() (Config, error) {
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	c.ResourceID = strings.TrimSpace(c.ResourceID)
	if c.Endpoint == "" {
		c.Endpoint = DefaultEndpoint
	}
	if c.ResourceID == "" {
		c.ResourceID = DefaultResourceID
	}
	if c.AuthMode != AuthLegacy && c.AuthMode != AuthAPIKey {
		return Config{}, ErrConfig
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		strings.Contains(c.Endpoint, "#") || len(c.Endpoint) > 2048 || !validHeader(c.ResourceID, 256) {
		return Config{}, ErrConfig
	}
	ip := net.ParseIP(u.Hostname())
	local := strings.EqualFold(u.Hostname(), "localhost") || ip != nil && ip.IsLoopback()
	if u.Scheme != "wss" && (u.Scheme != "ws" || !local) {
		return Config{}, ErrConfig
	}
	return c, nil
}

// Credentials are supplied for a single press from the system credential store.
type Credentials struct {
	AppID       string
	AccessToken string
	APIKey      string
}

func (c Credentials) Valid(mode AuthMode) bool {
	switch mode {
	case AuthLegacy:
		return c.APIKey == "" && validHeader(c.AppID, MaxAppIDBytes) && validHeader(c.AccessToken, MaxTokenBytes)
	case AuthAPIKey:
		return c.AppID == "" && c.AccessToken == "" && validHeader(c.APIKey, MaxTokenBytes)
	default:
		return false
	}
}

func validHeader(s string, maxLen int) bool {
	if len(s) == 0 || len(s) > maxLen {
		return false
	}
	for i := range len(s) {
		if s[i] <= ' ' || s[i] >= 127 {
			return false
		}
	}
	return true
}
