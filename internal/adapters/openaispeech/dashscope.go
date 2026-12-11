package openaispeech

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"
)

// DashScope limits inline audio to 10 MB after base64 encoding.
const qwenMaxPCMBytes = (10_000_000-len("data:audio/wav;base64,"))/4*3 - 44

func (c *Client) dashScopeRequest(ctx context.Context, pcm []byte) (*http.Request, error) {
	wav := wavHeader(len(pcm))
	audio := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(append(wav[:], pcm...))
	messages := []any{map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type": "input_audio", "input_audio": map[string]string{"data": audio},
		}},
	}}
	body := map[string]any{"model": c.config.Model}
	path := "/chat/completions"
	if c.config.Protocol == ProtocolFunASR {
		path = "/services/aigc/multimodal-generation/generation"
		parameters := map[string]any{"format": "wav", "sample_rate": "16000"}
		if c.config.Language != "" {
			parameters["language_hints"] = []string{c.config.Language}
		}
		body["input"], body["parameters"] = map[string]any{"messages": messages}, parameters
	} else {
		options := map[string]any{"enable_itn": c.config.Language == "zh" || c.config.Language == "en"}
		if c.config.Language != "" {
			options["language"] = c.config.Language
		}
		body["messages"], body["stream"], body["asr_options"] = messages, false, options
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, ErrRequest
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, ErrInvalidConfig
	}
	request.Header.Set("Content-Type", "application/json")
	if c.config.Protocol == ProtocolFunASR {
		request.Header.Set("X-DashScope-SSE", "disable")
	}
	if c.config.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}
	return request, nil
}

func parseFunASRTranscript(raw []byte) (string, error) {
	var result struct {
		Code   string `json:"code"`
		Output struct {
			Text     *string `json:"text"`
			Sentence *struct {
				End bool `json:"sentence_end"`
			} `json:"sentence"`
		} `json:"output"`
	}
	if len(raw) > maxResponseBytes || !utf8.Valid(raw) || json.Unmarshal(raw, &result) != nil || result.Code != "" ||
		result.Output.Text == nil || strings.ContainsRune(*result.Output.Text, 0) {
		return "", ErrResponse
	}
	if result.Output.Sentence != nil && !result.Output.Sentence.End {
		return "", ErrResponse
	}
	return strings.TrimSpace(*result.Output.Text), nil
}

func parseQwenTranscript(raw []byte) (string, error) {
	var result struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if len(raw) > maxResponseBytes || !utf8.Valid(raw) || json.Unmarshal(raw, &result) != nil || len(result.Choices) != 1 {
		return "", ErrResponse
	}
	choice := result.Choices[0]
	if choice.FinishReason != "stop" || choice.Message.Content == nil || strings.ContainsRune(*choice.Message.Content, 0) {
		return "", ErrResponse
	}
	return strings.TrimSpace(*choice.Message.Content), nil
}
