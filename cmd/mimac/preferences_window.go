package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	preferencesWidth     = 740
	preferencesHeight    = 625
	preferencesMinHeight = 470
)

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
		page = s.preferencesHistory.page
		if page == "" {
			page = pageGeneral
		}
	}
	if s.preferencesWindow == nil {
		options := settingsWindowOptions(mygo.App.Name()+" 设置", s.preferencesView)
		options.Width, options.Height = preferencesWidth, preferencesHeight
		options.MinWidth, options.MinHeight = preferencesWidth, preferencesMinHeight
		options.Hidden, options.DisableMinimize, options.DisableMaximize = true, true, true
		s.preferencesWindow = mygo.NewWindow(options)
		s.preferencesNavigation = s.attachNavigation(s.preferencesWindow, s.navigatePreferencesHistory)
		s.preferencesWindow.OnClosed(func() {
			s.closePreferencesForm()
			s.closePreferencesNavigation()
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
	s.preferencesHistory.selectPage(page)
	s.preferencesPageChanged()
}

func (s *shell) navigatePreferencesHistory(delta int) {
	if s.preferencesHistory.move(delta) {
		s.preferencesPageChanged()
	}
}

func (s *shell) preferencesPageChanged() {
	if s.preferencesHistory.page == pageGeneral {
		s.preferencesState.loginLoaded = false
	}
	s.syncNavigation()
	s.syncPreferencesForm()
	if s.preferencesWindow != nil {
		s.preferencesWindow.Invalidate()
	}
}

func (s *shell) closePreferencesNavigation() {
	if s.preferencesNavigation != nil {
		s.preferencesNavigation.Close()
		s.preferencesNavigation = nil
	}
}

func (s *shell) preferencesView(c *ui.Context) {
	a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
	c.SetTheme(&a.theme)
	if c.Shortcut(0, ui.KeyEscape) && s.preferencesWindow != nil {
		s.preferencesWindow.Close()
		return
	}
	page := s.preferencesHistory.page
	s.settingsSplit(c, a, preferencesEntries, preferencesSymbolPointSize, page, s.selectPreferencesPage, nil, func(scroll *ui.ScrollState) {
		if s.preferencesForm != nil {
			return
		}
		settingsScroll(c, page, scroll, func() {
			if page == pageAbout {
				s.aboutSettings(c, a)
			} else {
				s.preferencesFormFallback(c, a)
			}
		})
	})
}
