// [INPUT] Text connection identities and non-secret model selections.
// [OUTPUT] One active text route, independent of audio routes and credentials.
// [POS] Language plugin catalog. Each saved key is bound to one destination.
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
	connection                          languageConnection
}

const (
	languageProfileLimit = 64 << 10
	deepSeekHost         = "api.deepseek.com"
	deepSeekFlash        = "deepseek-flash"
	deepSeekPro          = "deepseek-v4-pro"
	languageModalPrefix  = "text-polish/"
)

var languageProviders = [...]languageProvider{
	{"deepseek", "DeepSeek", deepSeekHost, "/chat/completions", "deepseek.svg", "https://platform.deepseek.com/api_keys", [2]string{deepSeekFlash, deepSeekPro}, languageConnection{}},
	{"openai", "OpenAI", "api.openai.com", "/v1/responses", "openai.svg", "https://platform.openai.com/api-keys", [2]string{"gpt-5.4-mini", "gpt-5.4-2026-03-05"}, languageConnection{}},
	{"anthropic", "Anthropic", "api.anthropic.com", "/v1/messages", "anthropic.svg", "https://platform.claude.com/settings/keys", [2]string{"claude-haiku-5-5", "claude-sonnet-5-5"}, languageConnection{}},
	{"gemini", "Google Gemini", "generativelanguage.googleapis.com", "/v1beta/openai/chat/completions", "gemini.svg", "https://aistudio.google.com/apikey", [2]string{"gemini-4-hydrogen", "gemini-3.8-flash"}, languageConnection{}},
	{"openrouter", "OpenRouter", "openrouter.ai", "/api/v1/chat/completions", "openrouter.svg", "https://openrouter.ai/settings/keys", [2]string{"google/gemini-3.8-flash", "openai/gpt-5.4-mini"}, languageConnection{}},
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
	if !p.registered() || !p.acceptsModel(model) {
		return false
	}
	// An ID owned by another built-in preset is never inferred on restore.
	if p.connection.Protocol == "" && p.host != "openrouter.ai" {
		for _, other := range languageProviders {
			if p.host != other.host && slices.Contains(other.models[:], model) {
				return false
			}
		}
	}
	return true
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
	// SpeechProvider is the saved connection for dictation. Active is for manual polish.
	SpeechProvider string               `json:"speech_provider,omitempty"`
	SpeechApproval string               `json:"speech_approval,omitempty"`
	Connections    []languageConnection `json:"connections,omitempty"`
	Active         string               `json:"active"`
	Models         map[string]string    `json:"models"`
}

func (cfg languageSelection) valid() bool {
	if cfg.SpeechProvider != "" && cfg.Models[cfg.SpeechProvider] == "" {
		return false
	}
	if cfg.SpeechApproval != "" && (cfg.SpeechProvider == "" || !languageIDPattern.MatchString("connection-"+cfg.SpeechApproval)) {
		return false
	}
	if cfg.Active != "" && cfg.Models[cfg.Active] == "" {
		return false
	}
	seen := map[string]bool{}
	for _, c := range cfg.Connections {
		if seen[c.ID] || c.provider().id == "" || cfg.Models[c.ID] == "" {
			return false
		}
		seen[c.ID] = true
	}
	for id, model := range cfg.Models {
		if !cfg.provider(id).accepts(model) {
			return false
		}
	}
	return true
}
func (cfg languageSelection) edit(p languageProvider, model string, remove, selectOnly bool) (languageSelection, error) {
	if !cfg.valid() || !p.accepts(model) || selectOnly && (remove || cfg.Models[p.id] != model) {
		return cfg, errPolishCredential
	}
	if old := cfg.provider(p.id); old.id != "" && (old.account() != p.account() || (selectOnly || remove) && old != p) {
		return cfg, errPolishCredential
	}
	next := cfg
	next.Models = maps.Clone(cfg.Models)
	next.Connections = slices.Clone(cfg.Connections)
	if p.connection.ID != "" {
		index := slices.IndexFunc(next.Connections, func(c languageConnection) bool { return c.ID == p.id })
		switch {
		case index < 0 && remove:
			return cfg, errPolishCredential
		case index < 0:
			next.Connections = append(next.Connections, p.connection)
		case remove:
			next.Connections = slices.Delete(next.Connections, index, index+1)
		default:
			next.Connections[index] = p.connection
		}
	}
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
	// Only edits to the speech connection invalidate its grant. Selecting
	// a manual provider does not change a dictation (including an in-flight one).
	if !selectOnly && p.id == cfg.SpeechProvider {
		next.SpeechApproval = ""
		if remove {
			next.SpeechProvider = ""
		}
	}
	return next, nil
}
func readLanguageSelection(path string) (languageSelection, error) {
	data, err := voicetools.ReadRegularFile(context.Background(), path, languageProfileLimit)
	if errors.Is(err, voicetools.ErrFileMissing) {
		return languageSelection{}, nil
	}
	var cfg languageSelection
	if err == nil && json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) == nil {
		// Before separate selection, only explicit grants were tied to Active.
		if cfg.SpeechApproval != "" && cfg.SpeechProvider == "" {
			cfg.SpeechProvider = cfg.Active
		}
		if cfg.valid() {
			return cfg, nil
		}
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
		if !slices.Contains(languageProviders[0].models[:], legacy.Model) {
			return languageSelection{}, errPolishCredential
		}
		return languageSelection{}.edit(languageProviderFor("deepseek"), legacy.Model, false, false)
	}
	return languageSelection{}, errPolishCredential
}
