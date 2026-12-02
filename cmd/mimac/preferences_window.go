package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Preserve the previous content width alongside the shared sidebar.
const preferencesWindowWidth = windowWidth

func (s *shell) openPreferences(*mygo.MenuItem, *mygo.Window) {
	s.showPreferences("")
}

func (s *shell) applicationMenu() *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
			{Label: "关于 " + mygo.App.Name(), Click: func(*mygo.MenuItem, *mygo.Window) { s.showPreferences(pageAbout) }},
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

func (s *shell) showPreferences(page settingsPage) {
	if s.closing {
		return
	}
	if page == "" {
		page = s.preferencesPage
		if page == "" {
			page = pageGeneral
		}
	}
	if s.preferencesWindow == nil {
		s.preferencesPage = page
		s.preferencesWindow = mygo.NewWindow(mygo.WindowOptions{
			Title: mygo.App.Name() + " 设置",
			Width: preferencesWindowWidth, Height: windowHeight,
			MinWidth: preferencesWindowWidth, MinHeight: windowMinHeight,
			TitleBarStyle:        mygo.TitleBarHidden,
			TrafficLightPosition: &mygo.Point{X: trafficLightInset, Y: trafficLightInset},
			Hidden:               true,
			DisableMinimize:      true, DisableMaximize: true,
			Content: ui.View(s.preferencesView),
		})
		s.preferencesWindow.OnClosed(func() {
			s.closePreferencesForm()
			s.preferencesWindow = nil
			s.socialIcons = nil
			if s.onboarding.window == nil && s.guideWindow == nil {
				s.appIcon = nil
			}
			s.aboutError = ""
		})
	}
	s.selectPreferencesPage(page)
	s.preferencesWindow.Show()
}

func (s *shell) selectPreferencesPage(page settingsPage) {
	s.preferencesPage = page
	if page == pageGeneral {
		s.preferencesState.loginLoaded = false
	}
	s.syncPreferencesForm()
	if s.preferencesWindow != nil {
		s.preferencesWindow.Invalidate()
	}
}

func (s *shell) preferencesView(c *ui.Context) {
	a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
	c.SetTheme(&a.theme)
	if c.Shortcut(0, ui.KeyEscape) && s.preferencesWindow != nil {
		s.preferencesWindow.Close()
		return
	}
	var header func()
	if s.preferencesForm == nil {
		header = func() {
			ui.Text(c, string(s.preferencesPage)).FontSize(a.fonts.title).FontWeight(600).Role(ui.RoleHeading).Level(1)
		}
	}
	s.settingsSplit(c, a, preferencesEntries, s.preferencesPage, s.selectPreferencesPage, nil, func(scroll *ui.ScrollState) {
		if s.preferencesForm != nil {
			// The SwiftUI Form draws its own toolbar above the MyGo drag area.
			return
		}
		settingsScroll(c, s.preferencesPage, scroll, false, func() {
			if s.preferencesPage == pageAbout {
				s.aboutSettings(c, a)
			} else {
				s.preferencesFormFallback(c, a)
			}
		})
	}, header)
}
