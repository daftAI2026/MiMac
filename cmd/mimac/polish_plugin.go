// [INPUT] Packaged Dev plugin card or history shortcut and one explicit edit.
// [OUTPUT] A model-only selection plus a separate, bundle-scoped Keychain item.
// [POS] Reuses the provider settings sheet, credential transaction and private file writer.
package main

import (
	"context"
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
	"mimac.local/mimac/internal/voicetools"
)

const devPolishModal = "text-polish/deepseek"

type polishStoreOpener func() (secretstore.Store, error)

// An explicit diagnostic profile must never update normal Dev credentials.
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

type devPolishPanel struct {
	scope       *privacy.PostStopScope
	openStore   polishStoreOpener
	path, saved string
	loadErr     error
	// Only edited in the shared plugin sheet. Never pre-populate draft from Keychain.
	model, draft string
	saving       bool
	resumeQuit   func()
}

type polishSelection struct {
	Model string `json:"model"`
}

var errPolishCredential = errors.New("polish credential unavailable")

func validPolishModel(model string) bool { return model == devFlash || model == devPro }
func validPolishKey(key string) bool {
	return key != "" && len(key) <= 256 && openaispeech.ValidAPIKey(key)
}

func readPolishSelection(path string) (string, error) {
	var cfg polishSelection
	data, err := voicetools.ReadRegularFile(context.Background(), path, 1024)
	if errors.Is(err, voicetools.ErrFileMissing) {
		return "", nil
	}
	if err != nil || json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)) != nil || (cfg.Model != "" && !validPolishModel(cfg.Model)) {
		return "", errPolishCredential
	}
	return cfg.Model, nil
}

// Never pass the shell or an editable string pointer to a Keychain worker.
func commitPolishSelection(path string, openStore polishStoreOpener, model, key string, remove bool) error {
	if path == "" || openStore == nil || !validPolishModel(model) || (key != "" && !validPolishKey(key)) {
		return errPolishCredential
	}
	store, err := openStore()
	if err != nil || store == nil {
		return errPolishCredential
	}
	if remove {
		model = ""
	}
	data, err := json.Marshal(polishSelection{Model: model})
	if err != nil {
		return err
	}
	commit := func() error { return saveSpeechSettingsFile(path, data) }
	if !remove && key == "" {
		// Changing only the model never overwrites a saved token with a placeholder.
		old, err := store.Get(devPolishHost)
		if err != nil || !validPolishKey(old) {
			return errPolishCredential
		}
		return commit()
	}
	return savePluginCredential(store, devPolishHost, key, remove, commit)
}

// Keep the main loop running until both stores have committed or rolled back.
// Coalesce repeated quit requests without holding the main thread on Keychain.
func (s *shell) deferPolishQuit(prevent, quit func()) bool {
	d := s.devPolish
	if d == nil || !d.saving {
		return false
	}
	prevent()
	if d.resumeQuit == nil {
		d.resumeQuit = quit
	}
	return true
}

func (s *shell) savePolishPlugin(remove bool, dispatch func(func())) {
	d := s.devPolish
	if d == nil || s.settingsModalID != devPolishModal || d.saving || s.closing {
		return
	}
	path, openStore, model, key := d.path, d.openStore, d.model, strings.TrimSpace(d.draft)
	if (!remove && ((d.draft != "" && !validPolishKey(key)) || (key == "" && d.saved == ""))) || !validPolishModel(model) {
		s.toolError = "请检查 API Key 格式"
		return
	}
	if remove && (d.draft != "" || (d.loadErr == nil && (d.saved == "" || d.model != d.saved))) {
		return
	}
	d.saving, s.toolError = true, ""
	s.clearDevPolish()
	s.invalidateSettingsModal()
	go func() {
		err := commitPolishSelection(path, openStore, model, key, remove)
		dispatch(func() {
			d.saving = false
			if resume := d.resumeQuit; resume != nil {
				d.resumeQuit = nil
				defer resume()
			}
			if s.closing || s.devPolish != d {
				return
			}
			if errors.Is(err, errPluginCredentialRollback) {
				d.saved, d.loadErr = "", errPolishCredential
				if s.settingsModalID == devPolishModal {
					s.toolError = "未能恢复原凭据，已停用整理。请重新配置或移除凭据。"
				}
			} else if err != nil {
				if s.settingsModalID == devPolishModal {
					s.toolError = "未能更新配置，请检查钥匙串权限和存储空间。"
				}
			} else {
				d.saved, d.loadErr = model, nil
				if remove {
					d.saved = ""
				}
				if s.settingsModalID == devPolishModal {
					s.closeSettingsModal()
				}
			}
			s.bindDevPolish()
			s.invalidateSettingsModal()
		})
	}()
}

func (s *shell) polishPluginCard(c *ui.Context, a appearance) {
	d := s.devPolish
	status := "云端 · 文字整理 · 未配置"
	if d.saved != "" {
		status = "云端 · 文字整理 · " + d.saved
	} else if d.loadErr != nil {
		status = "云端 · 文字整理 · 请重新配置"
	}
	configure := func() { s.openSettingsModal(devPolishModal) }
	var control, gear func()
	if d.saved == "" {
		control = func() { catalogAction(c, a, "配置…", "配置DeepSeek", d.saving, configure) }
	} else {
		gear = configure
	}
	// This provider consumes text, so it cannot be selected as a speech source.
	s.compactPluginCard(c, a, "DeepSeek", status, "DeepSeek 文字整理", "配置DeepSeek", devPolishModal, "", "text.bubble", true, false, false, false, false, nil, control, gear, nil)
}

func (s *shell) polishPluginSettings(c *ui.Context, a appearance) settingsModalView {
	d := s.devPolish
	return settingsModalView{title: "DeepSeek", fallback: "text.bubble", websiteURL: "https://platform.deepseek.com/api_keys", body: func() {
		settingsGroup(c, a, func() {
			transcriptRow(c, a, "整理模型", func() {
				ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
					for _, model := range []string{devFlash, devPro} {
						title := "Flash"
						if model == devPro {
							title = "Pro"
						}
						if model == d.model {
							title += " ✓"
						}
						if appButton(c.Key(model), a, title, d.saving).Clicked() && !d.saving {
							d.model = model
							c.Invalidate()
						}
					}
				})
			})
			placeholder := "输入 DeepSeek API Key"
			if d.saved != "" {
				placeholder = "留空沿用钥匙串中的密钥"
			}
			transcriptFieldWithTopLine(c, a, "API Key", placeholder, &d.draft, 257, true, d.saving, true)
		})
		ui.Text(c, "密钥保存在 MiMac Dev 的系统钥匙串条目中。前往“听写记录”测试例句，或从单条记录的更多操作选择“润色…”。").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
		ui.Text(c, "仅在确认后发送文字，可能计费。只整理标点和间距，每条最多 1,024 个字符。").FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
	}, footer: func() settingsModalFooter {
		f := settingsModalFooter{cancelLabel: "取消", cancel: s.dismissSettingsModal, cancelDisabled: d.saving,
			primaryLabel: "保存", primaryDisabled: d.saving || (d.draft == "" && (d.saved == "" || d.saved == d.model)),
			primary: func() { s.savePolishPlugin(false, mygo.RunOnMain) }}
		if d.saved != "" || d.loadErr != nil {
			f.auxiliaryLabel = "移除凭据"
			f.auxiliaryDisabled = d.saving || d.draft != "" || (d.loadErr == nil && d.saved != d.model)
			f.auxiliary = func() { s.savePolishPlugin(true, mygo.RunOnMain) }
		}
		if d.saving {
			f.status = "正在更新…"
		}
		return f
	}}
}
