// [INPUT] Selected cloud resource or batch model, or a built-in local model.
// [OUTPUT] Model names for cards, mapping buttons, menus, history and completion.
// [POS] Presentation only. Selection IDs and request parameters remain unchanged.
package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type speechModelLabels struct {
	full, compact, sourced, summary string
}

func (sel cloudSpeechSelection) modelLabels() speechModelLabels {
	p := sel.provider
	switch p {
	case speechProvider{}:
		return speechModelLabels{}
	case seedProvider:
		return seedResourceByID(sel.seed.ResourceID).modelLabels()
	case customProvider:
		if id := sel.batch.Model; id != sel.batch.APIKey && safeCustomSpeechModelID(id) {
			return customSpeechLabels("自定义", id)
		}
		const hidden = "自定义模型"
		return speechModelLabels{full: hidden, compact: hidden, sourced: hidden, summary: hidden}
	}
	vendor := p.vendorLabel()
	for _, option := range p.models() {
		if option.id != sel.batch.Model {
			continue
		}
		full := strings.TrimSuffix(option.label, "（旧版）")
		compact := option.compactLabel
		if compact == "" {
			compact = full
		}
		labels := speechModelLabels{full: full, compact: compact, sourced: full + " " + vendor, summary: full}
		if option.localID != "" {
			labels.compact += " " + vendor
			labels.summary = labels.sourced
		}
		return labels
	}
	return customSpeechLabels(vendor, "自定义模型")
}

func (r seedSpeechResource) modelLabels() speechModelLabels {
	vendor := seedProvider.vendorLabel()
	if r.version == "" {
		return customSpeechLabels(vendor, "自定义资源")
	}
	full := "豆包流式语音识别模型 " + r.version
	return speechModelLabels{full: full, compact: "豆包流式 " + r.version, sourced: full + " " + vendor, summary: full}
}

func customSpeechLabels(source, name string) speechModelLabels {
	if source == "自定义" {
		return speechModelLabels{full: name, compact: name, sourced: name, summary: name}
	}
	full := source + " " + name
	return speechModelLabels{full: full, compact: name, sourced: full, summary: full}
}

// Only short model identifiers belong on persistent surfaces. Reject the whole
// value instead of copying the beginning of a pasted URL or credential.
func safeCustomSpeechModelID(id string) bool {
	first, _ := utf8.DecodeRuneInString(id)
	if !unicode.IsLetter(first) || utf8.RuneCountInString(id) > 24 {
		return false
	}
	for i, r := range id {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			continue
		}
		// Accept numeric versions, but exclude hostnames and URL components.
		if r == '.' && i+1 < len(id) && id[i+1] >= '0' && id[i+1] <= '9' {
			continue
		}
		return false
	}
	lower := strings.ToLower(id)
	for _, marker := range []string{"sk-", "sk_", "hf_", "akia", "bearer", "token", "secret", "password", "credential", "apikey", "api-key", "api_key"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	return true
}

// Derive collisions once from the same presets the model picker uses.
var sharedLocalSpeechLabels = func() map[string]string {
	labels := make(map[string]string)
	for _, p := range speechProviders {
		for _, option := range p.models() {
			if option.localID != "" {
				labels[option.localID] = option.label + " 本机"
			}
		}
	}
	return labels
}()

func localSpeechModelLabel(id, name string) string {
	if label := sharedLocalSpeechLabels[id]; label != "" {
		return label
	}
	return name
}

// Match the frozen name, never today's selected resource or credentials.
// Older builds also stored vendor-first labels.
var historyModelNames = func() map[string]string {
	names := make(map[string]string)
	add := func(labels speechModelLabels, vendor string) {
		aliases := []string{labels.sourced}
		if vendor != "" {
			aliases = append(aliases,
				labels.full+" · "+vendor,
				vendor+" · "+labels.full,
				vendor+" · "+labels.compact,
			)
		}
		for _, name := range aliases {
			if name != "" {
				names[name] = labels.compact
			}
		}
		// A compact name that ends in the vendor is shared by that vendor's models.
		// Keep it qualified in history to avoid losing which one was selected.
		if vendor == "" || !strings.HasSuffix(labels.compact, " "+vendor) {
			names[labels.full] = labels.compact
		}
	}
	for _, r := range seedSpeechResources {
		add(r.modelLabels(), seedProvider.vendorLabel())
	}
	add(customSpeechLabels(seedProvider.vendorLabel(), "自定义资源"), seedProvider.vendorLabel())
	for _, p := range speechProviders {
		vendor := p.vendorLabel()
		add(customSpeechLabels(vendor, "自定义模型"), vendor)
		for _, option := range p.models() {
			sel := cloudSpeechSelection{provider: p}
			sel.batch.Model = option.id
			add(sel.modelLabels(), p.vendorLabel())
		}
	}
	return names
}()

func historyModelName(name string) string {
	if compact := historyModelNames[name]; compact != "" {
		name = compact
	} else if strings.HasPrefix(name, "自定义 · ") {
		// Earlier custom connections stored the source before their model ID.
		name = strings.TrimPrefix(name, "自定义 · ")
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(name, "·", " ")), " ")
}
