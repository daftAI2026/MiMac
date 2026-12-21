// [INPUT] Workspace menu commands and the Key Mapping permission action.
// [OUTPUT] Workspace navigation and exclusive close commands for sheets and permission panels.
// [POS] Main-thread workspace route entry points.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
			{ID: "close-settings-sheet", Label: "关闭弹窗", Hidden: true, Click: func(*mygo.MenuItem, *mygo.Window) {
				if s.sheet != nil {
					s.dismissSettingsModal()
				}
			}},
			{ID: "close-permission-guide", Label: "关闭系统权限面板", Hidden: true, Click: func(*mygo.MenuItem, *mygo.Window) {
				s.dismissPermissionGuide(permissionGuideTraceCloseMenu)
			}},
		}},
		{Role: mygo.RoleEditMenu}, {Role: mygo.RoleViewMenu}, {Role: mygo.RoleWindowMenu},
	})
}

// AppKit can still match a hidden RoleClose before reaching a modal command.
// Move its one key equivalent with the visible command. During recording
// only move the saved binding so the recorder keeps receiving the keys.
func (s *shell) setPermissionGuideCloseMenu(menu *mygo.Menu, visible bool) {
	s.setModalCloseMenu(menu, "close-permission-guide", visible)
}

func (s *shell) setModalCloseMenu(menu *mygo.Menu, id string, visible bool) {
	if menu == nil {
		return
	}
	from, to := menu.ItemByID("close-window"), menu.ItemByID(id)
	if !visible {
		from, to = to, from
	}
	if from == nil || to == nil || !from.IsVisible() || to.IsVisible() {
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
	if s.closing || s.modalSaving() {
		return
	}
	s.closeSettingsModal()
	s.navigate(page)
	s.showWorkspace()
	if s.window != nil {
		s.window.Focus()
	}
}
