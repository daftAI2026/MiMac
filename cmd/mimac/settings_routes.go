package main

import "github.com/egoist/mygo"

func settingsMenuDestination(command string) settingsPage {
	switch command {
	case "settings":
		return pageGeneral
	case "about":
		return pageAbout
	default:
		return ""
	}
}

func (s *shell) openPreferences(*mygo.MenuItem, *mygo.Window) {
	s.focusWorkspacePage(settingsMenuDestination("settings"))
}

func (s *shell) applicationMenu() *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
			{Label: "关于 " + mygo.App.Name(), Click: func(*mygo.MenuItem, *mygo.Window) { s.focusWorkspacePage(settingsMenuDestination("about")) }},
			mygo.Separator(),
			{Label: "设置…", Accelerator: "Cmd+,", Click: s.openPreferences},
			mygo.Separator(),
			{Role: mygo.RoleServices},
			mygo.Separator(),
			{Role: mygo.RoleHide}, {Role: mygo.RoleHideOthers}, {Role: mygo.RoleUnhide},
			mygo.Separator(),
			{Role: mygo.RoleQuit},
		}},
		{Role: mygo.RoleFileMenu}, {Role: mygo.RoleEditMenu}, {Role: mygo.RoleViewMenu}, {Role: mygo.RoleWindowMenu},
	})
}

func (s *shell) focusWorkspacePage(page settingsPage) {
	if s.closing {
		return
	}
	s.closeSettingsModal()
	s.navigate(page)
	s.showWorkspace()
	if s.window != nil {
		s.window.Focus()
	}
}
