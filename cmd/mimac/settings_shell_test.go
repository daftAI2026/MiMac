// [INPUT] Fake device and permission snapshots, workspace and settings navigation.
// [OUTPUT] Workspace control and recovery regressions.
// [POS] Host settings shell tests.
package main

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/testutil"
)

func TestNavigationSidebarAndInitialPage(t *testing.T) {
	var pages []settingsPage
	for _, entry := range sidebarEntries {
		pages = append(pages, entry.page)
	}
	if want := []settingsPage{pageHistory, pageMappings, pagePlugins, pageGeneral}; !slices.Equal(pages, want) {
		t.Fatalf("sidebar = %v, want %v", pages, want)
	}
	if initialWorkspacePage != pageMappings {
		t.Fatalf("initial workspace page = %q, want %q", initialWorkspacePage, pageMappings)
	}
}

func TestSettingsWorkspaceEdgesAndAboutFooter(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{page: pageHistory, releaseVersion: "1.0"}
	s.historyRows = []historyPanelEntry{{ID: "example", Text: "一条听写记录"}}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	view.Frame()
	saveSettingsEvidence(t, "workspace-history", view)

	first, ok := view.AccessByRole(ui.RoleTab, string(pageHistory))
	if !ok {
		t.Fatal("missing History navigation item")
	}
	brand, ok := view.AccessByRole(ui.RoleButton, "关于 MiMac")
	if !ok {
		t.Fatal("missing About footer entry")
	}
	if left, right, bottom := brand.Bounds.X, sidebarWidth-brand.Bounds.X-brand.Bounds.W, windowMinHeight-brand.Bounds.Y-brand.Bounds.H; left != spaceMD || right != left || bottom != left {
		t.Errorf("MiMac left, right, bottom insets = %.1f, %.1f, %.1f pt", left, right, bottom)
	}
	assertHistoryGroupEdge(t, view, a, windowMinWidth-2*int(settingsPaneInset), first.Bounds.Y)

	s.page = pageMappings
	view.Frame()
	for _, label := range []string{"遥控器预览", "按键设置"} {
		if group, ok := view.AccessByRole(ui.RoleGroup, label); !ok || group.Bounds.Y != first.Bounds.Y {
			t.Fatalf("mapping column %q bounds = %v", label, group.Bounds)
		}
	}

	s.page = pageAbout
	view.Frame()
	if _, ok := view.AccessByRole(ui.RoleButton, "关于 MiMac"); !ok || !view.HasText("版本 1.0") {
		t.Fatal("About view did not reuse the existing release information")
	}
	if selected, ok := view.AccessByRole(ui.RoleTab, string(pageHistory)); !ok || selected.Bounds != first.Bounds {
		t.Fatal("navigating to About changed the shared sidebar geometry")
	}
}

func assertHistoryGroupEdge(t *testing.T, view *ui.Tester, a appearance, x int, want float32) {
	t.Helper()
	heading, ok := view.Find(historyDateLabel(time.Time{}, view.Now()))
	if !ok || heading.Y != want {
		t.Fatalf("first history heading = %+v, want Y %.1f", heading, want)
	}
	want = float32(math.Round(float64(heading.Y + heading.H + spaceSM)))
	im := view.Image()
	cardColor := color.RGBA{R: a.theme.Surface.R, G: a.theme.Surface.G, B: a.theme.Surface.B, A: 255}
	firstCardY := -1
	for y := int(contentHeaderHeight); y < im.Bounds().Dy(); y++ {
		if im.At(x, y) == cardColor {
			firstCardY = y
			break
		}
	}
	if float32(firstCardY) != want {
		t.Fatalf("first card Y = %d pt, want %.1f pt", firstCardY, want)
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
	view := ui.NewTester(func(c *ui.Context) { s.remoteBatteryIndicator(c, a, ui.Start) }, 140, 32)
	if _, ok := view.Access("遥控器电量 20%"); !ok {
		t.Fatal("missing battery value")
	}
	if got := view.Image().At(10, 10); got != ink.At(10, 10) {
		t.Errorf("20%% battery symbol did not use the red danger tint")
	}
}

func TestBatteryLayoutAtMinimumWindow(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				a := appAppearance(dark, size)
				s := &shell{deviceProfiles: []devicePlugin{{
					Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID, Artwork: xiaomi.Artwork,
					ReadBattery: func(context.Context) (int, bool) { return 0, false },
				}}}
				s.page, s.preferencesState.value.TextSize = pageMappings, size
				s.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
				view := ui.NewTesterWith(s.settings, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
				if _, ok := view.Access("连接"); ok || view.HasText("连接指引…") {
					t.Fatal("mapping preview contains a persistent device connection row")
				}
				anchor := "遥控器模型"
				before, ok := view.Access(anchor)
				if !ok {
					t.Fatalf("anchor %q missing", anchor)
				}
				placeholder, ok := view.Access("遥控器电量 --%")
				if !ok {
					t.Fatal("battery placeholder missing")
				}
				saveSettingsEvidence(t, fmt.Sprintf("mapping-%t-%d-pending", dark, size), view)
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
				saveSettingsEvidence(t, fmt.Sprintf("mapping-%t-%d-ready", dark, size), view)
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

func headlessSettingsSymbols(dark bool, muted ui.Color) map[symbolKey]*ui.Bitmap {
	cache := map[symbolKey]*ui.Bitmap{{name: "app", dark: dark, size: settingsIconSize}: nil}
	for _, entry := range sidebarEntries {
		cache[symbolKey{name: entry.symbol, dark: dark, size: sidebarIconSize, sidebar: true}] = nil
	}
	for _, name := range []string{"text.bubble", "ellipsis", "arrow.up.right", "chevron.right", "chevron.down", "doc.text", "chevron.up.chevron.down", "waveform", "apple.logo", "externaldrive", "gearshape", "info.circle"} {
		cache[symbolKey{name: name, dark: dark, size: accessoryIconSize}] = nil
		cache[symbolKey{name: name, dark: dark, size: settingsIconSize}] = nil
	}
	for _, name := range []string{"eye", "eye.slash"} {
		cache[symbolKey{name: name, dark: dark, size: credentialEyeSize, tint: muted}] = nil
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
		testutil.NoError(t, err)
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
				s := &shell{releaseVersion: "1.0", page: pageAbout}
				s.preferencesState.value.TextSize = size
				s.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
				view := ui.NewTesterWith(s.settings, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
				for _, page := range []settingsPage{pageHistory, pageMappings, pagePlugins, pageGeneral} {
					row, ok := view.AccessByRole(ui.RoleTab, string(page))
					if !ok || row.Bounds.Y < contentHeaderHeight || row.Bounds.X+row.Bounds.W > sidebarWidth {
						t.Fatalf("row %q outside the sidebar: %v", page, row.Bounds)
					}
				}
				_, ok := view.AccessByRole(ui.RoleButton, "关于 MiMac")
				if !ok || !view.HasText("版本 1.0") {
					t.Fatal("About page did not render the existing About view")
				}
				saveSettingsEvidence(t, fmt.Sprintf("about-%t-%d", dark, size), view)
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
					settingsScroll(c, pageMappings, &scroll, func() {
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
	s := &shell{page: pageHistory}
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

func TestAboutSharesWorkspaceSidebarGeometry(t *testing.T) {
	a := appAppearance(false, 0)
	s := &shell{page: pageHistory, releaseVersion: "1.0"}
	s.historyRows = []historyPanelEntry{{ID: "example", Text: "一条听写记录"}}
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	history, ok := view.AccessByRole(ui.RoleTab, string(pageHistory))
	if !ok || history.Bounds.Y != 72 {
		t.Fatalf("workspace first row Y = %.1f pt, want 72 pt", history.Bounds.Y)
	}
	assertHistoryGroupEdge(t, view, a, int(sidebarWidth+2*settingsPaneInset), 72)
	s.navigate(pageAbout)
	view.Frame()
	if _, ok := view.AccessByRole(ui.RoleButton, "关于 MiMac"); !ok || s.page != pageAbout || !view.HasText("版本 1.0") {
		t.Fatal("About was not shown in the shared workspace")
	}
	if first, ok := view.AccessByRole(ui.RoleTab, string(pageHistory)); !ok || first.Bounds != history.Bounds {
		t.Fatal("About page changed the workspace sidebar layout")
	}
}

func TestSettingsMenuSeparatesPermissionGuideCloseFromNativeClose(t *testing.T) {
	s := &shell{}
	menu := s.applicationMenu()
	window, guide := menu.ItemByID("close-window"), menu.ItemByID("close-permission-guide")
	if window == nil || window.Role != mygo.RoleClose || guide == nil || guide.Role != "" || guide.Click == nil {
		t.Fatal("expected a native window command and a separate guide command")
	}
	check := func(active, hidden *mygo.MenuItem) {
		t.Helper()
		if !active.IsVisible() || hidden.IsVisible() || active.Accelerator != "CmdOrCtrl+W" || hidden.Accelerator != "" {
			t.Fatalf("expected only %q to own Close, bindings %q / %q", active.ID, active.Accelerator, hidden.Accelerator)
		}
	}
	check(window, guide)
	s.setPermissionGuideCloseMenu(menu, true)
	check(guide, window)
	s.setPermissionGuideCloseMenu(menu, false)
	s.setPermissionGuideCloseMenu(menu, false)
	check(window, guide)

	s.recorderAccelerators = map[*mygo.MenuItem]string{window: window.Accelerator}
	window.SetAccelerator("")
	s.setPermissionGuideCloseMenu(menu, true)
	if guide.Accelerator != "" || window.Accelerator != "" {
		t.Fatal("showing the panel stole the recorder's shortcut")
	}
	s.syncRecorderAccelerators()
	check(guide, window)
}
