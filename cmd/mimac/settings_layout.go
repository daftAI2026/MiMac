// [INPUT] Window metrics and per-view scroll state.
// [OUTPUT] Shared page and dialog header material and separator.
// [POS] Workspace layout and scrolling surfaces.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
)

const (
	settingsCardTop          = contentHeaderHeight + settingsPaneTop
	settingsHeaderBlurRadius = 7.5
	settingsHeaderTint       = .66
	settingsHeaderLineLight  = .10
	settingsHeaderLineDark   = .07
	settingsHeaderLineFade   = 8
)

func settingsWindowOptions(title string, view func(*ui.Context)) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title: title, Width: windowWidth, Height: windowHeight, MinWidth: windowMinWidth, MinHeight: windowMinHeight,
		TitleBarStyle:        mygo.TitleBarHidden,
		TrafficLightPosition: &mygo.Point{X: trafficLightInset, Y: trafficLightInset},
		Content:              ui.View(view),
	}
}

// settingsColumns shares equal column widths, spacing and top alignment across
// settings pages. An unmatched item keeps one column instead of stretching.
func settingsColumns(c *ui.Context, contents ...func()) ui.Element {
	return ui.Column(c).FillWidth().MinWidth(0).Gap(spaceLG).Children(func() {
		for row := 0; row < len(contents); row += 2 {
			ui.Row(c).FillWidth().MinWidth(0).Gap(spaceLG).AlignItems(ui.Stretch).Children(func() {
				for column := 0; column < 2; column++ {
					cell := ui.Column(c).Grow(1).Basis(0).MinWidth(0).MinHeight(0).Gap(spaceLG).AlignItems(ui.Stretch)
					if index := row + column; index < len(contents) {
						cell.Children(contents[index])
					}
				}
			})
		}
	})
}

func settingsSection(c *ui.Context, a appearance, title string, first bool, cards ...func()) {
	settingsSectionContent(c, a, title, first, func() {
		settingsColumns(c, cards...).Role(ui.RoleGroup).Label(title + "列表")
	})
}

// The first section heading shares the height and text center of the first
// sidebar item. Heading-free pages align their first card to the item's top.
func settingsSectionContent(c *ui.Context, a appearance, title string, first bool, content func()) {
	gap := spaceSM
	if first {
		gap = 0
	}
	ui.Column(c).FillWidth().MinWidth(0).Gap(gap).Children(func() {
		heading := ui.Box(c).FillWidth().Padding(0, settingsRowInset).Justify(ui.Center)
		if first {
			heading.MinHeight(navigationHeight).Shrink(0)
		}
		heading.Children(func() {
			ui.Text(c, title).FontSize(a.fonts.body).FontWeight(600).Role(ui.RoleHeading).Level(2)
		})
		content()
	})
}

func (s *shell) settingsSplit(c *ui.Context, a appearance, entries []navigationEntry, symbolPointSize float32, selected settingsPage, selectPage func(settingsPage), footer func(), content func(*ui.ScrollState)) {
	ui.Row(c).Fill().Children(func() {
		ui.Column(c).Width(sidebarWidth).Shrink(0).FillHeight().Padding(0, spaceMD, spaceMD, spaceMD).Background(a.theme.Surface).Children(func() {
			ui.Box(c).Height(contentHeaderHeight).FillWidth().Shrink(0).DragWindow()
			ui.Box(c).Height(settingsPaneTop).Shrink(0)
			s.navigationItems(c, a, entries, symbolPointSize, selected, selectPage)
			if footer != nil {
				ui.Box(c).Grow(1)
				footer()
			}
		})
		ui.Box(c).Width(lineWidth).FillHeight().Shrink(0).Background(a.separator)
		pane := ui.Column(c).Key(selected).Grow(1).Basis(0).FillHeight().MinWidth(0)
		scroll := ui.Local(pane, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
		pane.Children(func() {
			content(scroll)
			settingsHeader(c, scroll)
		})
	})
}

func settingsContentInsets(view ui.Element) ui.Element {
	return view.Padding(settingsCardTop, settingsPaneInset, settingsPaneInset)
}

// Keep the viewport at the window edges so content can scroll under the
// toolbar while the scrollbar thumb stays outside it.
func settingsScrollingContent(view ui.Element) ui.Element {
	return settingsContentInsets(view.Fill()).ScrollbarInsets(contentHeaderHeight, 0, 0)
}

func settingsScroll(c *ui.Context, page settingsPage, scroll *ui.ScrollState, content func()) {
	view := settingsScrollingContent(ui.Scroll(c).Key(page).TrackScroll(scroll))
	view.Children(func() {
		ui.Column(c).FillWidth().MinWidth(0).Gap(sectionGap).Children(content)
	})
}

// The backdrop reads the offset at paint time, after MyGo lays out Scroll
// and List. The first frame has no content behind the toolbar.
type settingsHeaderBackdrop struct {
	scroll *ui.ScrollState
}

func (m settingsHeaderBackdrop) PaintMaterial(p *ui.Painter, box ui.Rect, radii [4]float32) {
	bg := p.Theme().Background
	if m.scroll == nil || m.scroll.Y <= 0 || p.Preferences().ReduceTransparency {
		p.FillRadii(box, radii, bg)
		return
	}
	glass.Blur{Radius: settingsHeaderBlurRadius}.PaintMaterial(p, box, radii)
	p.FillRadii(box, radii, bg.Alpha(settingsHeaderTint))
}

func scrollingHeader(c *ui.Context, scroll *ui.ScrollState, height, radius float32) {
	bar := func() ui.Element { return ui.Box(c).Absolute().Top(0).Left(0).Right(0) }
	bar().Height(height).Radius(radius, radius, 0, 0).PassThrough().Material(settingsHeaderBackdrop{scroll: scroll})
	if scroll != nil {
		bar().Top(height).Height(1).PassThrough().Draw(func(p *ui.Painter, bounds ui.Rect) {
			strength := min(max(scroll.Y/settingsHeaderLineFade, 0), 1)
			if strength == 0 || p.Preferences().ReduceTransparency {
				return
			}
			line := ui.RGBA(0, 0, 0, settingsHeaderLineLight)
			if p.Theme().Dark {
				line = ui.RGBA(255, 255, 255, settingsHeaderLineDark)
			}
			bounds.H = max(lineWidth, 1/p.Scale())
			p.Fill(bounds, line.Alpha(strength*lineWidth/bounds.H), 0)
		})
	}
}

func settingsHeader(c *ui.Context, scroll *ui.ScrollState) {
	scrollingHeader(c, scroll, contentHeaderHeight, 0)
	ui.Box(c).Absolute().Top(0).Left(0).Right(0).Height(contentHeaderHeight).DragWindow()
}
