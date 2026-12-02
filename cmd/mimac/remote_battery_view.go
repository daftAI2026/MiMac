package main

import (
	"strconv"

	"github.com/egoist/mygo/ui"
)

func (s *shell) remoteBatteryIndicator(c *ui.Context, a appearance) {
	if s.activeDevicePlugin().ReadBattery == nil {
		return
	}
	value, fill := "--%", 0
	if s.battery.available {
		level := s.battery.percent
		value = strconv.Itoa(level) + "%"
		// SF Symbols supplies five fill levels. The adjacent number
		// preserves the exact reading, including a reported zero.
		fill = (level + 12) / 25 * 25
	}
	symbol := "battery." + strconv.Itoa(fill) + "percent"
	valueWidth, _ := c.MeasureText(0, ui.Span{Text: "100%", Font: a.theme.Font, Size: a.fonts.caption})
	ui.Row(c).Height(settingsIconSize).Shrink(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
		ui.Box(c).Size(settingsIconSize, settingsIconSize).Shrink(0).Children(func() {
			if icon := s.symbolBitmap(symbolKey{name: symbol, size: settingsIconSize, dark: a.theme.Dark, tint: a.theme.TextMuted}); icon != nil {
				ui.Image(c, icon).Fill().Fit(ui.Contain)
			}
		})
		ui.Text(c, value).Width(valueWidth).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Label("遥控器电量 " + value)
	})
}
