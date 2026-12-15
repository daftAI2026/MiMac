package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
)

type trayState struct {
	status, remoteAction        string
	remoteDisabled              bool
	canCopyDictation            bool
	canCopyLateDictation        bool
	canCopyInterruptedDictation bool
	canSaveInterruptedRecording bool
	savingInterruptedRecording  bool
}

func (s *shell) showPage(page settingsPage) {
	s.navigate(page)
	s.showWorkspace()
	s.invalidateDeviceView()
}

// Keep a native menu attached to MyGo's tray. AppKit owns opening, placement,
// tracking and dismissal; refresh only when app state changes.
func (s *shell) updateTrayMenu() {
	if s.closing || s.tray == nil {
		return
	}
	state := trayState{
		status: s.remoteLabel(), remoteAction: s.remoteButtonLabel(), remoteDisabled: s.remoteButtonDisabled(),
		canCopyDictation:            s.uninsertedDictation != "",
		canCopyLateDictation:        len(s.lateDictationResults) != 0,
		canCopyInterruptedDictation: s.interruptedDictation != nil && s.interruptedDictation.text != "",
		canSaveInterruptedRecording: hasRetainedInterruptedRecording(s.interruptedRecording),
		savingInterruptedRecording:  s.interruptedRecordingSavePending,
	}
	if state == s.trayState {
		return
	}
	s.trayState = state
	items := []*mygo.MenuItem{
		{Label: state.status, Disabled: true},
		{Label: state.remoteAction, Disabled: state.remoteDisabled, Click: func(*mygo.MenuItem, *mygo.Window) { s.toggleRemote() }},
	}
	if state.canCopyDictation {
		items = append(items, &mygo.MenuItem{Label: "复制本次听写", Click: func(*mygo.MenuItem, *mygo.Window) {
			if s.uninsertedDictation != "" && mygo.Clipboard.Write(transfer.TextData(s.uninsertedDictation)) == nil {
				s.uninsertedDictation = ""
				s.updateTrayMenu()
			}
		}})
	}
	if state.canCopyInterruptedDictation {
		items = append(items, &mygo.MenuItem{Label: "复制上次中断的听写", Click: func(*mygo.MenuItem, *mygo.Window) {
			recovered := s.interruptedDictation
			if recovered != nil && recovered.text != "" && mygo.Clipboard.Write(transfer.TextData(recovered.text)) == nil {
				s.forgetInterruptedDictation()
				s.updateTrayMenu()
			}
		}})
	}
	if state.canCopyLateDictation {
		items = append(items, &mygo.MenuItem{Label: "复制此前未送达的听写", Click: func(*mygo.MenuItem, *mygo.Window) {
			s.copyLateDictationResult()
		}})
	}
	if state.canSaveInterruptedRecording {
		label := "存储上次中断的录音…"
		if state.savingInterruptedRecording {
			label = "正在存储上次中断的录音…"
		}
		items = append(items, &mygo.MenuItem{
			Label: label, Disabled: state.savingInterruptedRecording,
			Click: func(_ *mygo.MenuItem, win *mygo.Window) { s.saveInterruptedRecording(win) },
		})
	}
	menu := mygo.NewMenu(append(items, []*mygo.MenuItem{
		mygo.Separator(),
		{Label: "听写记录…", Click: func(*mygo.MenuItem, *mygo.Window) { s.showHistoryPanel() }},
		{Label: "按键映射…", Click: func(*mygo.MenuItem, *mygo.Window) { s.showPage(pageMappings) }},
		{Label: "首次设置…", Click: func(*mygo.MenuItem, *mygo.Window) { s.showOnboarding() }},
		{Label: "设置…", Click: s.openPreferences},
		{Label: "系统权限…", Click: func(*mygo.MenuItem, *mygo.Window) { s.showPermissionGuide() }},
		mygo.Separator(),
		{Label: "退出 " + mygo.App.Name(), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	}...))
	s.tray.SetMenu(menu)
}
