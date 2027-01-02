// [INPUT] Frozen hints, destination and caller budgets.
// [OUTPUT] Whole-word local prompts, corpus context and HTTP field alternatives.
// [POS] Pure per-request compilation, no route or network state.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package vocabulary

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const DoubaoProvider = "doubao"

// Views already have unique terms in stable priority order. Filter before
// charging any budget. The first non-fitting word ends the selected prefix.
func hints(v *PressView, dest string, limit int, accept func(string) bool) {
	if v == nil || limit <= 0 {
		return
	}
	for _, e := range v.entries {
		if !e.Hint || dest != "" && !slices.Contains(e.Cloud, dest) {
			continue
		}
		if !accept(e.Term) {
			return
		}
		limit--
		if limit == 0 {
			return
		}
	}
}

// CompileLocalPrompt counts LF separators against both budgets. The caller
// normally selects eight terms. Sixteen is available for controlled experiments.
func CompileLocalPrompt(v *PressView, maxTerms, maxRunes int) string {
	if v == nil || maxTerms <= 0 || maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	hints(v, "", min(maxTerms, 16), func(word string) bool {
		sep := 0
		if b.Len() != 0 {
			sep = 1
		}
		n := utf8.RuneCountInString(word) + sep
		if n > maxRunes || b.Len()+len(word)+sep > 128 {
			return false
		}
		if sep != 0 {
			b.WriteByte('\n')
		}
		b.WriteString(word)
		maxRunes -= n
		return true
	})
	return b.String()
}

// CompileLocalContext prepares whole terms for dictionary-aware models.
// The worker can take a shorter prefix. Preserve scope and priority order.
func CompileLocalContext(v *PressView, maxTerms, maxChars int) string {
	if v == nil || maxTerms <= 0 || maxChars <= 0 {
		return ""
	}
	var b strings.Builder
	seen := make(map[string]bool)
	for _, e := range v.entries {
		if !e.Hint {
			continue
		}
		term := strings.Join(strings.Fields(e.Term), " ")
		key := strings.ToLower(term)
		if term == "" || seen[key] || strings.Contains(term, "<|") {
			continue
		}
		n := utf8.RuneCountInString(term)
		if b.Len() > 0 {
			n++
		}
		if n > maxChars {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(term)
		seen[key] = true
		maxChars -= n
		maxTerms--
		if maxTerms == 0 || maxChars == 0 {
			break
		}
	}
	return b.String()
}

// CompileDoubaoCorpusContext returns the inner JSON as a string. Assign it
// directly to corpus.context and marshal the outer request once. Charge one
// estimated token per encoded UTF-8 byte, including all JSON syntax and escapes.
func CompileDoubaoCorpusContext(v *PressView, maxTokens int) string {
	if v == nil || maxTokens <= 0 {
		return ""
	}
	type hotword struct {
		Word string `json:"word"`
	}
	var corpus struct {
		Hotwords []hotword `json:"hotwords"`
	}
	var result string
	hints(v, DoubaoProvider, 8, func(word string) bool {
		corpus.Hotwords = append(corpus.Hotwords, hotword{word})
		data, err := json.Marshal(corpus)
		if err != nil || len(data) > min(100, maxTokens) {
			return false
		}
		result = string(data)
		return true
	})
	return result
}

// CompileOpenAIKeywords returns mutually exclusive encodings for an empty
// base prompt. Use the repeated keyword values OR the joined prompt.
func CompileOpenAIKeywords(v *PressView, providerKey string, maxBytes int) (keywords []string, prompt string) {
	if v == nil || providerKey == "" || maxBytes <= 0 {
		return nil, ""
	}
	budget := min(maxBytes, 4096)
	hints(v, providerKey, 8, func(word string) bool {
		if len(keywords) > 0 {
			budget -= len("、")
		}
		budget -= len(word)
		if budget < 0 {
			return false
		}
		keywords = append(keywords, word)
		return true
	})
	return keywords, strings.Join(keywords, "、")
}

// CompileOpenAIFields preserves a valid base prompt byte-for-byte. Select
// repeated keywords for a compatible endpoint, or merge into prompt only.
// Invalid base input suppresses both fields.
func CompileOpenAIFields(v *PressView, providerKey, base string, maxBytes int, asKeywords bool) (keywords []string, prompt string) {
	if len(base) > min(maxBytes, 4096) || !utf8.ValidString(base) || strings.IndexFunc(base, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	}) >= 0 {
		return nil, ""
	}
	if v == nil || providerKey == "" {
		return nil, base
	}
	budget := min(maxBytes, 4096) - len(base)
	if asKeywords {
		hints(v, providerKey, 8, func(word string) bool {
			budget -= len(word)
			if budget < 0 {
				return false
			}
			keywords = append(keywords, word)
			return true
		})
		return keywords, base
	}
	if base != "" {
		budget--
	}
	_, extra := CompileOpenAIKeywords(v, providerKey, budget)
	if extra == "" {
		return nil, base
	}
	if base == "" {
		return nil, extra
	}
	return nil, base + " " + extra
}
