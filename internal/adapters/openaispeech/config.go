package openaispeech

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mimac.local/mimac/internal/adapters/qwenlive"
)

const (
	SampleRate             = 16000
	DefaultBaseURL         = "https://api.openai.com/v1"
	DefaultModel           = "gpt-transcribe"
	DeepgramBaseURL        = "https://api.deepgram.com/v1"
	DeepgramDefaultModel   = "nova-3"
	ElevenLabsBaseURL      = "https://api.elevenlabs.io/v1"
	ElevenLabsDefaultModel = "scribe_v2"
	QwenBaseURL            = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	QwenDefaultModel       = "qwen3-asr-flash"
	FunASRBaseURL          = "https://dashscope.aliyuncs.com/api/v1"
	FunASRDefaultModel     = "fun-asr-flash-2026-06-15"
	DefaultTimeout         = 60 * time.Second
	defaultMaxAudioBytes   = 120 * SampleRate * 2
	maxAudioBytes          = 24 << 20
	maxAPIKeyBytes         = 4096
	maxPromptBytes         = 4096
)

var (
	ErrInvalidConfig = errors.New("transcription: invalid configuration")
	ErrUnauthorized  = errors.New("transcription: authorization rejected")
	ErrRateLimited   = errors.New("transcription: rate limited")
	ErrNetwork       = errors.New("transcription: network request failed")
	ErrServer        = errors.New("transcription: server failed")
	ErrRequest       = errors.New("transcription: server rejected the request")
	ErrResponse      = errors.New("transcription: invalid response")
	ErrAudioTooLong  = errors.New("transcription: audio exceeded the session limit")
	ErrSessionEnded  = errors.New("transcription: audio session ended")
)

type Protocol string

const (
	ProtocolDeepgram   Protocol = "deepgram"
	ProtocolElevenLabs Protocol = "elevenlabs"
	ProtocolQwen       Protocol = "qwen-asr"
	// Live profiles share persisted settings and account scoping only.
	ProtocolQwenLive     Protocol = "qwen-audio-asr-streaming"
	ProtocolQwenRealtime Protocol = "qwen3-asr-realtime"
	ProtocolFunASR       Protocol = "fun-asr-flash"
)

type Config struct {
	Protocol                Protocol      `json:"protocol,omitempty"`
	BaseURL                 string        `json:"base_url,omitempty"`
	Model                   string        `json:"model,omitempty"`
	Language                string        `json:"language,omitempty"`
	Prompt                  string        `json:"prompt,omitempty"`
	APIKey                  string        `json:"-"`
	OpenAILanguageHints     bool          `json:"-"`
	Timeout                 time.Duration `json:"timeout,omitempty"`
	MaxAudioBytes           int           `json:"max_audio_bytes,omitempty"`
	UseForDictationFallback bool          `json:"use_for_dictation_fallback,omitempty"`
}

func (Config) String() string     { return "transcription configuration" }
func (c Config) GoString() string { return c.String() }

func (c Config) Normalize() (Config, error) {
	c.BaseURL = strings.TrimSpace(c.BaseURL)
	c.Model = strings.TrimSpace(c.Model)
	c.Language = strings.TrimSpace(c.Language)
	c.Prompt = strings.TrimSpace(c.Prompt)
	baseURL, model := DefaultBaseURL, DefaultModel
	switch c.Protocol {
	case "":
	case ProtocolDeepgram:
		baseURL, model = DeepgramBaseURL, DeepgramDefaultModel
	case ProtocolElevenLabs:
		baseURL, model = ElevenLabsBaseURL, ElevenLabsDefaultModel
	case ProtocolQwen:
		baseURL, model = QwenBaseURL, QwenDefaultModel
	case ProtocolQwenLive:
		baseURL, model = qwenlive.DefaultEndpoint, qwenlive.DefaultModel
	case ProtocolQwenRealtime:
		baseURL, model = qwenlive.RealtimeEndpoint, qwenlive.RealtimeModel
	case ProtocolFunASR:
		baseURL, model = FunASRBaseURL, FunASRDefaultModel
	default:
		return Config{}, ErrInvalidConfig
	}
	if c.BaseURL == "" {
		c.BaseURL = baseURL
	}
	if c.Model == "" {
		c.Model = model
	}
	if c.Timeout == 0 {
		c.Timeout = DefaultTimeout
	}
	if c.MaxAudioBytes == 0 {
		c.MaxAudioBytes = defaultMaxAudioBytes
	}
	if c.Protocol == ProtocolQwen && c.MaxAudioBytes > qwenMaxPCMBytes {
		return Config{}, ErrInvalidConfig
	}
	if c.Protocol == ProtocolFunASR && c.MaxAudioBytes > 300*SampleRate*2 {
		return Config{}, ErrInvalidConfig
	}
	if len(c.BaseURL) > 2048 || !validText(c.Model, 256) || strings.IndexFunc(c.Model, unicode.IsSpace) >= 0 ||
		!validText(c.Language, 32) || strings.IndexFunc(c.Language, unicode.IsSpace) >= 0 ||
		!validText(c.Prompt, maxPromptBytes) || !ValidAPIKey(c.APIKey) ||
		c.Timeout < 0 || c.Timeout > 5*time.Minute || c.MaxAudioBytes < 2 || c.MaxAudioBytes > maxAudioBytes || c.MaxAudioBytes%2 != 0 {
		return Config{}, ErrInvalidConfig
	}
	if c.IsQwenStream() {
		if c.UseForDictationFallback || c.Prompt != "" || (c.Model == qwenlive.RealtimeModel) != (c.Protocol == ProtocolQwenRealtime) {
			return Config{}, ErrInvalidConfig
		}
		live, err := c.QwenStreamConfig().Normalize()
		if err != nil {
			return Config{}, ErrInvalidConfig
		}
		c.BaseURL = live.Endpoint
		return c, nil
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		strings.Contains(c.BaseURL, "#") || strings.ContainsAny(u.Host, "%\\") {
		return Config{}, ErrInvalidConfig
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return Config{}, ErrInvalidConfig
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return Config{}, ErrInvalidConfig
		}
	}
	u.Host = strings.ToLower(u.Host)
	c.BaseURL = strings.TrimRight(u.String(), "/")
	return c, nil
}

func isLoopback(host string) bool {
	addr, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || (err == nil && addr.Unmap().IsLoopback())
}

func ValidAPIKey(key string) bool {
	return len(key) <= maxAPIKeyBytes && strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) == -1
}

func validText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func (c Config) IsQwenStream() bool {
	return c.Protocol == ProtocolQwenLive || c.Protocol == ProtocolQwenRealtime
}

// QwenStreamConfig omits credentials and glossary grants. The host resolves
// those afresh for the selected destination when a press actually starts.
func (c Config) QwenStreamConfig() qwenlive.Config {
	return qwenlive.Config{Endpoint: c.BaseURL, Model: c.Model, Language: c.Language, MaxAudioBytes: c.MaxAudioBytes}
}
