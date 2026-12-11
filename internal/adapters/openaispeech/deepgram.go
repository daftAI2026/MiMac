package openaispeech

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Deepgram's prerecorded endpoint accepts the same WAV but uses its own
// authentication scheme, query parameters and response envelope.
func (c *Client) deepgramRequest(ctx context.Context, pcm []byte) (*http.Request, error) {
	if c.config.APIKey == "" {
		return nil, ErrUnauthorized
	}
	query := url.Values{"model": {c.config.Model}, "smart_format": {"true"}}
	language := c.config.Language
	if language == "" && c.config.Model == DeepgramDefaultModel {
		language = "multi"
	}
	if language != "" {
		query.Set("language", language)
	} else {
		query.Set("detect_language", "true")
	}
	wav := wavHeader(len(pcm))
	body := io.MultiReader(bytes.NewReader(wav[:]), bytes.NewReader(pcm))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.BaseURL+"/listen?"+query.Encode(), body)
	if err != nil {
		return nil, ErrInvalidConfig
	}
	request.ContentLength = int64(len(wav) + len(pcm))
	request.Header.Set("Content-Type", "audio/wav")
	request.Header.Set("Authorization", "Token "+c.config.APIKey)
	return request, nil
}

func parseDeepgramTranscript(raw []byte) (string, error) {
	if len(raw) > maxResponseBytes || !utf8.Valid(raw) {
		return "", ErrResponse
	}
	var result struct {
		Results struct {
			Channels []struct {
				Alternatives []struct {
					Transcript *string `json:"transcript"`
				} `json:"alternatives"`
			} `json:"channels"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &result) != nil || len(result.Results.Channels) != 1 {
		return "", ErrResponse
	}
	alternatives := result.Results.Channels[0].Alternatives
	if len(alternatives) == 0 || alternatives[0].Transcript == nil ||
		strings.ContainsRune(*alternatives[0].Transcript, 0) {
		return "", ErrResponse
	}
	return *alternatives[0].Transcript, nil
}
