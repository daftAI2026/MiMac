// [INPUT] Explicit load action on one provider or local connection draft.
// [OUTPUT] Ephemeral model options. No automatic selection or inference.
// [POS] The settings sheet owns request lifetimes, separate from history and ASR.
package main

import (
	"context"
	"crypto/sha256"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/textpolish"
)

type languageCatalog struct {
	attempt   context.Context
	owner     languageProvider
	keyDigest [32]byte
	cancel    context.CancelFunc
	options   []textpolish.ModelOption
	message   string
}

func (d *languagePanel) resetCatalog() {
	if d.catalog.cancel != nil {
		d.catalog.cancel()
	}
	d.catalog = languageCatalog{}
}
func (d *languagePanel) credentialReader() polishStoreOpener {
	if d.selection.Models[d.editing.id] == "" {
		return nil
	}
	return d.openStore
}
func (d *languagePanel) keyReady(p languageProvider) bool {
	if d.draft != "" {
		return p.allowsKey() && validPolishKey(strings.TrimSpace(d.draft))
	}
	return p.local() || d.selection.Models[p.id] != ""
}
func (d *languagePanel) catalogMatches() bool {
	return d.resolved() == d.catalog.owner && sha256.Sum256([]byte(d.draft)) == d.catalog.keyDigest
}

type languageLoader func(context.Context, textpolish.Config) ([]textpolish.ModelOption, error)

func (s *shell) loadLanguageCatalog(load languageLoader, dispatch func(func())) {
	d := s.languageModels
	if d == nil || d.saving || d.probe != nil || s.closing || s.settingsModalID != d.editing.modal() || d.confirmRemove {
		return
	}
	p := d.resolved()
	if !p.registered() || !d.keyReady(p) || (!p.local() && p.connection.Protocol != "") {
		return
	}
	d.resetCatalog()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	d.catalog = languageCatalog{attempt: ctx, owner: p, keyDigest: sha256.Sum256([]byte(d.draft)), cancel: cancel}
	r := languageRoute{scope: d.scope, provider: p, openStore: d.credentialReader(), draftKey: strings.TrimSpace(d.draft)}
	go func() {
		cfg, err := r.clientConfig(ctx, true)
		var options []textpolish.ModelOption
		if err == nil {
			options, err = load(ctx, cfg)
		}
		dispatch(func() {
			defer cancel()
			if d.catalog.attempt != ctx || ctx.Err() == context.Canceled || s.closing || s.languageModels != d || s.settingsModalID != d.editing.modal() || !d.catalogMatches() {
				return
			}
			d.catalog.cancel = nil
			switch {
			case err != nil || ctx.Err() != nil:
				d.catalog.message = "未能加载模型，请检查连接或手动填写模型 ID。"
			case len(options) == 0:
				d.catalog.message = "没有可用的模型，请手动填写模型 ID。"
			default:
				d.catalog.options = options
				d.manualID = false
			}
			s.invalidateSettingsModal()
		})
	}()
}

func (s *shell) languageCatalogCards(c *ui.Context, a appearance) {
	cfg := s.languageModels.selection
	var saved, available []func()
	card := func(p languageProvider) func() { return func() { s.languagePluginCard(c, a, p) } }
	for _, p := range languageProviders {
		if cfg.Models[p.id] != "" {
			saved = append(saved, card(p))
			p = languageTemplate("add-" + p.id)
		}
		available = append(available, card(p))
	}
	for _, connection := range cfg.Connections {
		saved = append(saved, card(connection.provider()))
	}
	for _, p := range languageTemplates {
		available = append(available, card(p))
	}
	first := s.pluginFilter == pluginCategoryLanguage
	title := string(pluginCategoryLanguage)
	if len(saved) > 0 {
		settingsSection(c, a, "已配置的语言模型", first, saved...)
		first = false
		title = "添加语言模型"
	}
	settingsSection(c, a, title, first, available...)
}

func (s *shell) languageFields(c *ui.Context, a appearance, d *languagePanel, saved string) {
	p := d.editing
	if d.catalog.owner.id != "" && !d.catalogMatches() {
		d.resetCatalog()
	}
	existing := saved != ""
	locked := existing || d.saving
	custom := d.connection.Protocol != "" && !p.local()
	symbol := s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
	settingsGroup(c, a, func() {
		if custom {
			transcriptRow(c, a, "接口协议", func() {
				protocol := d.connection.Protocol
				name := "Chat Completions"
				if protocol == "responses" {
					name = "Responses"
				}
				settingsMenuAccessory(c, a, name, "选择接口协议", locked, symbol, func(menu *ui.Menu) {
					for _, item := range []struct{ label, id string }{{"Chat Completions", "chat"}, {"Responses", "responses"}} {
						if menu.Item(item.label).Checked(protocol == item.id).Chosen() && !locked && item.id != protocol {
							d.connection.Protocol = item.id
							d.draft = ""
							s.toolError = ""
							c.Invalidate()
						}
					}
				})
			})
		}
		if d.connection.ID != "" {
			transcriptFieldWithTopLine(c, a, "连接名称", "名称", &d.connection.Name, 80, false, d.saving, custom)
			if d.connection.Protocol != "" {
				transcriptField(c, a, "服务地址", "https://api.example.com/v1", &d.connection.BaseURL, 2048, false, locked)
			}
		}
		if p.allowsKey() {
			hint := "输入 API Key"
			label := "API Key"
			if p.local() {
				hint = "选填"
				label = "访问令牌"
			}
			if existing {
				hint = "留空沿用已保存的凭据"
			}
			transcriptFieldWithTopLine(c, a, label, hint, &d.draft, 4097, true, d.saving, d.connection.ID != "")
		}
		if !custom {
			sectionLine(c, a)
			transcriptRow(c, a, "模型列表", func() {
				label := "加载模型"
				if d.catalog.cancel != nil {
					label = "正在加载…"
				} else if d.catalog.options != nil {
					label = "重新加载"
				}
				current := d.resolved()
				catalogAction(c, a, label, label, d.saving || d.catalog.cancel != nil || !current.registered() || !d.keyReady(current), func() {
					s.loadLanguageCatalog(textpolish.LoadModels, mygo.RunOnMain)
				})
			})
		}
		hasChoices := p.models[0] != "" || len(d.catalog.options) > 0
		if hasChoices {
			sectionLine(c, a)
			transcriptRow(c, a, "语言模型", func() {
				value := p.label(d.model)
				if value == "" {
					value = "选择模型"
				}
				if d.manualID {
					value = "手动填写"
				}
				settingsMenuAccessory(c, a, value, "选择语言模型", d.saving, symbol, func(menu *ui.Menu) {
					choose := func(id, title string) {
						if menu.Item(title).Checked(!d.manualID && d.model == id).Chosen() && !d.saving {
							d.manualID = false
							d.model = id
							s.toolError = ""
							c.Invalidate()
						}
					}
					if menu.Item("手动填写模型 ID…").Checked(d.manualID).Chosen() && !d.saving {
						d.manualID = true
						c.Invalidate()
					}
					for _, option := range d.catalog.options {
						label := option.ID
						if option.Name != "" && option.Name != option.ID {
							label = option.Name + " · " + option.ID
						}
						choose(option.ID, label)
					}
					if len(d.catalog.options) == 0 {
						for _, model := range p.models {
							choose(model, p.label(model))
						}
					}
				})
			})
		}
		if !hasChoices || d.manualID {
			transcriptField(c, a, "模型 ID", "服务提供的完整模型 ID", &d.model, 200, false, d.saving)
		}
	})
	note := "密钥保存在系统钥匙串中。加载列表只查询模型。测试连接和润色需另行确认。"
	switch {
	case custom:
		note = "填写 HTTPS 基础地址，不含 /chat/completions 或 /responses。保存后协议和地址锁定，密钥存入系统钥匙串。"
	case p.local():
		note = "请先启动服务。地址仅支持 http://127.0.0.1:端口/v1。服务可能转发至云端，请核对服务设置。"
	case p.host == "openrouter.ai":
		note += " 请求将转交所选模型的提供方。"
	}
	if d.connection.BaseURL != "" && d.connection.Name != "" && d.resolved().id == "" {
		if p.local() {
			note = "请使用本机地址 http://127.0.0.1:端口/v1。"
		} else {
			note = "请检查 HTTPS 基础地址，不含账号、查询参数或接口后缀。"
		}
	} else if current := d.resolved(); current.id != "" && d.model != "" && !current.accepts(d.model) {
		note = "请检查模型 ID。Ollama 只支持本机模型。"
		if p.connection.Protocol != "ollama" {
			note = "请检查模型 ID，使用服务提供的完整标识。"
		}
	}
	if d.catalog.message != "" {
		note = d.catalog.message
	}
	ui.Text(c, note).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
}
