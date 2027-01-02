// [INPUT] Provider configuration, PCM input, live policy and caller context.
// [OUTPUT] Provider-specific HTTP requests and decoded batch transcripts.
// [POS] Batch cloud speech adapter and shared probe primitives.
package openaispeech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"syscall"
	"unicode/utf8"

	"mimac.local/mimac/internal/privacy"
)

const maxResponseBytes = 1 << 20

type Client struct {
	config Config
	// Set Policy before first use. Its callback must support concurrent reads.
	Policy     func() privacy.EgressPolicy
	asr, probe *privacy.GuardedTransport
}

func NewClient(config Config) (*Client, error) {
	if config.IsQwenStream() {
		return nil, ErrInvalidConfig
	}
	config, err := config.Normalize()
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{}
	if strings.HasPrefix(config.BaseURL, "http:") {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil || !isLoopback(host) {
				return ErrInvalidConfig
			}
			return nil
		}
	}
	c := &Client{config: config}
	base := &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true}
	guard := func(purpose privacy.EgressPurpose, phase privacy.EgressPhase) *privacy.GuardedTransport {
		return &privacy.GuardedTransport{
			Base: base, Policy: func() privacy.EgressPolicy { return privacy.CurrentPolicy(c.Policy) },
			Purpose: purpose, Phase: phase, AllowLoopbackHTTP: dialer.Control != nil,
		}
	}
	c.asr = guard(privacy.PurposeCloudASR, privacy.PhasePostStop)
	c.probe = guard(privacy.PurposeCatalogProbe, privacy.PhaseUserInitiated)
	return c, nil
}

func (c *Client) Blocked() uint64 { return c.asr.Blocked() + c.probe.Blocked() }
func (c *Client) Forwarded() uint64 {
	return c.asr.Forwarded() + c.probe.Forwarded()
}

func (c *Client) NewSink() *Sink {
	return &Sink{transcribe: c.transcribe, maxAudioBytes: c.config.MaxAudioBytes}
}

func (c *Client) transcribe(ctx context.Context, pcm []byte) (string, error) {
	text, _, err := c.transcribeWithStatus(ctx, pcm, nil)
	return text, err
}

func (c *Client) transcribeWithStatus(ctx context.Context, pcm []byte, hints *transcriptionHints) (string, int, error) {
	return c.send(ctx, pcm, hints, c.asr)
}

func (c *Client) send(ctx context.Context, pcm []byte, hints *transcriptionHints, guard *privacy.GuardedTransport) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()
	request, err := c.request(ctx, pcm, hints)
	if err != nil {
		return "", 0, err
	}
	// A single RoundTrip cannot follow a redirect with credentials or PCM.
	response, err := guard.Send(request, hints != nil)
	if denied := privacy.Denial(err); denied != nil {
		return "", 0, denied
	}
	if err != nil {
		return "", 0, transportError(ctx)
	}
	defer response.Body.Close()
	status := response.StatusCode
	switch {
	case status == http.StatusUnauthorized ||
		(status == http.StatusForbidden && (c.config.Protocol == ProtocolElevenLabs ||
			c.config.Protocol == ProtocolQwen || c.config.Protocol == ProtocolFunASR)):
		return "", status, ErrUnauthorized
	case status == http.StatusTooManyRequests:
		return "", status, ErrRateLimited
	case status >= 500:
		return "", status, ErrServer
	case status < 200 || status >= 300:
		return "", status, ErrRequest
	}

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return "", status, transportError(ctx)
	}
	var text string
	switch c.config.Protocol {
	case ProtocolDeepgram:
		text, err = parseDeepgramTranscript(raw)
	case ProtocolElevenLabs:
		text, err = parseTranscript("application/json", raw)
	case ProtocolQwen:
		text, err = parseQwenTranscript(raw)
	case ProtocolFunASR:
		text, err = parseFunASRTranscript(raw)
	default:
		text, err = parseTranscript(response.Header.Get("Content-Type"), raw)
	}
	// Some compatible gateways reflect request data in their responses.
	if c.config.APIKey != "" && strings.Contains(text, c.config.APIKey) {
		return "", status, ErrResponse
	}
	return text, status, err
}

func (c *Client) request(ctx context.Context, pcm []byte, hints *transcriptionHints) (*http.Request, error) {
	if c.config.Protocol == ProtocolDeepgram {
		return c.deepgramRequest(ctx, pcm)
	}
	if c.config.Protocol == ProtocolQwen || c.config.Protocol == ProtocolFunASR {
		return c.dashScopeRequest(ctx, pcm)
	}
	path := "/audio/transcriptions"
	languageField := "language"
	if c.config.OpenAILanguageHints && c.config.Model == DefaultModel {
		languageField = "languages[]"
	}
	prompt := c.config.Prompt
	if hints != nil {
		prompt = hints.prompt
	}
	fields := []multipartField{{"model", c.config.Model}, {languageField, c.config.Language}, {"prompt", prompt}}
	if hints != nil {
		for _, word := range hints.keywords {
			fields = append(fields, multipartField{"keywords[]", word})
		}
	}
	if c.config.Protocol == ProtocolElevenLabs {
		path = "/speech-to-text"
		fields = []multipartField{{"model_id", c.config.Model}, {"language_code", c.config.Language},
			{"tag_audio_events", "false"}, {"timestamps_granularity", "none"}}
	}
	request, err := c.multipartRequest(ctx, path, fields, pcm)
	if err != nil {
		return nil, err
	}
	if c.config.APIKey != "" {
		if c.config.Protocol == ProtocolElevenLabs {
			request.Header.Set("xi-api-key", c.config.APIKey)
		} else {
			request.Header.Set("Authorization", "Bearer "+c.config.APIKey)
		}
	}
	return request, nil
}

type multipartField struct{ name, value string }

func (c *Client) multipartRequest(ctx context.Context, path string, fields []multipartField, pcm []byte) (*http.Request, error) {
	var framing bytes.Buffer
	writer := multipart.NewWriter(&framing)
	for _, field := range fields {
		if field.value != "" {
			if err := writer.WriteField(field.name, field.value); err != nil {
				return nil, ErrRequest
			}
		}
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="audio.wav"`)
	header.Set("Content-Type", "audio/wav")
	if _, err := writer.CreatePart(header); err != nil {
		return nil, ErrRequest
	}
	fileStart := framing.Len()
	if err := writer.Close(); err != nil {
		return nil, ErrRequest
	}
	parts := framing.Bytes()
	wav := wavHeader(len(pcm))
	body := io.MultiReader(bytes.NewReader(parts[:fileStart]), bytes.NewReader(wav[:]),
		bytes.NewReader(pcm), bytes.NewReader(parts[fileStart:]))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.BaseURL+path, body)
	if err != nil {
		return nil, ErrInvalidConfig
	}
	request.ContentLength = int64(len(parts) + len(wav) + len(pcm))
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request, nil
}

func transportError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	if ctx.Err() != nil {
		return errors.Join(ErrNetwork, ctx.Err())
	}
	return ErrNetwork
}

func parseTranscript(contentType string, raw []byte) (string, error) {
	if len(raw) > maxResponseBytes || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return "", ErrResponse
	}
	raw = bytes.TrimSpace(raw)
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") || bytes.HasPrefix(raw, []byte("{")) {
		var result struct {
			Text *string `json:"text"`
		}
		if json.Unmarshal(raw, &result) != nil || result.Text == nil || strings.ContainsRune(*result.Text, 0) {
			return "", ErrResponse
		}
		return strings.TrimSpace(*result.Text), nil
	}
	if mediaType != "" && mediaType != "text/plain" {
		return "", ErrResponse
	}
	return string(raw), nil
}
