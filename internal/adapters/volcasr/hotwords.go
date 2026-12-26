package volcasr

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxHotwords      = 8
	maxContextTokens = 100
)

// Only normalized streaming 2.0 configurations support inline hotwords.
func (c Config) supportsHotwords() bool {
	return c.Endpoint == DefaultEndpoint &&
		(c.ResourceID == DefaultResourceID || c.ResourceID == "volc.seedasr.sauc.concurrent")
}

type hotword struct {
	Word string `json:"word"`
}

type corpus struct {
	Context string `json:"context"`
}

func sessionStartFrame(words []string) []byte {
	if len(words) == 0 {
		return startFrame()
	}
	var inner struct {
		Hotwords []hotword `json:"hotwords"`
	}
	var encoded []byte
	for _, word := range words {
		if !utf8.ValidString(word) || strings.TrimSpace(word) == "" ||
			strings.IndexFunc(word, invalidHotwordRune) >= 0 ||
			slices.Contains(inner.Hotwords, hotword{word}) {
			continue
		}
		// Conservatively charge one estimated token per UTF-8 byte of
		// the complete inner JSON, including escaping and separators.
		if len(word) > maxContextTokens {
			break
		}
		inner.Hotwords = append(inner.Hotwords, hotword{word})
		next, err := json.Marshal(inner)
		if err != nil || len(next) > maxContextTokens {
			break
		}
		encoded = next
		if len(inner.Hotwords) == maxHotwords {
			break
		}
	}
	if len(encoded) == 0 {
		return startFrame()
	}

	// Derive the envelope from the immutable, credential-free default.
	var body struct {
		User    json.RawMessage `json:"user"`
		Audio   json.RawMessage `json:"audio"`
		Request struct {
			Model  string  `json:"model_name"`
			Result string  `json:"result_type"`
			DDC    bool    `json:"enable_ddc"`
			Corpus *corpus `json:"corpus,omitempty"`
		} `json:"request"`
	}
	if json.Unmarshal([]byte(startRequest), &body) != nil {
		return startFrame()
	}
	body.Request.Corpus = &corpus{Context: string(encoded)}
	payload, err := json.Marshal(body)
	if err != nil {
		return startFrame()
	}
	return encodeRequest(fullClient, 1, payload)
}

func invalidHotwordRune(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}
