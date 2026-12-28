// [INPUT] Language provider card and one explicit edit.
// [OUTPUT] A model-only selection plus a separate, bundle-scoped Keychain item.
// [POS] Reuses the provider settings sheet, credential transaction and private file writer.
package main

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
)

type polishStoreOpener func() (secretstore.Store, error)

// An explicit diagnostic profile must never update normal plugin credentials.
func polishServiceID(bundleID, isolatedDir string) string {
	service := bundleID + ".text-polish"
	if isolatedDir != "" {
		service += fmt.Sprintf(".isolated.%x", sha256.Sum256([]byte(isolatedDir)))
	}
	return service
}

func polishStore(bundleID, isolatedDir string) polishStoreOpener {
	service := polishServiceID(bundleID, isolatedDir)
	return func() (secretstore.Store, error) { return secretstore.New(service) }
}

type languagePanel struct {
	scope     *privacy.PostStopScope
	openStore polishStoreOpener
	path      string
	selection languageSelection
	loadErr   error
	// A sheet owns its draft and pending confirmation, never a history row.
	editing      languageProvider
	model, draft string
	probe        *ManualPolishController
	saving       bool
	resumeQuit   func()
}

var errPolishCredential = errors.New("polish credential unavailable")

func validPolishKey(key string) bool {
	return key != "" && len(key) <= 256 && openaispeech.ValidAPIKey(key)
}

func commitLanguageSelection(path string, openStore polishStoreOpener, next languageSelection, provider languageProvider, key string, remove bool) error {
	if path == "" || openStore == nil || !next.valid() || provider.id == "" || provider != languageProviderFor(provider.id) || (next.Models[provider.id] == "") != remove || key != "" && !validPolishKey(key) {
		return errPolishCredential
	}
	store, err := openStore()
	if err != nil || store == nil {
		return errPolishCredential
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	commit := func() error { return saveSpeechSettingsFile(path, data) }
	if !remove && key == "" {
		old, err := store.Get(provider.host)
		if err != nil || !validPolishKey(old) {
			return errPolishCredential
		}
		return commit()
	}
	return savePluginCredential(store, provider.host, key, remove, commit)
}

// Keep the main loop running until both stores have committed or rolled back.
// Coalesce repeated quit requests without holding the main thread on Keychain.
func (s *shell) deferPolishQuit(prevent, quit func()) bool {
	d := s.languageModels
	if d == nil || !d.saving {
		return false
	}
	prevent()
	if d.resumeQuit == nil {
		d.resumeQuit = quit
	}
	return true
}

func (d *languagePanel) cancelProbe() {
	if d.probe != nil {
		d.probe.Cancel()
		d.probe = nil
	}
}
func (s *shell) beginLanguageSheet(id string) {
	d := s.languageModels
	if d == nil {
		return
	}
	p := languageProviderFor(strings.TrimPrefix(id, languageModalPrefix))
	if p.id == "" || id != p.modal() {
		return
	}
	s.manualPolish().Cancel()
	d.cancelProbe()
	d.editing, d.model, d.draft = p, d.selection.Models[p.id], ""
	if d.model == "" {
		d.model = p.models[0]
	}
	s.toolError = ""
}

func (s *shell) savePolishPlugin(remove bool, dispatch func(func())) {
	d := s.languageModels
	if d == nil || d.editing.id == "" || s.settingsModalID != d.editing.modal() || d.probe != nil {
		return
	}
	p, model, key := d.editing, d.model, strings.TrimSpace(d.draft)
	saved := d.selection.Models[p.id]
	if remove && (d.draft != "" || (d.loadErr == nil && (saved == "" || saved != model))) {
		return
	}
	if !remove && ((d.draft != "" && !validPolishKey(key)) || (key == "" && saved == "")) {
		s.toolError = "请检查 API Key 格式"
		return
	}
	s.updateLanguagePlugin(p, model, key, remove, false, dispatch)
}

func (s *shell) updateLanguagePlugin(p languageProvider, model, key string, remove, selectOnly bool, dispatch func(func())) {
	d := s.languageModels
	if d == nil || d.saving || s.closing || dispatch == nil || selectOnly && (key != "" || s.settingsModalID != "" || s.page != pagePlugins) {
		return
	}
	next, err := d.selection.edit(p, model, remove, selectOnly)
	if err != nil {
		s.toolError = "请重新选择模型"
		return
	}
	path, openStore := d.path, d.openStore
	d.saving, s.toolError = true, ""
	s.clearLanguagePolish()
	s.invalidateSettingsModal()
	go func() {
		err := commitLanguageSelection(path, openStore, next, p, key, remove)
		dispatch(func() {
			d.saving = false
			if resume := d.resumeQuit; resume != nil {
				d.resumeQuit = nil
				defer resume()
			}
			if s.closing || s.languageModels != d {
				return
			}
			switch {
			case errors.Is(err, errPluginCredentialRollback):
				delete(d.selection.Models, p.id)
				if d.selection.Active == p.id {
					d.selection.Active = ""
				}
				d.loadErr = errPolishCredential
				s.toolError = "未能恢复原凭据，已停用该模型。请重新配置或移除凭据。"
			case err != nil:
				s.toolError = "未能更新配置，请检查钥匙串权限和存储空间。"
			default:
				d.selection, d.loadErr = next, nil
				if s.settingsModalID == p.modal() {
					s.closeSettingsModal()
				}
			}
			s.bindLanguagePolish()
			s.invalidateSettingsModal()
		})
	}()
}
func (s *shell) languagePluginCard(c *ui.Context, a appearance, p languageProvider) {
	d := s.languageModels
	saved := d.selection.Models[p.id]
	status := "云端 · 未配置"
	if saved != "" {
		status = "云端 · " + p.label(saved)
	} else if d.loadErr != nil {
		status = "请重新配置"
	}
	configure := func() { s.openSettingsModal(p.modal()) }
	var control, gear func()
	if saved == "" {
		control = func() { catalogAction(c, a, "配置…", "配置"+p.name+"语言模型", d.saving, configure) }
	} else {
		gear = configure
	}
	selected := saved != "" && d.selection.Active == p.id
	use := func() { s.updateLanguagePlugin(p, saved, "", false, true, mygo.RunOnMain) }
	s.compactPluginCard(c, a, p.name, status, p.name+" 语言模型", "配置"+p.name+"语言模型", p.modal(), p.artwork, "text.bubble", true, false, saved != "", selected, saved != "" && !selected && !d.saving, nil, control, gear, use)
}

func (s *shell) polishPluginSettings(c *ui.Context, a appearance) settingsModalView {
	d := s.languageModels
	p := d.editing
	saved := d.selection.Models[p.id]
	return settingsModalView{title: p.name, artwork: p.artwork, monochrome: true, fallback: "text.bubble", websiteURL: p.keys, body: func() {
		if test := d.probe; test != nil {
			v := test.Snapshot()
			settingsGroup(c, a, func() {
				transcriptRow(c, a, "测试连接", func() { ui.Text(c, p.label(v.Model)).FontSize(a.fonts.body) })
				sectionLine(c, a)
				ui.Column(c).FillWidth().Padding(spaceMD).Gap(spaceSM).Children(func() {
					ui.Text(c, v.RawText).FillWidth().FontSize(a.fonts.body)
					message := v.Risk
					switch v.State {
					case ManualPolishRunning:
						message = "正在测试连接…"
					case ManualPolishReady:
						message = "连接成功"
					case ManualPolishFailed:
						message = v.Reason
					}
					ui.Text(c, v.TargetHost+" · "+message).FillWidth().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
				})
			})
			return
		}
		settingsGroup(c, a, func() {
			transcriptRow(c, a, "语言模型", func() {
				indicator := s.systemSymbol("chevron.up.chevron.down", a.theme.Dark, accessoryIconSize)
				settingsMenuAccessory(c, a, p.label(d.model), "选择语言模型", d.saving, indicator, func(menu *ui.Menu) {
					for _, model := range p.models {
						if menu.Item(p.label(model)).Checked(model == d.model).Chosen() && !d.saving {
							d.model = model
							s.toolError = ""
							c.Invalidate()
						}
					}
				})
			})
			hint := "输入 " + p.name + " API Key"
			if saved != "" {
				hint = "留空沿用已保存的密钥"
			}
			transcriptField(c, a, "API Key", hint, &d.draft, 257, true, d.saving)
		})
		note := "密钥保存在系统钥匙串中。在听写记录的「更多操作」中选择「润色…」，确认后才会发送该条文字。"
		if p.id == "openrouter" {
			note += " 服务会将请求转给所选模型的提供方。"
		}
		ui.Text(c, note).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
	}, footer: func() settingsModalFooter {
		if test := d.probe; test != nil {
			v := test.Snapshot()
			f := settingsModalFooter{cancelLabel: "返回", cancel: func() { d.cancelProbe(); s.invalidateSettingsModal() }}
			if v.State == ManualPolishAwaitingConfirm {
				f.primaryLabel = "确认发送"
				f.primary = func() { test.ConfirmAndRun(v.ReqSeq); s.invalidateSettingsModal() }
			} else if v.State == ManualPolishRunning {
				f.cancelLabel = "取消测试"
			}
			return f
		}
		ready := !d.saving && ((d.draft == "" && saved != "") || validPolishKey(strings.TrimSpace(d.draft)))
		f := settingsModalFooter{cancelLabel: "取消", cancel: s.dismissSettingsModal, cancelDisabled: d.saving,
			testConnection: s.prepareLanguageTest, testDisabled: !ready,
			primaryLabel: "保存", primaryDisabled: !ready || (d.draft == "" && saved == d.model), primary: func() { s.savePolishPlugin(false, mygo.RunOnMain) }}
		if saved != "" || d.loadErr != nil {
			f.auxiliaryLabel = "移除凭据"
			f.auxiliaryDisabled = d.saving || d.draft != "" || (d.loadErr == nil && saved != d.model)
			f.auxiliary = func() { s.savePolishPlugin(true, mygo.RunOnMain) }
		}
		if d.saving {
			f.status = "正在更新…"
		}
		return f
	}}
}
