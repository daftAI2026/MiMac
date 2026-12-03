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
)

const maxResponseBytes = 1 << 20

type Client struct {
	config Config
	http   *http.Client
}

func NewClient(config Config) (*Client, error) {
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
	return &Client{config: config, http: &http.Client{
		Transport: &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (c *Client) NewSink() *Sink { return &Sink{client: c} }

func (c *Client) transcribe(ctx context.Context, pcm []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()
	request, err := c.request(ctx, pcm)
	if err != nil {
		return "", err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return "", transportError(ctx)
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case status == http.StatusUnauthorized:
		return "", ErrUnauthorized
	case status == http.StatusTooManyRequests:
		return "", ErrRateLimited
	case status >= 500:
		return "", ErrServer
	case status < 200 || status >= 300:
		return "", ErrRequest
	}

	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return "", transportError(ctx)
	}
	var text string
	if c.config.Protocol == ProtocolDeepgram {
		text, err = parseDeepgramTranscript(raw)
	} else {
		text, err = parseTranscript(response.Header.Get("Content-Type"), raw)
	}
	// Some compatible gateways reflect request data in their responses.
	if c.config.APIKey != "" && strings.Contains(text, c.config.APIKey) {
		return "", ErrResponse
	}
	return text, err
}

func (c *Client) request(ctx context.Context, pcm []byte) (*http.Request, error) {
	if c.config.Protocol == ProtocolDeepgram {
		return c.deepgramRequest(ctx, pcm)
	}
	var framing bytes.Buffer
	writer := multipart.NewWriter(&framing)
	for _, field := range []struct{ name, value string }{
		{"model", c.config.Model}, {"language", c.config.Language}, {"prompt", c.config.Prompt},
	} {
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
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.BaseURL+"/audio/transcriptions", body)
	if err != nil {
		return nil, ErrInvalidConfig
	}
	request.ContentLength = int64(len(parts) + len(wav) + len(pcm))
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if c.config.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}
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
