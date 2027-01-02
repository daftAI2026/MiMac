// Package qwenlive provides Qwen real-time speech recognition adapters.
package qwenlive

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	SampleRate = 16000

	DefaultEndpoint  = "wss://dashscope.aliyuncs.com/api-ws/v1/inference"
	DefaultModel     = "qwen-audio-4-asr-streaming"
	RealtimeEndpoint = "wss://dashscope.aliyuncs.com/api-ws/v1/realtime"
	RealtimeModel    = "qwen3-asr-flash-realtime"

	OpenTimeout  = 5 * time.Second
	FinalTimeout = 8 * time.Second

	defaultMaxAudioBytes = 120 * SampleRate * 2
	maxAudioBytes        = 24 << 20
	maxAPIKeyBytes       = 4096
	maxLanguageBytes     = 32
	maxHotwords          = 50
	maxHotwordBytes      = 256
	maxHotwordTotalBytes = 4096
)

var (
	ErrConfig       = errors.New("qwen live: invalid configuration")
	ErrCredentials  = errors.New("qwen live: API key is required")
	ErrConnect      = errors.New("qwen live: WebSocket handshake failed")
	ErrTransport    = errors.New("qwen live: connection ended before task completion")
	ErrProtocol     = errors.New("qwen live: invalid protocol response")
	ErrServer       = errors.New("qwen live: provider rejected the session")
	ErrAudioTooLong = errors.New("qwen live: audio exceeded the session limit")
	errEnded        = errors.New("qwen live: session ended")
)

// Config contains non-secret settings for one provider session.
type Config struct {
	Endpoint      string   `json:"endpoint,omitempty"`
	Model         string   `json:"model,omitempty"`
	Language      string   `json:"language,omitempty"`
	Hotwords      []string `json:"hotwords,omitempty"`
	MaxAudioBytes int      `json:"max_audio_bytes,omitempty"`
}

func (Config) String() string   { return "Qwen live configuration" }
func (Config) GoString() string { return "Qwen live configuration" }

// Normalize fills defaults and validates the endpoint and all request limits.
func (c Config) Normalize() (Config, error) {
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	c.Model = strings.TrimSpace(c.Model)
	c.Language = strings.TrimSpace(c.Language)
	if c.Model == "" {
		c.Model = DefaultModel
	}
	if c.Model != DefaultModel && c.Model != "qwen-audio-3.1-asr-flash-streaming" && c.Model != RealtimeModel {
		return Config{}, ErrConfig
	}
	if c.Endpoint == "" {
		if c.Model == RealtimeModel {
			c.Endpoint = RealtimeEndpoint
		} else {
			c.Endpoint = DefaultEndpoint
		}
	}
	if c.MaxAudioBytes == 0 {
		c.MaxAudioBytes = defaultMaxAudioBytes
	}
	if !validText(c.Model, 256) || strings.IndexFunc(c.Model, unicode.IsSpace) >= 0 ||
		!validText(c.Language, maxLanguageBytes) || strings.IndexFunc(c.Language, unicode.IsSpace) >= 0 ||
		c.MaxAudioBytes < 2 || c.MaxAudioBytes > maxAudioBytes || c.MaxAudioBytes%2 != 0 {
		return Config{}, ErrConfig
	}
	if c.Model == RealtimeModel && len(c.Hotwords) != 0 {
		return Config{}, ErrConfig
	}
	words, err := normalizeHotwords(c.Hotwords)
	if err != nil {
		return Config{}, err
	}
	c.Hotwords = words
	u, err := normalizeEndpoint(c.Endpoint, expectedPath(c.Model))
	if err != nil {
		return Config{}, err
	}
	c.Endpoint = u.String()
	return c, nil
}

// Credentials are passed for one session and must come from the host's secret store.
type Credentials struct {
	APIKey string
}

func (Credentials) String() string   { return "Qwen live credentials" }
func (Credentials) GoString() string { return "Qwen live credentials" }

func (c Credentials) valid() bool {
	if len(c.APIKey) == 0 || len(c.APIKey) > maxAPIKeyBytes {
		return false
	}
	for i := range len(c.APIKey) {
		if c.APIKey[i] < '!' || c.APIKey[i] > '~' {
			return false
		}
	}
	return true
}

func normalizeEndpoint(raw, path string) (*url.URL, error) {
	if len(raw) > 2048 || strings.Contains(raw, "#") {
		return nil, ErrConfig
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Opaque != "" || strings.ContainsAny(u.Host, "%\\") {
		return nil, ErrConfig
	}
	if u.Scheme != "wss" && (u.Scheme != "ws" || !isLoopback(u.Hostname())) {
		return nil, ErrConfig
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil, ErrConfig
		}
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = path
	} else if u.EscapedPath() != path {
		return nil, ErrConfig
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.RawPath = ""
	u.Fragment = ""
	return u, nil
}

func expectedPath(model string) string {
	if model == RealtimeModel {
		return "/api-ws/v1/realtime"
	}
	return "/api-ws/v1/inference"
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normalizeHotwords(words []string) ([]string, error) {
	if len(words) > maxHotwords {
		return nil, ErrConfig
	}
	if len(words) == 0 {
		return nil, nil
	}
	result := make([]string, 0, len(words))
	seen := make(map[string]struct{}, len(words))
	total := 0
	for _, word := range words {
		word = strings.TrimSpace(word)
		if !validText(word, maxHotwordBytes) || strings.TrimSpace(word) == "" {
			return nil, ErrConfig
		}
		if _, ok := seen[word]; ok {
			continue
		}
		total += len(word)
		if total > maxHotwordTotalBytes {
			return nil, ErrConfig
		}
		seen[word] = struct{}{}
		result = append(result, word)
	}
	return result, nil
}

func validText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}
