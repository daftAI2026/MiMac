// [INPUT] Settings task and its workspace or first-use MyGo owner.
// [OUTPUT] One transient document-modal sheet, released on dismissal or owner loss.
// [POS] Main-thread presentation and lifetime of settings_modal.go content.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"log"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type sheetWindow interface {
	OnClose(func(*mygo.CloseEvent)) func()
	OnClosed(func()) func()
	IsDestroyed() bool
	Show()
	Close()
	Invalidate()
}

// The pointer is the opening's generation token, including while creation is queued.
type settingsSheet struct {
	parent  *mygo.Window
	window  sheetWindow
	closing bool
}

// All sheets have one owner for the lifetime of this opening, including
// asynchronous inventory reads. Losing the owner never transfers the sheet.
func (s *shell) settingsModalParent(id string) *mygo.Window {
	if s.settingsModalFromOnboarding && s.settingsModalID == id {
		return s.onboarding.window
	}
	return s.window
}

func (s *shell) settingsSheetHeight(id string, size, parentHeight int, active, localesReady bool) int {
	limit := min(588, parentHeight-int(contentHeaderHeight+settingsPaneInset))
	height := limit
	switch {
	case id == deviceConnectionModalID && s.settingsModalFromOnboarding:
		// Just connection status and pairing help. The workspace also has recovery actions.
		height = 368 + 18*size
	case strings.HasPrefix(id, languageModalPrefix):
		height = 292 + 22*size
		if strings.HasPrefix(id, languageModalPrefix+"add-") || strings.HasPrefix(id, languageModalPrefix+"connection-") {
			height = 404 + 20*size
		}
	case id == keyboardSettingsModalID:
		height = 536 + 12*size
	case id == vocabularyModalID:
		height = 466 + 22*size
	case id == offlineComponentsModalID:
		height = 354 + 24*size
		if tool := s.voiceToolByID(localASRToolID); tool != nil {
			drafts := 0
			for _, v := range tool.offline {
				if v.available() && v.model.MLX.Draft.Bytes > 0 {
					drafts++
				}
			}
			if drafts > 1 {
				height += 160 + 12*size
			}
		}
	case strings.HasPrefix(id, "offline/"):
		height = 456 + 22*size
	case id == "apple-speech":
		height = 252 + 10*size
		if !localesReady {
			height = 160 + 6*size
		}
		if active {
			height += 50
		}
	case strings.HasPrefix(id, "cloud/"):
		height = 560 + 28*size
	case strings.HasPrefix(id, "tool/"):
		height = 328 + 16*size
	}
	return min(limit, height)
}

func (s *shell) queueSettingsSheet() {
	parent := s.settingsModalParent(s.settingsModalID)
	if parent == nil {
		// Pure layout hosts own the content directly, without an application loop.
		if mygo.App.IsReady() || s.window != nil || s.onboarding.window != nil {
			s.releaseModalContent()
		}
		return
	}
	sh := &settingsSheet{parent: parent}
	s.sheet = sh
	// RunOnMain runs inline on the UI thread. Leave the initiating frame first.
	go mygo.RunOnMain(func() {
		valid := func() bool {
			return !s.closing && s.settingsModalParent(s.settingsModalID) == parent &&
				!parent.IsDestroyed() && parent.IsVisible() && !s.permissionGuideVisible()
		}
		s.presentSettingsSheet(sh, valid, func(options mygo.WindowOptions) sheetWindow {
			_, h := parent.ContentSize()
			var localesReady bool
			if s.settingsModalID == "apple-speech" {
				_, err := appleSpeechSupportedLocales()
				localesReady = err == nil
			}
			options.Height = s.settingsSheetHeight(s.settingsModalID, s.preferencesState.value.TextSize, h, s.modalVoiceTool(s.settingsModalID) != nil, localesReady)
			return mygo.NewWindow(options)
		})
	})
}

func (s *shell) presentSettingsSheet(sh *settingsSheet, valid func() bool, create func(mygo.WindowOptions) sheetWindow) {
	if s.sheet != sh {
		return
	}
	if !valid() {
		s.closeSettingsModal()
		return
	}
	w := newSheetWindow(create, mygo.WindowOptions{
		Width: int(modalWidth), UseContentSize: true, TitleBarStyle: mygo.TitleBarHidden, HideWindowButtons: true,
		DisableResize: true, DisableMove: true, DisableMinimize: true, DisableMaximize: true, DisableFullScreen: true,
		Parent: sh.parent, Modal: true, Hidden: true, BackgroundColor: "light-dark(#ffffff, #18181b)",
		Content: ui.View(func(c *ui.Context) {
			if s.sheet != sh || sh.closing {
				return
			}
			a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
			c.SetTheme(&a.theme)
			s.renderSettingsModal(c, a)
		}),
	})
	if w == nil {
		s.finishSettingsSheet(sh)
		return
	}
	sh.window = w
	w.OnClose(func(e *mygo.CloseEvent) {
		if s.sheet == sh && !sh.closing && s.modalSaving() && !s.closing {
			e.PreventDefault()
		}
	})
	w.OnClosed(func() { s.finishSettingsSheet(sh) })
	if s.sheet != sh || !valid() {
		log.Print("settings sheet lost its owner before presentation")
		sh.closing = true
		w.Close()
		return
	}
	// RoleClose targets performClose:, which does not dismiss a buttonless sheet.
	s.setModalCloseMenu(mygo.App.Menu(), "close-settings-sheet", true)
	w.Show()
	if s.sheet == sh && s.keyboardModal.loading {
		s.readKeyboardSettingsModal(s.keyboardModal.sequence)
	}
}

// NewWindow reports construction failures by panicking. Keep recovery local
// to construction so errors in content or event handlers remain visible.
func newSheetWindow(create func(mygo.WindowOptions) sheetWindow, options mygo.WindowOptions) (w sheetWindow) {
	defer func() {
		if err := recover(); err != nil {
			log.Printf("settings sheet creation failed: %v", err)
		}
	}()
	return create(options)
}

func (s *shell) finishSettingsSheet(sh *settingsSheet) {
	if s.sheet != sh {
		return
	}
	s.setModalCloseMenu(mygo.App.Menu(), "close-settings-sheet", false)
	s.sheet = nil
	s.releaseModalContent()
}

func (s *shell) invalidateSettingsModal() {
	if s.closing {
		return
	}
	if sh := s.sheet; sh != nil && !sh.closing && sh.window != nil && !sh.window.IsDestroyed() {
		sh.window.Invalidate()
	}
	if s.window != nil && !s.window.IsDestroyed() {
		s.window.Invalidate()
	}
}

func (s *shell) modalSaving() bool {
	return s.settingsModalID == vocabularyModalID && s.vocabularyEditor.saving ||
		s.cloudSpeechSaving && strings.HasPrefix(s.settingsModalID, "cloud/") || s.languageModels != nil && s.languageModels.saving
}

func (s *shell) dismissSettingsModal() {
	if !s.modalSaving() {
		s.closeSettingsModal()
	}
}

func (s *shell) closeSettingsModal() {
	sh := s.sheet
	if sh == nil {
		s.releaseModalContent()
		return
	}
	if sh.closing {
		return
	}
	sh.closing = true
	if sh.window != nil && !sh.window.IsDestroyed() {
		sh.window.Close()
		return
	}
	s.finishSettingsSheet(sh)
}

func (s *shell) closeSheetFor(parent *mygo.Window) {
	if s.sheet != nil && s.sheet.parent == parent {
		s.closeSettingsModal()
	}
}
