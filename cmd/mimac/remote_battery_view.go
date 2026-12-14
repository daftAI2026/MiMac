// [INPUT] Selected device battery capability and last confirmed percentage.
// [OUTPUT] A stable-width battery indicator for Mapping or the device guide.
// [POS] Workspace device battery rendering. Update CLAUDE.md with this contract.
package main

import (
	"strconv"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/platform/statuscolor"
)

func (s *shell) remoteBatteryIndicator(c *ui.Context, a appearance, valueAlignment ui.Align) {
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
	// Native color resolution uses the MyGo main loop of the workspace.
	var resolveGreen func(bool) (ui.Color, error)
	if s.window != nil {
		resolveGreen = statuscolor.SystemGreen
	}
	tint := batteryIconTint(a, s.battery.available, s.battery.percent, resolveGreen)
	symbol := "battery." + strconv.Itoa(fill) + "percent"
	valueWidth, _ := c.MeasureText(0, ui.Span{Text: "100%", Font: a.theme.Font, Size: a.fonts.caption})
	ui.Row(c).Height(settingsIconSize).Shrink(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
		ui.Box(c).Size(settingsIconSize, settingsIconSize).Shrink(0).Children(func() {
			if icon := s.symbolBitmap(symbolKey{name: symbol, size: settingsIconSize, dark: a.theme.Dark, tint: tint}); icon != nil {
				ui.Image(c, icon).Fill().Fit(ui.Contain)
			}
		})
		ui.Text(c, value).Width(valueWidth).TextAlign(valueAlignment).SingleLine().FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Label("遥控器电量 " + value)
	})
}

func batteryIconTint(a appearance, available bool, level int, green func(bool) (ui.Color, error)) ui.Color {
	if available {
		if level <= 20 {
			// The workspace's general error text is monochrome. Use the
			// underlying MyGo danger role for this warning icon.
			if a.theme.Dark {
				return ui.DarkTheme().Danger
			}
			return ui.LightTheme().Danger
		}
		if green != nil {
			if color, err := green(a.theme.Dark); err == nil {
				return color
			}
		}
	}
	return a.theme.TextMuted
}
