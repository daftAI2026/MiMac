// [INPUT] Workspace menu commands and the Key Mapping permission action.
// [OUTPUT] Settings page navigation and a new scroll request for the General permission section.
// [POS] Main-thread workspace route entry points. Update CLAUDE.md with this contract.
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
		{Role: mygo.RoleFileMenu, Submenu: []*mygo.MenuItem{
			{ID: "close-window", Role: mygo.RoleClose},
			{ID: "close-permission-guide", Label: "关闭系统权限面板", Hidden: true, Click: func(*mygo.MenuItem, *mygo.Window) {
				s.dismissPermissionGuide(permissionGuideTraceCloseMenu)
			}},
		}},
		{Role: mygo.RoleEditMenu}, {Role: mygo.RoleViewMenu}, {Role: mygo.RoleWindowMenu},
	})
}

// AppKit can still match a hidden RoleClose before reaching the guide.
// Move its one key equivalent with the visible command. During recording
// only move the saved binding so the recorder keeps receiving the keys.
func (s *shell) setPermissionGuideCloseMenu(menu *mygo.Menu, visible bool) {
	if menu == nil {
		return
	}
	from, to := menu.ItemByID("close-window"), menu.ItemByID("close-permission-guide")
	if !visible {
		from, to = to, from
	}
	if from == nil || to == nil || to.IsVisible() {
		return
	}
	if paused := s.recorderAccelerators; paused != nil {
		paused[to] = paused[from]
		delete(paused, from)
	} else {
		accelerator := from.Accelerator
		from.SetAccelerator("")
		to.SetAccelerator(accelerator)
	}
	from.SetVisible(false)
	to.SetVisible(true)
}

func (s *shell) openWorkspacePermissions() {
	if s.closing {
		return
	}
	s.permissionScrollRequest++
	s.navigate(pageGeneral)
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
