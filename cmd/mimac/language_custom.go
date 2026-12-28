// [INPUT] An explicit connection type and user-edited, non-secret metadata.
// [OUTPUT] A validated endpoint, model and credential identity for one connection.
// [POS] Language plugin configuration. Audio routes never enter this catalog.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"mimac.local/mimac/internal/textpolish"
)

type languageConnection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Preset   string `json:"preset,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	BaseURL  string `json:"base_url,omitempty"`
}

var languageIDPattern = regexp.MustCompile(`^connection-[A-Z2-7]{26}$`)

var languageTemplates = [...]languageProvider{
	{id: "add-magpie", name: "Magpie", artwork: "magpie.svg", connection: languageConnection{Protocol: "magpie", BaseURL: "http://127.0.0.1:3425/v1"}},
	{id: "add-ollama", name: "Ollama", artwork: "ollama.svg", connection: languageConnection{Protocol: "ollama", BaseURL: "http://127.0.0.1:11434/v1"}},
	{id: "add-lmStudio", name: "LM Studio", artwork: "lmstudio.svg", connection: languageConnection{Protocol: "lmStudio", BaseURL: "http://127.0.0.1:1234/v1"}},
	{id: "add-custom", name: "自定义", connection: languageConnection{Protocol: "responses"}},
}

func languageTemplate(id string) languageProvider {
	for _, p := range languageTemplates {
		if p.id == id {
			return p
		}
	}
	if id, ok := strings.CutPrefix(id, "add-"); ok {
		p := languageProviderFor(id)
		if p.id != "" {
			p.id = "add-" + id
			p.connection.Preset = id
			return p
		}
	}
	return languageProvider{}
}

func (cfg languageSelection) provider(id string) languageProvider {
	if p := languageProviderFor(id); p.id != "" {
		return p
	}
	for _, c := range cfg.Connections {
		if c.ID == id {
			return c.provider()
		}
	}
	return languageProvider{}
}
func (d *languagePanel) beginDraft(p languageProvider) {
	d.connection = p.connection
	if strings.HasPrefix(p.id, "add-") {
		d.connection.ID = "connection-" + rand.Text()
		if p.id != "add-custom" {
			d.connection.Name = p.name
		}
	}
}
func (d *languagePanel) resolved() languageProvider {
	if d.connection.ID != "" {
		return d.connection.provider()
	}
	return d.editing
}
func (c languageConnection) provider() languageProvider {
	if !languageIDPattern.MatchString(c.ID) || c.Name == "" || strings.TrimSpace(c.Name) != c.Name || utf8.RuneCountInString(c.Name) > 80 || strings.IndexFunc(c.Name, unicode.IsControl) >= 0 {
		return languageProvider{}
	}
	if c.Preset != "" {
		p := languageProviderFor(c.Preset)
		if p.id == "" || c.Protocol != "" || c.BaseURL != "" {
			return languageProvider{}
		}
		p.id, p.name, p.connection = c.ID, c.Name, c
		return p
	}
	suffix := "/chat/completions"
	if c.Protocol == "responses" {
		suffix = "/responses"
	}
	base := strings.TrimRight(c.BaseURL, "/")
	if strings.TrimSpace(base) != base || len(base) > 2048 || strings.HasSuffix(base, "/responses") || strings.HasSuffix(base, "/chat/completions") {
		return languageProvider{}
	}
	endpoint := base + suffix
	if textpolish.ValidateCustomEndpoint(endpoint, c.Protocol) != nil {
		return languageProvider{}
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return languageProvider{}
	}
	p := languageProvider{id: c.ID, name: c.Name, host: u.Host, path: u.Path, connection: c}
	if p.local() {
		p.artwork = languageTemplate("add-" + c.Protocol).artwork
	}
	if p.endpoint() != endpoint {
		return languageProvider{}
	}
	return p
}
func (p languageProvider) registered() bool {
	if p.id == "" {
		return false
	}
	if p.connection.ID != "" {
		return p == p.connection.provider()
	}
	return p == languageProviderFor(p.id)
}
func (p languageProvider) local() bool {
	switch p.connection.Protocol {
	case "ollama", "lmStudio", "magpie":
		return true
	}
	return false
}
func (p languageProvider) allowsKey() bool { return !p.local() || p.connection.Protocol == "lmStudio" }
func (p languageProvider) account() string {
	if p.connection.ID == "" {
		return p.host
	}
	// A change to stored route metadata cannot redirect an existing credential.
	return fmt.Sprintf("%s.%x", p.id, sha256.Sum256([]byte(p.connection.Protocol+"\n"+p.endpoint())))
}
func (p languageProvider) endpoint() string {
	scheme := "https://"
	if p.local() {
		scheme = "http://"
	}
	return scheme + p.host + p.path
}
func (p languageProvider) target() string {
	if p.connection.Protocol != "" {
		return p.host + p.path
	}
	return p.host
}
func (p languageProvider) acceptsModel(model string) bool {
	if !textpolish.ValidModelID(model) {
		return false
	}
	lower := strings.ToLower(model)
	return p.connection.Protocol != "ollama" || !(strings.HasSuffix(lower, ":cloud") || strings.HasSuffix(lower, "-cloud"))
}
