package openaispeech

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxHotwords = 8

// HotwordOptions contains only priority-ordered terms approved for one live
// transcription. Leave both prompt fields empty for the built-in keyword
// preset. For a verified prompt-only service, specify its exact normalized
// base URL (including path) and model. Never infer support from a model alone.
type HotwordOptions struct {
	Words         []string `json:"-"`
	PromptBaseURL string   `json:"-"`
	PromptModel   string   `json:"-"`
}

// NewSinkWithHotwords freezes this press's fields without changing the client.
// The caller owns destination approval and voice eligibility. An unsupported
// target or an empty selection follows NewSink exactly.
func (c *Client) NewSinkWithHotwords(opts HotwordOptions) *Sink {
	hints := c.config.hotwordFields(opts)
	if hints == nil {
		return c.NewSink()
	}
	return &Sink{maxAudioBytes: c.config.MaxAudioBytes, transcribe: func(ctx context.Context, pcm []byte) (string, error) {
		// An all-zero recording cannot provide evidence for a hinted result.
		for _, b := range pcm {
			if b != 0 {
				text, _, err := c.transcribeWithStatus(ctx, pcm, hints)
				return text, err
			}
		}
		return "", ctx.Err()
	}}
}

type transcriptionHints struct {
	prompt   string
	keywords []string
}

func (c Config) hotwordFields(opts HotwordOptions) *transcriptionHints {
	if len(opts.Words) == 0 || c.Protocol != "" {
		return nil
	}
	keywords := opts.PromptBaseURL == "" && opts.PromptModel == ""
	if keywords {
		if c.BaseURL != DefaultBaseURL || c.Model != DefaultModel {
			return nil
		}
	} else {
		if c.BaseURL != opts.PromptBaseURL || c.Model != opts.PromptModel {
			return nil
		}
		u, err := url.Parse(c.BaseURL)
		if err != nil || u.Scheme != "https" || isLoopback(u.Hostname()) {
			return nil
		}
	}

	used := len(c.Prompt)
	var selected []string
	for _, word := range opts.Words {
		if !utf8.ValidString(word) || strings.TrimSpace(word) == "" ||
			strings.IndexFunc(word, invalidHotwordRune) >= 0 ||
			slices.Contains(selected, word) {
			continue
		}
		if !keywords {
			if len(selected) > 0 {
				used += len("、")
			} else if c.Prompt != "" {
				used++
			}
		}
		if len(word) > maxPromptBytes-used {
			break
		}
		used += len(word)
		selected = append(selected, word)
		if len(selected) == maxHotwords {
			break
		}
	}
	if len(selected) == 0 {
		return nil
	}
	if keywords {
		return &transcriptionHints{prompt: c.Prompt, keywords: selected}
	}
	prompt := strings.Join(selected, "、")
	if c.Prompt != "" {
		prompt = c.Prompt + " " + prompt
	}
	return &transcriptionHints{prompt: prompt}
}

func invalidHotwordRune(r rune) bool {
	return r == '<' || r == '>' || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}
