package main

import (
	"context"
	"fmt"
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
	cache := map[symbolKey]*ui.Bitmap{}
	for _, entry := range sidebarEntries {
		cache[symbolKey{name: entry.symbol, dark: dark, size: sidebarIconSize, sidebar: true}] = nil
	}
	for _, name := range []string{"ellipsis", "arrow.up.right", "chevron.up.chevron.down"} {
		cache[symbolKey{name: name, dark: dark, size: accessoryIconSize}] = nil
	}
	for _, name := range []string{"battery.0percent", "battery.100percent"} {
		cache[symbolKey{name: name, dark: dark, size: settingsIconSize, tint: muted}] = nil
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

func TestSettingsEntryAndTabsAtMinimumWindow(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				a := appAppearance(dark, size)
				s := &shell{releaseVersion: "1.0"}
				s.page = pageHistory
				s.preferencesPage = pageGeneral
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
				view := ui.NewTesterWith(s.preferencesView, preferencesWindowWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
				click := func(page settingsPage) {
					t.Helper()
					tab, ok := view.AccessByRole(ui.RoleTab, string(page))
					if !ok || tab.Bounds.Y < 0 || tab.Bounds.Y+tab.Bounds.H > contentHeaderHeight-settingsScrollEdgeHeight {
						t.Fatalf("tab %q outside the header controls: %v", page, tab.Bounds)
					}
					view.ClickAt(tab.Bounds.X+tab.Bounds.W/2, tab.Bounds.Y+tab.Bounds.H/2)
					if s.preferencesPage != page || s.page != pageHistory || len(s.backPages) != 0 {
						t.Fatalf("switching %q changed workspace navigation or did not activate the tab", page)
					}
				}
				click(pageAbout)
				if !view.HasText("版本 1.0") {
					t.Fatal("About tab did not render the existing About view")
				}
				saveSettingsEvidence(t, fmt.Sprintf("about-%t-%d", dark, size), view)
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
		a := appAppearance(dark, 0)
		view := ui.NewTesterWith(func(c *ui.Context) {
			c.SetTheme(&a.theme)
			ui.Box(c).Fill().Children(func() {
				settingsScroll(c, pageDevice, func() {
					ui.Box(c).FillWidth().Height(900).Background(ui.RGB(100, 100, 100)).Role(ui.RoleGroup).Label("Scrolling content")
				})
				settingsHeader(c, a, nil)
			})
		}, windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
		before, ok := view.Access("Scrolling content")
		if !ok || before.Bounds.Y != contentHeaderHeight+settingsPaneTop || before.Bounds.X != settingsPaneInset {
			t.Fatalf("initial content insets = %v", before.Bounds)
		}
		view.Scroll(120, 160, 0, 140)
		im := view.Image()
		x := int(settingsPaneInset + spaceLG)
		y := int(contentHeaderHeight - settingsScrollEdgeHeight)
		solid, edgeStart, edgeEnd := im.At(x, y-1), im.At(x, y), im.At(x, y+int(settingsScrollEdgeHeight)-1)
		body := im.At(x, int(contentHeaderHeight)+1)
		if solid == edgeStart || edgeStart == edgeEnd || edgeEnd == body {
			t.Fatalf("scrolling content does not fade under the short header edge: %v, %v, %v, %v", solid, edgeStart, edgeEnd, body)
		}
		saveSettingsEvidence(t, fmt.Sprintf("scroll-edge-%t", dark), view)
	}
}
