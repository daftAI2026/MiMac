package main

import "github.com/egoist/mygo/ui"

const settingsCardTop = contentHeaderHeight + settingsPaneTop

// settingsColumns shares equal column widths, spacing and top alignment across
// settings pages. An unmatched item keeps one column instead of stretching.
func settingsColumns(c *ui.Context, contents ...func()) ui.Element {
	return ui.Column(c).FillWidth().MinWidth(0).Gap(sectionGap).Children(func() {
		for row := 0; row < len(contents); row += 2 {
			ui.Row(c).FillWidth().MinWidth(0).Gap(sectionGap).AlignItems(ui.Start).Children(func() {
				for column := 0; column < 2; column++ {
					cell := ui.Column(c).Grow(1).Basis(0).MinWidth(0).Gap(sectionGap)
					if index := row + column; index < len(contents) {
						cell.Children(contents[index])
					}
				}
			})
		}
	})
}

// The leading heading uses the gap between the toolbar and the first card.
// Subsequent headings keep their regular spacing in the scroll content.
func settingsSection(c *ui.Context, a appearance, title string, first bool, cards ...func()) {
	gap := spaceSM
	if first {
		gap = 0
	}
	ui.Column(c).FillWidth().MinWidth(0).Gap(gap).Children(func() {
		heading := ui.Box(c).FillWidth().Padding(0, settingsRowInset).Justify(ui.Center)
		if first {
			heading.Height(settingsPaneTop).Shrink(0)
		}
		heading.Children(func() {
			ui.Text(c, title).FontSize(a.fonts.body).FontWeight(600).Role(ui.RoleHeading).Level(2)
		})
		settingsColumns(c, cards...).Role(ui.RoleGroup).Label(title + "列表")
	})
}
