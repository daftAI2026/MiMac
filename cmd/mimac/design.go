// [INPUT] Theme, type scale and shared UI measurements.
// [OUTPUT] Shared dialog sections, settings rows, inline credential controls, capsule badges and layout tokens.
// [POS] Host visual design components.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	textCaption             float32 = 12
	textBody                float32 = 13
	textTitle               float32 = 16
	lineWidth               float32 = 0.5
	modelSelectionLine      float32 = 0.5
	windowInset             float32 = 24
	modalWidth              float32 = 520
	modalHeaderHeight       float32 = 56
	modalFooterInset        float32 = 12
	settingsPaneInset       float32 = 20
	settingsPaneTop         float32 = 20
	settingsRowInset        float32 = 10
	settingsRowHeight       float32 = 38
	settingsRowPadding      float32 = 7
	settingsGroupRadius     float32 = 12
	pluginCardHeight        float32 = 76
	settingsIconSize        float32 = 20
	accessoryIconSize       float32 = 12
	credentialInputMinWidth float32 = 128
	credentialEyeSize       float32 = 16
	toolbarInset            float32 = 8
	scrollGutter            float32 = 12
	spaceXS                 float32 = 4
	spaceSM                 float32 = 8
	spaceMD                 float32 = 12
	spaceLG                 float32 = 16
	sectionGap              float32 = 20
	settingsSectionGap      float32 = 32
	controlInset            float32 = 3
	controlHeight           float32 = 24
	controlRadius           float32 = 5
	sidebarWidth            float32 = 184
	contentHeaderHeight     float32 = 52
	navigationHeight        float32 = 36
	navigationWidth         float32 = 76
	labelColumnWidth        float32 = 104
	mappingChoiceWidth      float32 = 128
	mappingDefaultWidth     float32 = 80
	mappingMenuWidth        float32 = 24
	mappingListRatio        float32 = 1.6
	mappingRowGap           float32 = 2
	mappingReferenceRows            = 13
	modelMaxWidth           float32 = 120
	modelMaxHeight          float32 = 400
	windowWidth                     = 900
	windowHeight                    = 660
	windowMinWidth                  = windowWidth
	windowMinHeight                 = windowHeight
	trafficLightInset               = 20
	sidebarItemInset        float32 = 7
	sidebarLabelGap         float32 = 3
	sidebarIconSize         float32 = 18
	sidebarSymbolWeight     float32 = 0.23
)

func mappingReferenceFrameHeight(captionSize, rowHeight float32) float32 {
	headerHeight := mappingHeaderHeight(captionSize)
	rowsHeight := float32(mappingReferenceRows)*rowHeight + float32(mappingReferenceRows-1)*mappingRowGap
	return headerHeight + spaceSM + rowsHeight
}

func mappingRowHeight(c *ui.Context, a appearance) float32 {
	_, height := c.MeasureText(0, ui.Span{Text: "语音 Ag", Font: a.theme.Font, Size: a.fonts.body})
	buttonHeight := max(controlHeight, float32(math.Ceil(float64(height+2*controlInset+2*lineWidth))))
	return max(settingsRowHeight, buttonHeight+2*settingsRowPadding)
}

func mappingHeaderHeight(captionSize float32) float32 {
	return captionSize + spaceXS
}

// Selection feedback is visual only. MyGo retargets interrupted transitions,
// stops requesting frames when settled, and honors macOS Reduce Motion.
var selectionMotion = ui.Animation{Duration: 250 * time.Millisecond, Ease: ui.EaseOut}

// Read once when the host starts. Native and MyGo content share this baseline.
var systemTextSize = textBody

// Device artwork keeps its own lighting in both app appearances.
var modelHighlight = ui.Hex("#ffffff")

type statusTone uint8

const (
	toneNeutral statusTone = iota
	toneActive
	toneWarning
	toneError
)

// The palette extends MiMac's existing neutral light/dark appearance. Roles,
// rather than individual views, own colors. State colors accompany text.
type appearance struct {
	accessoryPressed                                       ui.Color
	fonts                                                  fontSizes
	theme                                                  ui.Theme
	separator                                              ui.Color
	disabled                                               ui.Color
	recordingWarning, recordingWarningSurface, copySuccess ui.Color
}

type fontSizes struct{ caption, body, title float32 }

func textStyles(size int) fontSizes {
	base := max(12, systemTextSize)
	switch size {
	case -1:
		return fontSizes{max(12, base-1), max(12, base-1), base + 2}
	case 1:
		return fontSizes{base + 1, base + 2, base + 5}
	default:
		return fontSizes{max(12, base-1), base, base + 3}
	}
}

func appAppearance(dark bool, textSize int) appearance {
	t := *ui.LightTheme()
	a := appearance{separator: ui.Hex("#e4e4e7"), disabled: ui.Hex("#71717a")}
	t.Background, t.Text, t.TextMuted = ui.Hex("#ffffff"), ui.Hex("#18181b"), ui.Hex("#71717a")
	t.Surface, t.SurfaceHover, t.SurfacePressed = ui.Hex("#f4f4f5"), ui.Hex("#e4e4e7"), ui.Hex("#d4d4d8")
	t.Border = ui.Hex("#d4d4d8")
	a.accessoryPressed = ui.Hex("#a1a1aa")
	a.recordingWarning, a.recordingWarningSurface, a.copySuccess = ui.Hex("#b91c1c"), ui.Hex("#fee2e2"), ui.Hex("#15803d")
	t.Accent, t.AccentHover, t.AccentPressed = t.Text, ui.Hex("#3f3f46"), ui.Hex("#09090b")
	t.AccentText = ui.Hex("#ffffff")
	t.Success, t.Warning, t.Danger = t.Text, t.Text, t.Text
	t.Selection, t.Focus = t.SurfacePressed, t.Text
	t.Inverse, t.InverseText, t.Scrollbar = t.Text, t.Background, ui.Hex("#a1a1aa")
	if dark {
		t.Dark = true
		t.Background, t.Text, t.TextMuted = ui.Hex("#18181b"), ui.Hex("#f4f4f5"), ui.Hex("#a1a1aa")
		t.Surface, t.SurfaceHover, t.SurfacePressed = ui.Hex("#27272a"), ui.Hex("#3f3f46"), ui.Hex("#52525b")
		t.Border = ui.Hex("#52525b")
		a.accessoryPressed = ui.Hex("#71717a")
		a.recordingWarning, a.recordingWarningSurface, a.copySuccess = ui.Hex("#fca5a5"), ui.Hex("#450a0a"), ui.Hex("#86efac")
		t.Accent, t.AccentHover, t.AccentPressed = t.Text, ui.Hex("#e4e4e7"), ui.Hex("#d4d4d8")
		t.AccentText = t.Background
		t.Success, t.Warning, t.Danger = t.Text, t.Text, t.Text
		t.Selection, t.Focus = t.SurfacePressed, t.Text
		t.Inverse, t.InverseText, t.Scrollbar = t.Text, t.Background, ui.Hex("#71717a")
		a.separator, a.disabled = ui.Hex("#3f3f46"), ui.Hex("#a1a1aa")
	}
	a.fonts = textStyles(textSize)
	t.FontSize, t.Radius, t.Spacing = a.fonts.body, controlRadius, spaceXS
	a.theme = t
	return a
}

func (a appearance) statusColor(tone statusTone) ui.Color {
	switch tone {
	case toneActive:
		return a.theme.Success
	case toneWarning:
		return a.theme.Warning
	case toneError:
		return a.theme.Danger
	default:
		return a.theme.TextMuted
	}
}

// ButtonBase keeps keyboard/AX behavior without the framework's wider focus
// stroke. Focus, hover and press use immediate color changes, with no motion.
func appButton(c *ui.Context, a appearance, label string, disabled bool) ui.Element {
	b := styleAppButton(ui.ButtonBase(c), a, disabled)
	b.Children(func() { ui.Text(c, label).SingleLine().FontSize(a.fonts.body) })
	return b
}

func appMenuButton(c *ui.Context, a appearance, label string, disabled bool, indicator *ui.Bitmap, build func(*ui.Menu)) ui.Element {
	b := styleAppButton(ui.ButtonBase(c), a, disabled).Padding(controlInset, spaceSM).Justify(ui.Center)
	if indicator != nil {
		b.MinWidth(appMenuButtonWidth(c, a, label))
	}
	b.Children(func() {
		text := ui.Text(c, label).SingleLine().MinWidth(0).Shrink(1).FillWidth().
			TextAlign(ui.Center).FontSize(a.fonts.body)
		if indicator != nil {
			// Reserve the same space on both sides so the label stays centered
			// while the native indicator keeps its own hit-independent slot.
			text.Margin(0, accessoryIconSize+spaceSM)
		}
	})
	if indicator != nil {
		b.Children(func() {
			ui.Box(c).Absolute().Right(spaceSM).Top(0).Bottom(0).Width(accessoryIconSize).
				AlignItems(ui.Center).Justify(ui.Center).PassThrough().Children(func() {
				ui.Image(c, indicator).Width(accessoryIconSize).Height(accessoryIconSize).Fit(ui.Contain)
			})
		})
	}
	return b.Menu(build)
}

// Measure through MyGo's cached text layout, with the same font as the label.
// The symmetric reserve keeps the label centered and the indicator separated.
func appMenuButtonWidth(c *ui.Context, a appearance, label string) float32 {
	width, _ := c.MeasureText(0, ui.Span{Text: label, Font: a.theme.Font, Size: a.fonts.body})
	width += 2 * (spaceSM + accessoryIconSize + spaceSM + lineWidth)
	return float32(math.Ceil(float64(width/spaceXS))) * spaceXS
}

func styleAppButton(b ui.Element, a appearance, disabled bool) ui.Element {
	t := a.theme
	b.Disabled(disabled).FocusRing(false).
		Padding(controlInset, spaceMD).MinHeight(controlHeight).Radius(t.Radius).
		Background(t.Surface).Border(lineWidth, t.Border)
	if !disabled {
		if b.Pressed() {
			b.Background(t.SurfacePressed)
		} else if b.Hovered() {
			b.Background(t.SurfaceHover)
		}
		if b.FocusVisible() {
			b.BorderColor(t.Focus)
		}
	}
	textColor := t.Text
	if disabled {
		textColor = a.disabled
	}
	return b.TextColor(textColor)
}

func sectionLine(c *ui.Context, a appearance) {
	ui.Box(c).Height(lineWidth).FillWidth().Background(a.separator).Shrink(0)
}

func settingsGroup(c *ui.Context, a appearance, content func()) ui.Element {
	return ui.Column(c).FillWidth().MinWidth(0).Padding(0, settingsRowInset).
		Background(a.theme.Surface).Radius(settingsGroupRadius).Children(content)
}

// settingsListGroup renders a macOS Grouped Form card where adjacent non-nil
// rows are separated automatically by a hairline sectionLine.
func settingsListGroup(c *ui.Context, a appearance, rows ...func()) ui.Element {
	return settingsGroup(c, a, func() {
		drawn := false
		for _, row := range rows {
			if row == nil {
				continue
			}
			if drawn {
				sectionLine(c, a)
			}
			row()
			drawn = true
		}
	})
}

func settingsModalSection(c *ui.Context, a appearance, title string, trailing, content func()) {
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceXS).Children(func() {
		settingsGroupHeading(c, a, title, trailing)
		content()
	})
}

func settingsGroupHeading(c *ui.Context, a appearance, title string, trailing func()) {
	if trailing == nil {
		ui.Text(c, title).FontSize(a.fonts.body).FontWeight(600).Role(ui.RoleHeading).Level(3).Margin(0, settingsRowInset)
		return
	}
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(a.fonts.body).FontWeight(600).Role(ui.RoleHeading).Level(3).Margin(0, settingsRowInset)
		ui.Box(c).Grow(1).MinWidth(0)
		trailing()
	})
}

// settingsSecretInput reserves a text inset for the centered visibility button.
// Pointer states tint the symbol and keyboard focus outlines the button.
func settingsSecretInput(c *ui.Context, a appearance, label, placeholder string, value *string, limit int,
	revealed bool, toggle func(), disabled bool, symbolFor func(string, ui.Color) *ui.Bitmap,
) ui.Element {
	const buttonSize = controlHeight - 2*spaceXS
	return ui.Box(c).FillWidth().MinWidth(0).Children(func() {
		input := ui.TextInput(c.Key(label), value)
		if !revealed {
			input = input.Password()
		}
		input.Label(label).Placeholder(placeholder).MaxLength(limit).FontSize(a.fonts.body).
			MinHeight(controlHeight).MinWidth(credentialInputMinWidth).FillWidth().
			Padding(a.theme.Space(1.5), controlHeight+spaceMD, a.theme.Space(1.5), a.theme.Space(2.5)).Disabled(disabled)

		accessibleLabel, symbol := "显示 "+label, "eye.slash"
		if revealed {
			accessibleLabel, symbol = "隐藏 "+label, "eye"
		}
		button := ui.ButtonBase(c).Key(label+"/visibility").Role(ui.RoleButton).Label(accessibleLabel).
			Tooltip(accessibleLabel).Disabled(disabled).Absolute().Right(spaceXS).
			Top(spaceXS).Bottom(spaceXS).MarginY(ui.Auto).Size(buttonSize, buttonSize).
			Padding(0).Radius(controlRadius).FocusRing(false).
			Background(ui.Transparent).Border(lineWidth, ui.Transparent).Cursor(ui.CursorPointer).
			AlignItems(ui.Center).Justify(ui.Center)
		tint := a.theme.TextMuted
		switch {
		case disabled:
			tint = a.disabled
		case button.Pressed():
			tint = a.theme.Text.Alpha(0.7)
		case button.Hovered():
			tint = a.theme.Text
		}
		if button.FocusVisible() {
			button.BorderColor(a.theme.Focus)
		}
		button.Children(func() {
			if symbolFor != nil {
				if icon := symbolFor(symbol, tint); icon != nil {
					ui.Image(c, icon).Width(credentialEyeSize).Height(credentialEyeSize).Fit(ui.Contain)
				}
			}
		})
		if button.Clicked() && !disabled && toggle != nil {
			toggle()
			c.Invalidate()
		}
	})
}

// settingsFormRow keeps a grouped form's labels in a fixed column and lets
// controls use the remaining width while aligning compact controls to the end.
func settingsFormRow(c *ui.Context, a appearance, label string, control func()) {
	ui.Row(c).FillWidth().MinWidth(0).MinHeight(settingsRowHeight).Padding(settingsRowPadding, 0).
		AlignItems(ui.Center).Gap(spaceLG).Children(func() {
		ui.Text(c, label).MinWidth(labelColumnWidth).Shrink(0).SingleLine().FontSize(a.fonts.body)
		ui.Column(c).Grow(1).Basis(0).MinWidth(0).Padding(spaceXS, 0).
			AlignItems(ui.End).Children(control)
	})
}

// settingsAccessoryButton is the compact macOS grouped-form selector used by
// native pop-up menus and MyGo menus. Its visible value stays trailing while
// the circular system-symbol target carries hover, press and focus feedback.
func settingsAccessoryButton(c *ui.Context, a appearance, value, label string, disabled bool, indicator *ui.Bitmap) ui.Element {
	// Keep ordinary hit targets compact; long values may use the full trailing column.
	valueWidth, _ := c.MeasureText(0, ui.Span{Text: value, Font: a.theme.Font, Size: a.fonts.body})
	width := float32(math.Ceil(float64(valueWidth + controlHeight + spaceXS)))
	button := ui.ButtonBase(c).Role(ui.RoleButton).Label(label).Tooltip(label).Disabled(disabled).
		FocusRing(false).Width(width).MaxWidthPercent(100).MinWidth(0).MinHeight(controlHeight).
		Padding(0).Radius(controlHeight/2).Background(ui.Transparent).Border(0, ui.Transparent)
	hovered, pressed, focused := button.Hovered(), button.Pressed(), button.FocusVisible()
	button.Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceXS).Children(func() {
			textColor := a.theme.Text
			if disabled {
				textColor = a.disabled
			}
			ui.Text(c, value).FillWidth().MinWidth(0).Shrink(1).SingleLine().Tooltip(value).
				TextAlign(ui.End).FontSize(a.fonts.body).TextColor(textColor)

			fill := a.theme.SurfaceHover
			if hovered {
				fill = a.theme.SurfacePressed
			}
			if pressed {
				fill = a.accessoryPressed
			}
			circle := ui.Box(c).Width(controlHeight).Height(controlHeight).Shrink(0).
				Radius(controlHeight / 2).Background(fill).AlignItems(ui.Center).Justify(ui.Center)
			if focused {
				circle.Border(lineWidth, a.theme.Focus)
			}
			circle.Children(func() {
				if indicator != nil {
					ui.Image(c, indicator).Width(accessoryIconSize).Height(accessoryIconSize).Fit(ui.Contain)
				} else {
					iconColor := a.theme.TextMuted
					if disabled {
						iconColor = a.disabled
					}
					ui.Text(c, "⌃⌄").SingleLine().FontSize(accessoryIconSize).TextColor(iconColor)
				}
			})
		})
	})
	return button
}

func settingsMenuAccessory(c *ui.Context, a appearance, value, label string, disabled bool, indicator *ui.Bitmap, build func(*ui.Menu)) ui.Element {
	return settingsAccessoryButton(c, a, value, label, disabled, indicator).Menu(build)
}

// settingsCapsuleBadge matches the small secondary capsule used for
// experimental labels in General while keeping the plugin-card status name.
func settingsCapsuleBadge(c *ui.Context, a appearance, label, accessibleLabel string) ui.Element {
	return ui.Text(c, label).Role(ui.RoleStatus).Label(accessibleLabel).SingleLine().
		FontSize(a.fonts.caption).FontWeight(500).TextColor(a.theme.TextMuted).
		Background(a.theme.SurfaceHover).Radius(999).Padding(2, 7).Shrink(0)
}
