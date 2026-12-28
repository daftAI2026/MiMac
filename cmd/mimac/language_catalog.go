// [INPUT] Explicit load action on one provider or local connection draft.
// [OUTPUT] Ephemeral model options. No automatic selection or inference.
// [POS] The settings sheet owns request lifetimes, separate from history and ASR.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/privacy"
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
	if d == nil || d.saving || d.probeBusy() || d.catalog.cancel != nil || s.closing || s.settingsModalID != d.editing.modal() || d.confirmRemove {
		return
	}
	p := d.resolved()
	if !p.registered() || !d.keyReady(p) || (!p.local() && p.connection.Protocol != "") {
		return
	}
	d.reconcileLanguageDraft()
	d.cancelProbe()
	optionsBefore := d.catalog.options
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	d.catalog = languageCatalog{attempt: ctx, owner: p, options: optionsBefore, keyDigest: sha256.Sum256([]byte(d.draft)), cancel: cancel}
	r := languageRoute{scope: d.scope, provider: p, openStore: d.credentialReader(), draftKey: strings.TrimSpace(d.draft)}
	go func() {
		cfg, err := r.clientConfig(ctx, true)
		var options []textpolish.ModelOption
		if err == nil {
			options, err = load(ctx, cfg)
		}
		dispatch(func() {
			defer cancel()
			if d.catalog.attempt != ctx || s.closing || s.languageModels != d || s.settingsModalID != d.editing.modal() {
				return
			}
			if ctx.Err() == context.Canceled || !d.catalogMatches() {
				d.resetCatalog()
				return
			}
			d.catalog.cancel = nil
			switch {
			case err != nil || ctx.Err() != nil:
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				d.catalog.message = languageCatalogFailure(err, p.local())
			case len(options) == 0:
				d.catalog.message = "没有可用的模型，请手动填写模型 ID。"
			default:
				d.catalog.options = options
				// A late response cannot take a manual editor out from under the user.
				if p.models[0] == "" && len(optionsBefore) == 0 && d.model != "" {
					d.manualID = true
				}
			}
			s.invalidateSettingsModal()
		})
	}()
}

func languageCatalogFailure(err error, local bool) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "加载模型超时，请检查网络后重试。"
	case errors.Is(err, errPolishCredential):
		return "无法读取钥匙串中的密钥，请重新输入。"
	case errors.Is(err, textpolish.ErrCredential):
		return "密钥无效或没有读取模型列表的权限。"
	case errors.Is(err, textpolish.ErrBalance):
		return "账户余额不足，请检查服务商账户。"
	case errors.Is(err, textpolish.ErrRateLimit):
		return "请求过于频繁，请稍后重试。"
	case errors.Is(err, privacy.ErrEgressDenied), errors.Is(err, privacy.ErrLocalOnlyBlocked):
		return "当前网络设置不允许查询云端模型。"
	case errors.Is(err, textpolish.ErrInvalidModelCatalog):
		return "服务返回的模型列表格式不受支持，请手动填写模型 ID。"
	case errors.Is(err, textpolish.ErrMagpieIdentity):
		return "无法确认本机网关身份，请检查服务地址。"
	case local:
		return "无法读取本机模型列表，请检查服务是否运行及端口是否正确。"
	case errors.Is(err, textpolish.ErrModelCatalogUnavailable):
		return "模型列表暂不可用，可稍后重试或手动填写模型 ID。"
	default:
		return "无法连接模型服务，请检查网络和代理设置。"
	}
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
			if d.connection.ID != "" {
				sectionLine(c, a)
			}
			s.credentialInputRow(c, a, label, hint, &d.draft, 4097, d.revealKey, func() { d.revealKey = !d.revealKey; c.Invalidate() }, d.saving)
		}
		loadButton := func() {
			if custom {
				return
			}
			label := "加载模型"
			if d.catalog.cancel != nil {
				label = "正在加载…"
			} else if d.catalog.options != nil {
				label = "重新加载"
			}
			current := d.resolved()
			catalogAction(c, a, label, label, d.saving || d.catalog.cancel != nil || d.probeBusy() || !current.registered() || !d.keyReady(current), func() {
				s.loadLanguageCatalog(textpolish.LoadModels, mygo.RunOnMain)
			})
		}
		hasChoices := p.models[0] != "" || len(d.catalog.options) > 0
		sectionLine(c, a)
		modelLabel := "语言模型"
		if !hasChoices {
			modelLabel = "模型 ID"
		}
		transcriptRow(c, a, modelLabel, func() {
			ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.End).Gap(spaceSM).Children(func() {
				if !hasChoices || d.manualID {
					ui.TextArea(c.Key("模型 ID"), &d.model).Lines(1, 5).OnTextKey(func(key ui.TextKey) bool { return key.Key == ui.KeyEnter }).Label("模型 ID").Placeholder("模型 ID").MaxLength(200).FontSize(a.fonts.body).MinHeight(controlHeight).Grow(1).Basis(0).MinWidth(0).Disabled(d.saving)
				}
				if hasChoices {
					value := p.label(d.model)
					if value == "" {
						value = "选择模型"
					}
					if d.manualID {
						value = "选择"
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
						if d.model != "" && len(d.catalog.options) > 0 && !slices.ContainsFunc(d.catalog.options, func(m textpolish.ModelOption) bool { return m.ID == d.model }) {
							choose(d.model, p.label(d.model))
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
				}
				loadButton()
			})
		})
	})
	d.reconcileLanguageDraft()
	note := "密钥保存在系统钥匙串。加载模型只查询列表。"
	switch {
	case custom:
		note = "填写 HTTPS 基础地址，不含 /chat/completions 或 /responses。保存后协议和地址锁定，密钥存入系统钥匙串。"
	case p.local():
		note = "请先启动服务。地址仅支持 http://127.0.0.1:端口/v1。"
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
	color := a.theme.TextMuted
	if d.catalog.message != "" {
		note = d.catalog.message
		color = a.theme.Danger
	}
	if d.catalog.cancel == nil && d.catalog.message == "" && len(d.catalog.options) > 0 {
		note = fmt.Sprintf("已加载 %d 个模型。", len(d.catalog.options)) + note
	}
	if test := d.probe; test != nil {
		if v := test.Snapshot(); v.State == ManualPolishFailed {
			note = v.Reason
			color = a.theme.Danger
		}
	}
	ui.Text(c, note).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(color).Role(ui.RoleStatus)
	if current := d.resolved(); current.registered() {
		detail := "发送一次内置例句，可能计费。"
		if current.local() {
			detail = "发送一次内置例句，服务可能转发到云端。"
		}
		ui.Text(c, fmt.Sprintf("测试连接将向 %s %s\n「%s」", current.target(), detail, demoText)).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
	}
}
