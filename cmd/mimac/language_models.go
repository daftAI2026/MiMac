// [INPUT] Fixed text service identities and non-secret model selections.
// [OUTPUT] One active text route, independent of audio routes and credentials.
// [POS] Language plugin catalog. A configuration cannot override destinations.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"slices"

	"mimac.local/mimac/internal/voicetools"
)

type languageProvider struct {
	id, name, host, path, artwork, keys string
	models                              [2]string
}

const (
	deepSeekHost        = "api.deepseek.com"
	deepSeekFlash       = "deepseek-flash"
	deepSeekPro         = "deepseek-v4-pro"
	languageModalPrefix = "text-polish/"
)

var languageProviders = [...]languageProvider{
	{"deepseek", "DeepSeek", deepSeekHost, "/chat/completions", "deepseek.svg", "https://platform.deepseek.com/api_keys", [2]string{deepSeekFlash, deepSeekPro}},
	{"openai", "OpenAI", "api.openai.com", "/v1/responses", "openai.svg", "https://platform.openai.com/api-keys", [2]string{"gpt-5.4-mini", "gpt-5.4-2026-03-05"}},
	{"anthropic", "Anthropic", "api.anthropic.com", "/v1/messages", "anthropic.svg", "https://platform.claude.com/settings/keys", [2]string{"claude-haiku-5-5", "claude-sonnet-5-5"}},
	{"gemini", "Google Gemini", "generativelanguage.googleapis.com", "/v1beta/openai/chat/completions", "gemini.svg", "https://aistudio.google.com/apikey", [2]string{"gemini-4-hydrogen", "gemini-3.8-flash"}},
	{"openrouter", "OpenRouter", "openrouter.ai", "/api/v1/chat/completions", "openrouter.svg", "https://openrouter.ai/settings/keys", [2]string{"google/gemini-3.8-flash", "openai/gpt-5.4-mini"}},
}

func languageProviderFor(id string) languageProvider {
	for _, p := range languageProviders {
		if p.id == id {
			return p
		}
	}
	return languageProvider{}
}

func (p languageProvider) modal() string { return languageModalPrefix + p.id }
func (p languageProvider) accepts(model string) bool {
	return p.id != "" && p == languageProviderFor(p.id) && slices.Contains(p.models[:], model)
}
func (p languageProvider) label(model string) string {
	switch model {
	case "gpt-5.4-2026-03-05":
		return "GPT-5.4"
	case deepSeekFlash:
		return "DeepSeek-V4.1-Flash"
	case deepSeekPro:
		return "DeepSeek-V4-Pro"
	}
	return model
}

// The launch-time snapshot contains no credentials. Removing the selected
// provider leaves the route off, even when other providers have saved keys.
type languageSelection struct {
	Active string            `json:"active"`
	Models map[string]string `json:"models"`
}

func (cfg languageSelection) valid() bool {
	if cfg.Active != "" && cfg.Models[cfg.Active] == "" {
		return false
	}
	for id, model := range cfg.Models {
		if !languageProviderFor(id).accepts(model) {
			return false
		}
	}
	return true
}
func (cfg languageSelection) edit(p languageProvider, model string, remove, selectOnly bool) (languageSelection, error) {
	if !cfg.valid() || !p.accepts(model) || selectOnly && (remove || cfg.Models[p.id] != model) {
		return cfg, errPolishCredential
	}
	next := languageSelection{Active: cfg.Active, Models: maps.Clone(cfg.Models)}
	if next.Models == nil {
		next.Models = make(map[string]string)
	}
	if remove {
		delete(next.Models, p.id)
		if next.Active == p.id {
			next.Active = ""
		}
	} else {
		if selectOnly || len(next.Models) == 0 {
			next.Active = p.id
		}
		next.Models[p.id] = model
	}
	return next, nil
}
func readLanguageSelection(path string) (languageSelection, error) {
	data, err := voicetools.ReadRegularFile(context.Background(), path, 4096)
	if errors.Is(err, voicetools.ErrFileMissing) {
		return languageSelection{}, nil
	}
	var cfg languageSelection
	if err == nil && json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) == nil && cfg.valid() {
		return cfg, nil
	}
	// Older Dev builds only saved a single DeepSeek model. Never guess the
	// provider of an unknown model, or rewrite a profile simply by opening it.
	var legacy struct {
		Model string `json:"model"`
	}
	if err == nil && json.Unmarshal(data, &legacy, json.RejectUnknownMembers(true)) == nil {
		if legacy.Model == "" {
			return languageSelection{}, nil
		}
		return languageSelection{}.edit(languageProviderFor("deepseek"), legacy.Model, false, false)
	}
	return languageSelection{}, errPolishCredential
}
