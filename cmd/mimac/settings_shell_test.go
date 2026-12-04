package main

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
)

func TestNavigationSidebarAndInitialPage(t *testing.T) {
	var pages []settingsPage
	for _, entry := range sidebarEntries {
		pages = append(pages, entry.page)
	}
	if want := []settingsPage{pageHistory, pageMappings, pageVoice, pageDevice, pagePlugins}; !slices.Equal(pages, want) {
		t.Errorf("sidebar = %v, want %v", pages, want)
	}
	s := &shell{}
	s.navigate(pageVoice)
	s.navigateHistory(-1)
	if s.page != pageHistory {
		t.Errorf("first page restored by Back = %q", s.page)
	}
}

func TestSettingsWorkspaceEdges(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.historyRows = []historyPanelEntry{{ID: "example", Text: "一条听写记录"}}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	view.Frame()
	saveSettingsEvidence(t, "workspace-history", view)
	first, ok := view.AccessByRole(ui.RoleTab, string(pageHistory))
	if !ok {
		t.Fatal("missing History navigation item")
	}
	brand, ok := view.AccessByRole(ui.RoleButton, "打开设置")
	if !ok {
		t.Fatal("missing MiMac entry")
	}
	if left, right, bottom := brand.Bounds.X, sidebarWidth-brand.Bounds.X-brand.Bounds.W, windowMinHeight-brand.Bounds.Y-brand.Bounds.H; left != spaceMD || right != left || bottom != left {
		t.Errorf("MiMac left, right, bottom insets = %.1f, %.1f, %.1f pt", left, right, bottom)
	}
	assertSettingsCardEdge(t, view, a, windowMinWidth-2*int(settingsPaneInset), first.Bounds.Y)

	for _, page := range []settingsPage{pageDevice, pageVoice, pagePlugins, pageMappings} {
		t.Run(string(page), func(t *testing.T) {
			if page == pageVoice {
				s.tools = []*voiceTool{{name: "示例语音工具", kind: voiceApplication, active: true}}
				s.toolError = "示例状态"
			}
			s.page = page
			view.Frame()
			if page == pageMappings {
				for _, label := range []string{"遥控器预览", "按键设置"} {
					if group, ok := view.AccessByRole(ui.RoleGroup, label); !ok || group.Bounds.Y != first.Bounds.Y {
						t.Fatalf("mapping column %q bounds = %v", label, group.Bounds)
					}
				}
				return
			}
			cardTop := first.Bounds.Y
			title := map[settingsPage]string{pageVoice: "应用语音", pagePlugins: "系统插件"}[page]
			if title != "" {
				assertSettingsHeadingCenter(t, view, title, first.Bounds)
				cardTop += first.Bounds.H
			}
			assertSettingsCardEdge(t, view, a, int(sidebarWidth+2*settingsPaneInset), cardTop)
		})
	}
}

func assertSettingsHeadingCenter(t *testing.T, view *ui.Tester, title string, sidebar ui.Rect) {
	t.Helper()
	heading, ok := view.AccessByRole(ui.RoleHeading, title)
	if !ok || heading.Bounds.Y+heading.Bounds.H/2 != sidebar.Y+sidebar.H/2 {
		t.Fatalf("%q heading center = %.1f pt, sidebar text center = %.1f pt", title,
			heading.Bounds.Y+heading.Bounds.H/2, sidebar.Y+sidebar.H/2)
	}
}

func assertSettingsCardEdge(t *testing.T, view *ui.Tester, a appearance, x int, want float32) {
	t.Helper()
	im := view.Image()
	cardColor := color.RGBA{R: a.theme.Surface.R, G: a.theme.Surface.G, B: a.theme.Surface.B, A: 255}
	firstCardY := -1
	for y := int(contentHeaderHeight); y < im.Bounds().Dy(); y++ {
		if im.At(x, y) == cardColor {
			firstCardY = y
			break
		}
	}
	t.Logf("first card Y = %d pt, expected edge Y = %.1f pt", firstCardY, want)
	if float32(firstCardY) != want {
		t.Fail()
	}
}

func TestBatteryIconSemanticColors(t *testing.T) {
	for _, dark := range []bool{false, true} {
		a := appAppearance(dark, 0)
		green, red := ui.RGB(48, 209, 88), ui.LightTheme().Danger
		if dark {
			red = ui.DarkTheme().Danger
		}
		resolved := 0
		systemGreen := func(appearance bool) (ui.Color, error) {
			if appearance != dark {
				t.Fatal("wrong effective appearance for AppKit green")
			}
			resolved++
			return green, nil
		}
		for _, test := range []struct {
			available bool
			level     int
			want      ui.Color
		}{
			{false, 0, a.theme.TextMuted}, {true, 0, red}, {true, 20, red}, {true, 21, green}, {true, 91, green},
		} {
			if got := batteryIconTint(a, test.available, test.level, systemGreen); got != test.want {
				t.Errorf("dark=%t available=%t level=%d tint=%v, want %v", dark, test.available, test.level, got, test.want)
			}
		}
		if resolved != 2 {
			t.Errorf("green resolver called %d times, want 2", resolved)
		}
	}
}

func TestBatteryWarningUsesDangerSymbol(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{deviceProfiles: []devicePlugin{{
		ReadBattery: func(context.Context) (int, bool) { return 0, false },
	}}}
	s.battery.available, s.battery.percent = true, 20
	red := ui.LightTheme().Danger
	ink := image.NewRGBA(image.Rect(0, 0, 20, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 20; x++ {
			ink.SetRGBA(x, y, color.RGBA{R: red.R, G: red.G, B: red.B, A: 255})
		}
	}
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{
		{name: "battery.25percent", size: settingsIconSize, tint: a.theme.TextMuted}: nil,
		{name: "battery.25percent", size: settingsIconSize, tint: red}:               ui.NewBitmap(ink),
	}
	view := ui.NewTester(func(c *ui.Context) { s.remoteBatteryIndicator(c, a) }, 140, 32)
	if _, ok := view.Access("遥控器电量 20%"); !ok {
		t.Fatal("missing battery value")
	}
	if got := view.Image().At(10, 10); got != ink.At(10, 10) {
		t.Errorf("20%% battery symbol did not use the red danger tint")
	}
}

func TestBatteryLayoutAtMinimumWindow(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		t.Fatal(err)
	}
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			for _, page := range []settingsPage{pageMappings, pageDevice} {
				t.Run(fmt.Sprintf("%s/dark=%t/size=%d", page, dark, size), func(t *testing.T) {
					a := appAppearance(dark, size)
					s := &shell{deviceProfiles: []devicePlugin{{
						Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID, Artwork: xiaomi.Artwork,
						ReadBattery: func(context.Context) (int, bool) { return 0, false },
					}}}
					s.page, s.preferencesState.value.TextSize = page, size
					s.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
					view := ui.NewTesterWith(s.settings, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
					anchor := "遥控器模型"
					if page == pageDevice {
						anchor = "连接"
					}
					before, ok := view.Access(anchor)
					if !ok {
						t.Fatalf("anchor %q missing", anchor)
					}
					placeholder, ok := view.Access("遥控器电量 --%")
					if !ok {
						t.Fatal("battery placeholder missing")
					}
					saveSettingsEvidence(t, fmt.Sprintf("%s-%t-%d-pending", page, dark, size), view)
					s.battery.percent, s.battery.available = 91, true
					view.Frame()
					after, ok := view.Access(anchor)
					if !ok || before.Bounds != after.Bounds {
						t.Errorf("anchor %q moved from %v to %v", anchor, before.Bounds, after.Bounds)
					}
					reading, ok := view.Access("遥控器电量 91%")
					if !ok || reading.Bounds != placeholder.Bounds {
						t.Errorf("battery label moved from %v to %v", placeholder.Bounds, reading.Bounds)
					}
					saveSettingsEvidence(t, fmt.Sprintf("%s-%t-%d-ready", page, dark, size), view)
					for _, level := range []int{20, 0} {
						s.battery.percent = level
						view.Frame()
						low, ok := view.Access(fmt.Sprintf("遥控器电量 %d%%", level))
						if !ok || low.Bounds != placeholder.Bounds {
							t.Errorf("%d%% battery moved from %v to %v", level, placeholder.Bounds, low.Bounds)
						}
					}
					s.battery.percent = 91
					s.navigate(pageHistory)
					view.Frame()
					s.navigateHistory(-1)
					view.Frame()
					if restored, ok := view.Access(anchor); !ok || restored.Bounds != after.Bounds {
						t.Errorf("navigation moved %q from %v to %v", anchor, after.Bounds, restored.Bounds)
					}
					if _, ok := view.Access("遥控器电量 91%"); !ok {
						t.Error("navigation discarded the battery reading")
					}
					reopened := ui.NewTesterWith(s.settings, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
					if restored, ok := reopened.Access(anchor); !ok || restored.Bounds != after.Bounds {
						t.Errorf("reopening moved %q from %v to %v", anchor, after.Bounds, restored.Bounds)
					}
					if _, ok := reopened.Access("遥控器电量 91%"); !ok {
						t.Error("reopened view discarded the battery reading")
					}
				})
			}
		}
	}
}

func headlessSettingsSymbols(dark bool, muted ui.Color) map[symbolKey]*ui.Bitmap {
	cache := map[symbolKey]*ui.Bitmap{{name: "app", dark: dark, size: settingsIconSize}: nil}
	for _, entry := range sidebarEntries {
		cache[symbolKey{name: entry.symbol, dark: dark, size: sidebarIconSize, sidebar: true}] = nil
	}
	for _, entry := range preferencesEntries {
		cache[symbolKey{name: entry.symbol, dark: dark, size: preferencesSymbolPointSize, sidebar: true}] = nil
	}
	for _, name := range []string{"ellipsis", "arrow.up.right", "chevron.up.chevron.down"} {
		cache[symbolKey{name: name, dark: dark, size: accessoryIconSize}] = nil
	}
	for _, tint := range []ui.Color{muted, ui.LightTheme().Danger, ui.DarkTheme().Danger} {
		for _, name := range []string{"battery.0percent", "battery.25percent", "battery.100percent"} {
			cache[symbolKey{name: name, dark: dark, size: settingsIconSize, tint: tint}] = nil
		}
	}
	return cache
}

func saveSettingsEvidence(t *testing.T, name string, view *ui.Tester) {
	t.Helper()
	if dir := os.Getenv("MIMAC_SETTINGS_UI_EVIDENCE"); dir != "" {
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		err = png.Encode(f, view.Image())
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("write screenshot: %v, %v", err, closeErr)
		}
	}
}

func TestSettingsEntryAndSidebarAtMinimumWindow(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				a := appAppearance(dark, size)
				s := &shell{releaseVersion: "1.0"}
				s.page = pageHistory
				s.preferencesHistory.page = pageGeneral
				s.preferencesState.value.TextSize = size
				s.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
				opened := 0
				entry := ui.NewTesterWith(func(c *ui.Context) {
					s.settingsEntry(c, a, func() { opened++ })
				}, int(sidebarWidth), int(navigationHeight), ui.TesterOptions{Dark: dark})
				button, ok := entry.AccessByRole(ui.RoleButton, "打开设置")
				if !ok {
					t.Fatal("settings entry has no accessible button")
				}
				entry.ClickAt(button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2)
				if opened != 1 {
					t.Fatalf("settings entry opened %d times", opened)
				}
				view := ui.NewTesterWith(s.preferencesView, preferencesWidth, preferencesMinHeight, ui.TesterOptions{Dark: dark})
				click := func(page settingsPage) {
					t.Helper()
					row, ok := view.AccessByRole(ui.RoleTab, string(page))
					if !ok || row.Bounds.Y < contentHeaderHeight || row.Bounds.X+row.Bounds.W > sidebarWidth {
						t.Fatalf("row %q outside the sidebar: %v", page, row.Bounds)
					}
					view.ClickAt(row.Bounds.X+row.Bounds.W/2, row.Bounds.Y+row.Bounds.H/2)
					view.Frame()
					selected, ok := view.AccessByRole(ui.RoleTab, string(page))
					if !ok || !selected.Selected {
						t.Fatalf("%q is missing its accessible selected state", page)
					}
					if s.preferencesHistory.page != page || s.page != pageHistory || len(s.backPages) != 0 {
						t.Fatalf("switching %q changed workspace navigation or did not activate the page", page)
					}
				}
				saveSettingsEvidence(t, fmt.Sprintf("preferences-initial-%t-%d", dark, size), view)
				click(pageAbout)
				assertSettingsCardEdge(t, view, a, int(sidebarWidth+2*settingsPaneInset), settingsCardTop)
				if !view.HasText("版本 1.0") {
					t.Fatal("About page did not render the existing About view")
				}
				saveSettingsEvidence(t, fmt.Sprintf("about-%t-%d", dark, size), view)
				click(pageDictation)
				click(pagePermissions)
				click(pageGeneral)
				if view.HasText("版本 1.0") {
					t.Fatal("About content remained after switching to General")
				}
			})
		}
	}
}

func TestSettingsMenuUsesNativeCommandComma(t *testing.T) {
	menu := (&shell{}).applicationMenu()
	for _, item := range menu.Items()[0].Submenu {
		if item.Label == "设置…" && item.Accelerator == "Cmd+," && item.Click != nil {
			return
		}
	}
	t.Fatal("native application menu has no Settings command with Cmd+,")
}

func TestSettingsScrollTransitionUsesSharedHeaderAndInsets(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprintf("dark=%t", dark), func(t *testing.T) {
			a := appAppearance(dark, 0)
			base, stripe := ui.RGB(100, 100, 100), ui.RGB(25, 25, 25)
			var scroll ui.ScrollState
			view := ui.NewTesterWith(func(c *ui.Context) {
				c.SetTheme(&a.theme)
				ui.Box(c).Fill().Children(func() {
					settingsScroll(c, pageDevice, &scroll, func() {
						ui.Box(c).FillWidth().Height(900).Background(base).Role(ui.RoleGroup).Label("Scrolling content").
							Draw(func(p *ui.Painter, bounds ui.Rect) {
								for x := bounds.X + 100; x < bounds.X+200; x += 8 {
									p.Fill(ui.Rect{X: x, Y: bounds.Y, W: 4, H: bounds.H}, stripe, 0)
								}
							})
					})
					settingsHeader(c, &scroll)
				})
			}, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
			view.SetScale(2)
			before, ok := view.Access("Scrolling content")
			if !ok || before.Bounds.Y != settingsCardTop || before.Bounds.X != settingsPaneInset {
				t.Fatalf("initial content insets = %v", before.Bounds)
			}
			bg := color.RGBA{R: a.theme.Background.R, G: a.theme.Background.G, B: a.theme.Background.B, A: 255}
			if pixel := view.Image().At(120, 2*int(contentHeaderHeight)); pixel != bg {
				t.Errorf("initial toolbar edge = %v, want themed background %v", pixel, bg)
			}

			view.Scroll(120, 160, 0, 140)
			saveSettingsEvidence(t, fmt.Sprintf("scroll-edge-%t", dark), view)
			im := view.Image()
			channel := func(x, pixelY int) int {
				r, _, _, _ := im.At(2*x, pixelY).RGBA()
				return int(r >> 8)
			}
			mixed := int(float32(bg.R)*.66 + float32(base.R)*.34 + .5)
			for _, y := range []int{0, 40, 80, 103} {
				if got := channel(60, y); got < mixed-3 || got > mixed+3 {
					t.Errorf("2x pixel row %d flat tint = %d, want %d", y, got, mixed)
				}
				if contrast := channel(150, y) - channel(146, y); contrast < -6 || contrast > 6 {
					t.Errorf("2x pixel row %d high-frequency contrast %d remained under toolbar", y, contrast)
				}
			}
			wantLine := 90
			if dark {
				wantLine = 111
			}
			line, body := channel(60, 104), channel(60, 105)
			if line < wantLine-1 || line > wantLine+1 || body != int(base.R) {
				t.Errorf("line/body at 2x rows 104/105 = %d/%d, want %d/%d", line, body, wantLine, base.R)
			}
			if contrast := channel(150, 105) - channel(146, 105); contrast != int(base.R)-int(stripe.R) {
				t.Errorf("content at 2x row 105 lost its sharp detail: contrast=%d", contrast)
			}
			t.Logf("2x toolbar 0–103, edge row 104 (%d), sharp body row 105 (%d)", line, body)

			view.SetPreferences(ui.Preferences{ReduceTransparency: true})
			im = view.Image()
			saveSettingsEvidence(t, fmt.Sprintf("scroll-edge-opaque-%t", dark), view)
			for _, y := range []int{0, 40, 80, 103} {
				if got := im.At(292, y); got != bg {
					t.Errorf("reduce transparency y=%d = %v, want %v", y, got, bg)
				}
			}
			if got := channel(60, 104); got != int(base.R) {
				t.Errorf("reduce transparency should end at 52 pt: y=52 = %d", got)
			}
		})
	}
}

func TestSettingsVirtualHistoryScrollOwnsToolbarEdge(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	for i := range 50 {
		s.historyRows = append(s.historyRows, historyPanelEntry{ID: fmt.Sprint(i), Text: "滚动记录"})
	}
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	view.SetScale(2)
	x, y := 2*int(sidebarWidth+10), 2*int(contentHeaderHeight)
	start := view.Image().At(x, y)
	view.Scroll(600, 300, 0, 160)
	scrolled := view.Image().At(x, y)
	if scrolled == start {
		t.Fatal("scrolling the virtualized history list did not show the toolbar edge")
	}
	view.Scroll(600, 300, 0, -160)
	if returned := view.Image().At(x, y); returned != start {
		t.Errorf("returning to the start left a toolbar edge: %v", returned)
	}
}

func TestSettingsPreferencesHeaderUsesWorkspaceGeometry(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{preferencesHistory: pageHistoryStack{page: pageAbout}}
	s.historyRows = []historyPanelEntry{{ID: "example", Text: "一条听写记录"}}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	workspace := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	preferences := ui.NewTester(s.preferencesView, preferencesWidth, preferencesMinHeight)

	for _, test := range []struct {
		view  *ui.Tester
		page  settingsPage
		first settingsPage
	}{
		{workspace, pageHistory, pageHistory},
		{preferences, pageAbout, pageGeneral},
	} {
		first, ok := test.view.AccessByRole(ui.RoleTab, string(test.first))
		if !ok || first.Bounds.Y != 72 {
			t.Errorf("%s sidebar first row Y = %.1f pt, want 72 pt", test.page, first.Bounds.Y)
		}
		assertSettingsCardEdge(t, test.view, a, int(sidebarWidth+2*settingsPaneInset), 72)
		// The title belongs to the native toolbar in both windows. A title
		// painted by the MyGo pane bypasses the shared native alignment.
		if title, ok := test.view.AccessByRole(ui.RoleHeading, string(test.page)); ok && title.Bounds.Y < 52 {
			t.Errorf("%s pane duplicates the native title at %v", test.page, title.Bounds)
		}
	}
}
