// [INPUT] Language provider card and one explicit edit.
// [OUTPUT] Non-secret connection settings plus a separate, bundle-scoped Keychain item.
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

// A passing sample belongs to this exact draft. Only the fact of success
// survives the save, in memory, until an edit, a failed retest or quit.
type languageTestReceipt struct {
	provider  languageProvider
	model     string
	keyDigest [32]byte
}

func testedDraft(p languageProvider, model, key string) languageTestReceipt {
	return languageTestReceipt{p, model, sha256.Sum256([]byte(key))}
}

type languagePanel struct {
	tested    map[string]bool
	receipt   languageTestReceipt
	scope     *privacy.PostStopScope
	openStore polishStoreOpener
	path      string
	selection languageSelection
	loadErr   error
	// A sheet owns its draft and pending confirmation, never a history row.
	editing                 languageProvider
	connection              languageConnection
	catalog                 languageCatalog
	manualID, confirmRemove bool
	model, draft            string
	probe                   *ManualPolishController
	saving                  bool
	resumeQuit              func()
}

var errPolishCredential = errors.New("polish credential unavailable")

func validPolishKey(key string) bool {
	return key != "" && len(key) <= 4096 && openaispeech.ValidAPIKey(key)
}

func commitLanguageSelection(path string, openStore polishStoreOpener, next languageSelection, provider languageProvider, key string, remove bool) error {
	if path == "" || !next.valid() || !provider.registered() || provider.allowsKey() && openStore == nil {
		return errPolishCredential
	}
	if (next.Models[provider.id] == "") != remove || !remove && next.provider(provider.id) != provider {
		return errPolishCredential
	}
	if key != "" && (remove || !provider.allowsKey() || !validPolishKey(key)) {
		return errPolishCredential
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(data) > languageProfileLimit {
		return errPolishCredential
	}
	commit := func() error { return saveSpeechSettingsFile(path, data) }
	if !provider.allowsKey() {
		return commit()
	}
	store, err := openStore()
	if err != nil || store == nil {
		return errPolishCredential
	}
	if !remove && key == "" {
		old, err := store.Get(provider.account())
		if provider.local() && errors.Is(err, secretstore.ErrNotFound) {
			return commit()
		}
		if err != nil || !validPolishKey(old) {
			return errPolishCredential
		}
		return commit()
	}
	return savePluginCredential(store, provider.account(), key, remove, commit)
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
		r := d.probe.cloud
		state := d.probe.Snapshot().State
		if r != nil && r.probe && state != ManualPolishAwaitingConfirm {
			saved := r.draftKey == "" && r.model == d.selection.Models[r.provider.id] && r.provider == d.selection.provider(r.provider.id)
			d.receipt = languageTestReceipt{}
			if state == ManualPolishReady {
				d.receipt = testedDraft(r.provider, r.model, r.draftKey)
			}
			if saved {
				d.setTested(r.provider.id, state == ManualPolishReady)
			}
		}
		d.probe.Cancel()
		d.probe = nil
	}
}
func (d *languagePanel) setTested(id string, success bool) {
	if !success {
		delete(d.tested, id)
		return
	}
	if d.tested == nil {
		d.tested = make(map[string]bool)
	}
	d.tested[id] = true
}
func (s *shell) beginLanguageSheet(id string) {
	d := s.languageModels
	if d == nil {
		return
	}
	idPart := strings.TrimPrefix(id, languageModalPrefix)
	p := d.selection.provider(idPart)
	if p.id == "" {
		p = languageTemplate(idPart)
	}
	if p.id == "" || id != p.modal() {
		return
	}
	s.manualPolish().Cancel()
	d.cancelProbe()
	d.resetCatalog()
	d.manualID, d.confirmRemove = false, false
	d.receipt = languageTestReceipt{}
	d.beginDraft(p)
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
	p, model, key := d.resolved(), d.model, strings.TrimSpace(d.draft)
	if remove {
		p = d.editing
	}
	saved := d.selection.Models[p.id]
	if remove && (d.draft != "" || (d.loadErr == nil && (saved == "" || saved != model))) {
		return
	}
	if !remove && ((d.draft != "" && !validPolishKey(key)) || (key == "" && saved == "" && !p.local())) {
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
	passed := !remove && d.receipt == testedDraft(p, model, key)
	modalID := s.settingsModalID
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
				d.setTested(p.id, false)
				if prior := d.selection.provider(p.id); prior.id != "" {
					d.selection, _ = d.selection.edit(prior, d.selection.Models[p.id], true, false)
				}
				d.loadErr = errPolishCredential
				s.toolError = "未能恢复原凭据，已停用该模型。请重新配置或移除凭据。"
			case err != nil:
				s.toolError = "未能更新配置，请检查钥匙串权限和存储空间。"
			default:
				if !selectOnly {
					d.setTested(p.id, passed)
				}
				d.selection, d.loadErr = next, nil
				if !selectOnly && s.settingsModalID == modalID {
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
	if p.local() {
		status = "本机 · 未配置"
		if saved != "" {
			status = "本机 · " + p.label(saved)
		}
	}
	if p.connection.Protocol == "magpie" {
		status = "网关 · " + p.label(saved)
		if saved == "" {
			status = "本机网关"
		}
	}
	if p.id == "add-custom" {
		status = "兼容接口"
	}
	if p.connection.Preset != "" && saved == "" {
		status = "添加其他账号"
	}
	configure := func() { s.openSettingsModal(p.modal()) }
	var control, gear func()
	if saved == "" {
		control = func() {
			title, label := "配置…", "配置"+p.name+"语言模型"
			if p.connection.Preset != "" {
				title, label = "添加…", "添加"+p.name+"账号"
			}
			catalogAction(c, a, title, label, d.saving, configure)
		}
	} else {
		gear = configure
	}
	selected := saved != "" && d.selection.Active == p.id
	use := func() { s.updateLanguagePlugin(p, saved, "", false, true, mygo.RunOnMain) }
	s.compactPluginCard(c, a, p.name, status, p.name+" 语言模型", "配置"+p.name+"语言模型", p.modal(), p.artwork, "text.bubble", true, false, saved != "" && d.tested[p.id], selected, saved != "" && !selected && !d.saving, nil, control, gear, use)
}

func (s *shell) polishPluginSettings(c *ui.Context, a appearance) settingsModalView {
	d := s.languageModels
	p := d.editing
	saved := d.selection.Models[p.id]
	return settingsModalView{title: p.name, artwork: p.artwork, monochrome: true, fallback: "text.bubble", websiteURL: p.keys, body: func() {
		if d.confirmRemove {
			ui.Text(c, "删除「"+p.name+"」及其已保存的凭据？听写记录会保留。").FillWidth().FontSize(a.fonts.body)
			return
		}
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
		s.languageFields(c, a, d, saved)
	}, footer: func() settingsModalFooter {
		if test := d.probe; test != nil {
			v := test.Snapshot()
			f := settingsModalFooter{cancelLabel: "返回配置", cancel: func() { d.cancelProbe(); s.invalidateSettingsModal() }}
			if v.State == ManualPolishAwaitingConfirm {
				f.primaryLabel = "确认发送"
				f.primary = func() { test.ConfirmAndRun(v.ReqSeq); s.invalidateSettingsModal() }
			} else if v.State == ManualPolishRunning {
				f.cancelLabel = "取消测试"
			}
			return f
		}
		if d.confirmRemove {
			return settingsModalFooter{cancelLabel: "取消", cancel: func() { d.confirmRemove = false; s.invalidateSettingsModal() }, primaryLabel: "确认删除", primaryDisabled: d.saving, primary: func() { s.savePolishPlugin(true, mygo.RunOnMain) }}
		}
		current := d.resolved()
		ready := !d.saving && current.accepts(d.model) && d.keyReady(current)
		f := settingsModalFooter{cancelLabel: "取消", cancel: s.dismissSettingsModal, cancelDisabled: d.saving,
			testConnection: s.prepareLanguageTest, testDisabled: !ready,
			primaryLabel: "保存", primaryDisabled: !ready || (d.draft == "" && saved == d.model && current == p), primary: func() { s.savePolishPlugin(false, mygo.RunOnMain) }}
		if saved != "" || d.loadErr != nil && p.registered() {
			f.auxiliaryLabel = "删除连接"
			f.auxiliaryDisabled = d.saving || d.draft != "" || (d.loadErr == nil && saved != d.model)
			f.auxiliary = func() { d.confirmRemove = true; d.resetCatalog(); s.invalidateSettingsModal() }
		}
		if d.saving {
			f.status = "正在更新…"
		}
		return f
	}}
}
