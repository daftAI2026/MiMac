package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const preferencesWindowWidth = windowWidth - int(sidebarWidth)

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
	s.preferencesPage = page
	if s.preferencesWindow == nil {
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
			s.closeGeneralControls()
			s.preferencesWindow = nil
			s.socialIcons = nil
			if s.onboarding.window == nil && s.guideWindow == nil {
				s.appIcon = nil
			}
			s.aboutError = ""
		})
	}
	if page == pageGeneral {
		s.preferencesState.loginLoaded = false
	}
	s.syncGeneralControls()
	s.preferencesWindow.Invalidate()
	s.preferencesWindow.Show()
}

func (s *shell) preferencesView(c *ui.Context) {
	a := appAppearance(c.Theme().Dark, s.preferencesState.value.TextSize)
	c.SetTheme(&a.theme)
	if c.Shortcut(0, ui.KeyEscape) && s.preferencesWindow != nil {
		s.preferencesWindow.Close()
		return
	}
	ui.Box(c).Fill().Children(func() {
		settingsScroll(c, s.preferencesPage, func() {
			if s.preferencesPage == pageAbout {
				s.aboutSettings(c, a)
			} else {
				s.generalSettings(c, a)
			}
		})
		settingsHeader(c, a, func() {
			s.preferencesTabs(c, a)
		})
	})
}

func (s *shell) preferencesTabs(c *ui.Context, a appearance) {
	ui.Row(c).Role(ui.RoleTabList).Label("设置分页").Gap(spaceXS).Children(func() {
		for _, page := range []settingsPage{pageGeneral, pageAbout} {
			selected := s.preferencesPage == page
			tab := styleAppButton(ui.ButtonBase(c), a, false).Label(string(page)).Role(ui.RoleTab).AccessSelected(selected)
			if selected && !tab.Pressed() {
				tab.Background(a.theme.SurfacePressed)
			}
			tab.Children(func() {
				ui.Text(c, string(page)).FontSize(a.fonts.body)
			})
			if tab.Clicked() && !selected {
				s.preferencesPage = page
				s.syncGeneralControls()
				c.Invalidate()
			}
		}
	})
}
