// [INPUT] A headless shell with a controllable sheet and owner eligibility.
// [OUTPUT] Parent, creation, refresh, menu and disposal invariants.
// [POS] Native presentation boundary tests without an AppKit event loop.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type testSheetWindow struct {
	closed                       func()
	shown, closes, invalidations int
	destroyed                    bool
}

func (w *testSheetWindow) OnClose(func(*mygo.CloseEvent)) func() { return nil }
func (w *testSheetWindow) OnClosed(f func()) func()              { w.closed = f; return nil }
func (w *testSheetWindow) Show() {
	if w.closed == nil {
		panic("shown before binding")
	}
	w.shown++
}
func (w *testSheetWindow) IsDestroyed() bool { return w.destroyed }
func (w *testSheetWindow) Invalidate()       { w.invalidations++ }
func (w *testSheetWindow) Close()            { w.closes++; w.destroyed = true; w.closed() }

func TestSettingsSheetParentAndHeight(t *testing.T) {
	s := &shell{window: new(mygo.Window)}
	s.onboarding.window = new(mygo.Window)
	if s.settingsModalParent(keyboardSettingsModalID) != s.window {
		t.Fatal("wrong workspace owner")
	}
	s.settingsModalID = keyboardSettingsModalID
	s.settingsModalFromOnboarding = true
	if s.settingsModalParent(keyboardSettingsModalID) != s.onboarding.window || s.settingsModalParent(licensesModalID) != s.window {
		t.Fatal("wrong owner")
	}
	s.onboarding.window = nil
	if s.settingsModalParent(keyboardSettingsModalID) != nil {
		t.Fatal("onboarding fell back to workspace")
	}
	for _, size := range []int{-1, 0, 1} {
		keyboard := s.settingsSheetHeight(keyboardSettingsModalID, size, 660, false, false)
		short := s.settingsSheetHeight("apple-speech", size, 660, false, false)
		if short >= keyboard || keyboard >= 588 || s.settingsSheetHeight(privacyModalID, size, 610, false, false) != 538 || s.settingsSheetHeight(licensesModalID, size, 900, false, false) != 588 {
			t.Fatal(size, short, keyboard)
		}
	}
}

func TestSettingsSheetLifecycle(t *testing.T) {
	sh := &settingsSheet{parent: new(mygo.Window)}
	s := &shell{sheet: sh, settingsModalID: privacyModalID, privacy: []privacySection{{heading: "test"}}, modalScroll: &ui.ScrollState{Y: 100}, page: pageAbout}
	w := new(testSheetWindow)
	s.presentSettingsSheet(sh, func() bool { return true }, func(o mygo.WindowOptions) sheetWindow {
		if !o.Modal || !o.Hidden || !o.UseContentSize || !o.HideWindowButtons || o.Parent != sh.parent || o.Width != 520 || !o.DisableMove || !o.DisableResize || !o.DisableFullScreen || !o.DisableMinimize || !o.DisableMaximize || o.TitleBarStyle != mygo.TitleBarHidden || o.BackgroundColor != "light-dark(#ffffff, #18181b)" {
			t.Fatal("missing native sheet constraints")
		}
		return w
	})
	s.invalidateSettingsModal()
	if w.shown != 1 || w.invalidations != 1 {
		t.Fatal(w)
	}
	s.navigate(pagePlugins)
	s.closeSettingsModal()
	if w.closes != 1 || s.sheet != nil || s.privacy != nil || s.modalScroll != nil || s.settingsModalID != "" {
		t.Fatal("navigation retained sheet state")
	}
	next := &settingsSheet{}
	s.sheet = next
	s.settingsModalID = keyboardSettingsModalID
	w.closed()
	if s.sheet != next || s.settingsModalID != keyboardSettingsModalID {
		t.Fatal("late close settled next sheet")
	}
	s.closeSettingsModal()
	s.presentSettingsSheet(next, func() bool { return true }, func(mygo.WindowOptions) sheetWindow { t.Fatal("stale creation"); return nil })
	if s.keyboardModal.sequence != 1 {
		t.Fatal("keyboard results not invalidated")
	}
}

func TestSettingsSheetCreationFailure(t *testing.T) {
	for _, mode := range []string{"hidden", "lost", "panic"} {
		t.Run(mode, func(t *testing.T) {
			sh := &settingsSheet{}
			s := &shell{sheet: sh, settingsModalID: licensesModalID, licenses: new(licenseModal)}
			w := new(testSheetWindow)
			valid := mode != "hidden"
			s.presentSettingsSheet(sh, func() bool { return valid }, func(mygo.WindowOptions) sheetWindow {
				if !valid {
					t.Fatal("created with hidden owner")
				}
				if mode == "panic" {
					panic("unavailable")
				}
				valid = false
				return w
			})
			if s.sheet != nil || s.licenses != nil || s.settingsModalID != "" || w.shown != 0 || (mode == "lost" && w.closes != 1) {
				t.Fatal("failed creation leaked", w)
			}
		})
	}
}

func TestSettingsSheetCloseCommand(t *testing.T) {
	draft := &openAISpeechSettingsDraft{key: "temporary"}
	sh := &settingsSheet{}
	s := &shell{sheet: sh, settingsModalID: "cloud/test", openAISpeechDraft: draft, cloudSpeechSaving: true}
	menu := s.applicationMenu()
	normal, closeSheet := menu.ItemByID("close-window"), menu.ItemByID("close-settings-sheet")
	s.setModalCloseMenu(menu, closeSheet.ID, true)
	if normal.Accelerator != "" || closeSheet.Accelerator != "CmdOrCtrl+W" {
		t.Fatal("duplicate command")
	}
	closeSheet.Click(closeSheet, nil)
	if s.sheet != sh {
		t.Fatal("dismissed while saving")
	}
	s.cloudSpeechSaving = false
	closeSheet.Click(closeSheet, nil)
	s.setModalCloseMenu(menu, closeSheet.ID, false)
	if s.sheet != nil || s.openAISpeechDraft != nil || draft.key != "" || normal.Accelerator != "CmdOrCtrl+W" || closeSheet.Accelerator != "" {
		t.Fatal("cancel retained draft or close binding")
	}
}

func TestSettingsSheetReplacementAndNativeClose(t *testing.T) {
	first := &settingsSheet{}
	s := &shell{sheet: first, settingsModalID: privacyModalID, privacy: []privacySection{{heading: "first"}}}
	w := new(testSheetWindow)
	s.presentSettingsSheet(first, func() bool { return true }, func(mygo.WindowOptions) sheetWindow { return w })
	s.openSettingsModal(privacyModalID)
	if s.sheet != first || w.closes != 0 {
		t.Fatal("same task replaced its sheet")
	}
	s.openKeyboardSettings()
	if w.closes != 1 || s.privacy != nil || s.settingsModalID != keyboardSettingsModalID {
		t.Fatal("old sheet survived replacement")
	}
	next := &settingsSheet{}
	s.sheet = next
	other := new(testSheetWindow)
	s.presentSettingsSheet(next, func() bool { return true }, func(mygo.WindowOptions) sheetWindow { return other })
	w.closed()
	if s.sheet != next {
		t.Fatal("stale native close")
	}
	other.destroyed = true
	s.invalidateSettingsModal()
	other.closed()
	other.closed()
	if other.invalidations != 0 || other.closes != 0 || s.sheet != nil || s.settingsModalID != "" || s.keyboardModal.sequence != 2 {
		t.Fatal("native close was not settled exactly once")
	}
}

func TestSettingsSheetKeepsCompactModelAndRecognitionControls(t *testing.T) {
	v, m := variantFixture()
	s, _ := vocabularySettingsTestShell(m.ID)
	tool := s.voiceToolByID(localASRToolID)
	tool.offline = offlineVariants{m.ID: v}
	for _, size := range []int{-1, 0, 1} {
		model := s.settingsSheetHeight("offline/"+m.ID, size, 680, false, false)
		components := s.settingsSheetHeight(offlineComponentsModalID, size, 680, false, false)
		words := s.settingsSheetHeight(vocabularyModalID, size, 680, false, false)
		if components >= model || model >= 520 || words >= 500 || components < 305 {
			t.Errorf("size %d: model %d, components %d, vocabulary %d", size, model, components, words)
		}
		tool.offline[setupLargeModel] = v
		if s.settingsSheetHeight(offlineComponentsModalID, size, 680, false, false) <= components {
			t.Error("two draft groups need more room")
		}
		delete(tool.offline, setupLargeModel)
	}
}
