package main

import (
	"strconv"

	"github.com/egoist/mygo/ui"
)

func (s *shell) remoteBatteryIndicator(c *ui.Context, a appearance) {
	level := s.battery.percent
	if !s.battery.available {
		return
	}

	value := strconv.Itoa(level) + "%"
	// SF Symbols supplies five fill levels. The adjacent number preserves the
	// exact reading, including a reported zero.
	fill := (level + 12) / 25 * 25
	symbol := "battery." + strconv.Itoa(fill) + "percent"
	ui.Row(c).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
		if icon := s.symbolBitmap(symbolKey{name: symbol, size: settingsIconSize, dark: a.theme.Dark, tint: a.theme.TextMuted}); icon != nil {
			ui.Image(c, icon).Size(settingsIconSize, settingsIconSize).Fit(ui.Contain).Shrink(0)
		}
		ui.Text(c, value).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Label("遥控器电量 " + value)
	})
}
