// [INPUT] Appearance tokens, one keyboard trigger and its read-only down snapshot.
// [OUTPUT] A shared, accessible keyboard keycap model and compact style previews.
// [POS] Keycap artwork for the mapping stage and keyboard settings modal.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"math"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/keyboard"
)

type keyboardKeycapStyle string

const (
	keyboardKeycapMinimal    keyboardKeycapStyle = "minimal"
	keyboardKeycapSlim       keyboardKeycapStyle = "laptop"
	keyboardKeycapLowProfile keyboardKeycapStyle = "lowprofile"
	keyboardKeycapMechanical keyboardKeycapStyle = "pbt"

	keyboardKeycapStageHeight   float32 = 112
	keyboardKeycapReferenceW    float32 = 72
	keyboardKeycapReferenceH    float32 = 64
	keyboardKeycapPreviewHeight float32 = 48
	keyboardKeycapPreviewWidth  float32 = keyboardKeycapReferenceW * keyboardKeycapPreviewHeight / keyboardKeycapReferenceH
	keyboardKeycapWideAt        float32 = 208
	keyboardKeycapCompactAt     float32 = 120
)

type keyboardKeycapStyleChoice struct {
	ID    string
	Label string
}

func keyboardKeycapStyleChoices() []keyboardKeycapStyleChoice {
	return []keyboardKeycapStyleChoice{
		{ID: string(keyboardKeycapMinimal), Label: "极简"},
		{ID: string(keyboardKeycapSlim), Label: "轻薄"},
		{ID: string(keyboardKeycapLowProfile), Label: "矮轴"},
		{ID: string(keyboardKeycapMechanical), Label: "机械"},
	}
}

func keyboardKeycapStyleFromID(id string) keyboardKeycapStyle {
	switch keyboardKeycapStyle(id) {
	case keyboardKeycapMinimal, keyboardKeycapSlim, keyboardKeycapMechanical:
		return keyboardKeycapStyle(id)
	case keyboardKeycapLowProfile, "":
		return keyboardKeycapLowProfile
	default:
		return keyboardKeycapLowProfile
	}
}

type keyboardKeycapShape struct {
	Scale      float32
	Skirt      float32
	FaceHeight float32
	FaceInset  float32
	Drop       float32
	TopRim     float32
	Pressed    bool
}

// keyboardKeycapGeometry describes the silhouette at the current size. Reduce
// Motion removes movement and scale, while the face still shows a press.
func keyboardKeycapGeometry(style keyboardKeycapStyle, height float32, pressed, reduceMotion bool) keyboardKeycapShape {
	height = max(0, height)
	shape := keyboardKeycapShape{Scale: 1, FaceHeight: height, Pressed: pressed}
	switch style {
	case keyboardKeycapMinimal:
		if pressed && !reduceMotion {
			shape.Scale = 0.95
		}
	case keyboardKeycapSlim:
		shape.TopRim = 0.5
	case keyboardKeycapMechanical:
		shape.Skirt = height * 10 / keyboardKeycapReferenceH
		shape.FaceInset = height * 4 / keyboardKeycapReferenceH
		shape.FaceHeight = max(0, height-shape.Skirt)
		if pressed && !reduceMotion {
			shape.Drop = height * 6 / keyboardKeycapReferenceH
		}
	default:
		shape.Skirt = height * 6 / keyboardKeycapReferenceH
		shape.FaceHeight = max(0, height-shape.Skirt)
		if pressed && !reduceMotion {
			shape.Drop = height * 4 / keyboardKeycapReferenceH
		}
	}
	return shape
}

type keyboardKeycapGroupMode uint8

const (
	keyboardKeycapGroupVertical keyboardKeycapGroupMode = iota
	keyboardKeycapGroupCompact
	keyboardKeycapGroupWide
)

func keyboardKeycapGroupModeForWidth(width float32) keyboardKeycapGroupMode {
	switch {
	case width >= keyboardKeycapWideAt:
		return keyboardKeycapGroupWide
	case width >= keyboardKeycapCompactAt:
		return keyboardKeycapGroupCompact
	default:
		return keyboardKeycapGroupVertical
	}
}

type keyboardKeycapLayoutRow struct {
	Indices []int
	Width   float32
}

type keyboardKeycapLayoutResult struct {
	Rows []keyboardKeycapLayoutRow
	Gap  float32
}

// keyboardKeycapLayout wraps whole keys without changing their measured text
// size. The fixed inter-key gap is visual spacing only; there is no plus key.
func keyboardKeycapLayout(width float32, widths []float32) keyboardKeycapLayoutResult {
	mode := keyboardKeycapGroupModeForWidth(width)
	gap := float32(4)
	if mode == keyboardKeycapGroupWide {
		gap = 4
	} else if mode == keyboardKeycapGroupVertical {
		gap = spaceSM
	}
	result := keyboardKeycapLayoutResult{Gap: gap}
	if width <= 0 || len(widths) == 0 {
		return result
	}
	if mode == keyboardKeycapGroupVertical {
		for i, keyWidth := range widths {
			result.Rows = append(result.Rows, keyboardKeycapLayoutRow{Indices: []int{i}, Width: min(width, max(0, keyWidth))})
		}
		return result
	}
	row := keyboardKeycapLayoutRow{}
	for i, keyWidth := range widths {
		keyWidth = min(width, max(0, keyWidth))
		next := keyWidth
		if len(row.Indices) > 0 {
			next += gap
		}
		if len(row.Indices) > 0 && row.Width+next > width {
			result.Rows = append(result.Rows, row)
			row = keyboardKeycapLayoutRow{}
			next = keyWidth
		}
		row.Indices = append(row.Indices, i)
		row.Width += next
	}
	if len(row.Indices) > 0 {
		result.Rows = append(result.Rows, row)
	}
	return result
}

type keyboardKeycapCap struct {
	Key     string
	Label   string
	Top     string
	Bottom  string
	Pressed bool
}

func keyboardKeycapCaps(trigger string, pressedMask uint32) []keyboardKeycapCap {
	parts := strings.Split(trigger, "+")
	if len(parts) == 0 || trigger == "" {
		return nil
	}
	result := make([]keyboardKeycapCap, 0, len(parts))
	for i, key := range parts {
		if key == "" {
			continue
		}
		label := keyboard.Label(key, runtime.GOOS)
		if label == "" {
			label = key
		}
		cap := keyboardKeycapCap{Key: key, Label: label, Top: label, Pressed: i < 32 && pressedMask&(uint32(1)<<i) != 0}
		if top, bottom, ok := keyboardKeycapModifierLines(key); ok {
			cap.Top, cap.Bottom = top, bottom
		}
		result = append(result, cap)
	}
	return result
}

func keyboardKeycapModifierLines(key string) (top, bottom string, ok bool) {
	family, side := "", ""
	switch {
	case strings.HasPrefix(key, "left_"):
		family, side = strings.TrimPrefix(key, "left_"), "左"
	case strings.HasPrefix(key, "right_"):
		family, side = strings.TrimPrefix(key, "right_"), "右"
	default:
		family = key
	}
	glyph := map[string]string{"alt": "⌥", "meta": "⌘", "shift": "⇧", "ctrl": "⌃"}[family]
	if glyph == "" {
		return "", "", false
	}
	return glyph, side, true
}

func keyboardKeycapAccessibleLabel(trigger string) string {
	parts := strings.Split(trigger, "+")
	labels := make([]string, 0, len(parts))
	for _, key := range parts {
		if key == "" {
			continue
		}
		family, side := "", ""
		switch {
		case strings.HasPrefix(key, "left_"):
			family, side = strings.TrimPrefix(key, "left_"), "左 "
		case strings.HasPrefix(key, "right_"):
			family, side = strings.TrimPrefix(key, "right_"), "右 "
		default:
			family = key
		}
		accessible := map[string]string{"alt": "Option", "meta": "Command", "shift": "Shift", "ctrl": "Control"}[family]
		if accessible == "" {
			accessible = keyboard.Label(key, runtime.GOOS)
		}
		if accessible == "" {
			accessible = key
		}
		labels = append(labels, side+accessible)
	}
	return strings.Join(labels, " ")
}

func (s *shell) keycapModel(c *ui.Context, a appearance) ui.Element {
	settings := s.keyboardSettings()
	style := keyboardKeycapStyleFromID(settings.KeycapStyle)
	pressedMask := uint32(0)
	if settings.Intent != inputIntentOff && s.keyboardInput.listener != nil {
		pressedMask = s.keyboardInput.listener.PressedMask()
	}
	caps := keyboardKeycapCaps(settings.Trigger, pressedMask)
	item := ui.ButtonBase(c).Key("mapping/keyboard-keycaps").Role(ui.RoleButton).
		Label("键盘触发键 "+keyboardKeycapAccessibleLabel(settings.Trigger)).
		Tooltip("键帽样式与键盘设置").FocusRing(false).FillWidth().Height(keyboardKeycapStageHeight).
		Padding(0).Background(ui.Transparent).Border(0, ui.Transparent)
	if item.FocusVisible() {
		item.Border(lineWidth, a.theme.Focus)
	}
	reduceMotion := c.Preferences().ReduceMotion
	run := selectionOutlineRun(keyboard.ProfileID, settings.Trigger)
	window := s.window
	outline := selectionOutlineLocal(item, true, run, window, reduceMotion)
	hovered, focused := item.Hovered(), item.FocusVisible()
	item.Draw(func(p *ui.Painter, bounds ui.Rect) {
		paintKeyboardKeycapGroup(p, bounds, a, style, caps, reduceMotion, hovered, focused, outline, window)
	})
	if item.Clicked() {
		s.openKeyboardSettings()
	}
	return item
}

func drawKeyboardKeycapPreview(c *ui.Context, a appearance, style keyboardKeycapStyle, label string, width, height float32, pressed bool) ui.Element {
	cap := keyboardKeycapCap{Key: "preview", Label: label, Top: label, Pressed: pressed}
	if top, bottom, ok := keyboardKeycapLabelLines(label); ok {
		cap.Top, cap.Bottom = top, bottom
	}
	reduceMotion := c.Preferences().ReduceMotion
	return ui.Box(c).Width(width).Height(height).PassThrough().Draw(func(p *ui.Painter, bounds ui.Rect) {
		paintKeyboardKeycap(p, bounds, a, style, cap, reduceMotion, false)
	})
}

func keyboardKeycapLabelLines(label string) (top, bottom string, ok bool) {
	for _, pair := range []struct{ label, glyph, side string }{
		{"左⌥", "⌥", "左"}, {"右⌥", "⌥", "右"}, {"左⌘", "⌘", "左"}, {"右⌘", "⌘", "右"},
		{"左⇧", "⇧", "左"}, {"右⇧", "⇧", "右"}, {"左⌃", "⌃", "左"}, {"右⌃", "⌃", "右"},
	} {
		if label == pair.label {
			return pair.glyph, pair.side, true
		}
	}
	return "", "", false
}

func paintKeyboardKeycapGroup(p *ui.Painter, bounds ui.Rect, a appearance, style keyboardKeycapStyle, caps []keyboardKeycapCap, reduceMotion, hovered, focused bool, outline *selectionOutlineState, window *mygo.Window) {
	if bounds.W <= 0 || bounds.H <= 0 || len(caps) == 0 {
		return
	}
	mode := keyboardKeycapGroupModeForWidth(bounds.W)
	widths := make([]float32, len(caps))
	for i, cap := range caps {
		widths[i] = keyboardKeycapNaturalWidth(p, a, cap, mode)
	}
	layout := keyboardKeycapLayout(bounds.W, widths)
	if len(layout.Rows) == 0 {
		return
	}
	rowGap := spaceSM
	rowHeight := min(float32(64), max(0, (bounds.H-rowGap*float32(len(layout.Rows)-1))/float32(len(layout.Rows))))
	totalHeight := rowHeight*float32(len(layout.Rows)) + rowGap*float32(len(layout.Rows)-1)
	y := bounds.Y + (bounds.H-totalHeight)/2
	keyBounds := make([]ui.Rect, 0, len(caps))
	for _, row := range layout.Rows {
		x := bounds.X + (bounds.W-row.Width)/2
		for _, index := range row.Indices {
			keyWidth := min(bounds.W, widths[index])
			keyRect := ui.Rect{X: x, Y: y, W: keyWidth, H: rowHeight}
			keyBounds = append(keyBounds, keyRect)
			paintKeyboardKeycap(p, keyRect, a, style, caps[index], reduceMotion, hovered)
			x += keyWidth + layout.Gap
		}
		y += rowHeight + rowGap
	}
	if opacity, paint := selectionOutlineFrame(p, outline, window, reduceMotion); paint {
		for _, key := range keyBounds {
			paintSelectionOutline(p, key, 5, opacity)
		}
	}
	if focused {
		outer := ui.Rect{X: bounds.X + 2, Y: bounds.Y + 2, W: max(0, bounds.W-4), H: max(0, bounds.H-4)}
		p.Stroke(outer, a.theme.Focus, controlRadius+2, 1)
	}
}

func keyboardKeycapNaturalWidth(p *ui.Painter, a appearance, cap keyboardKeycapCap, mode keyboardKeycapGroupMode) float32 {
	minimum := float32(44)
	if mode == keyboardKeycapGroupWide {
		minimum = 64
	}
	if cap.Key == "space" {
		minimum = 56
		if mode == keyboardKeycapGroupWide {
			minimum = 100
		}
	} else if cap.Bottom != "" {
		minimum = 44
		if mode == keyboardKeycapGroupWide {
			minimum = 72
		}
	}
	textWidth, _ := p.MeasureText(0, ui.Span{Text: cap.Top, Font: a.theme.Font, Size: a.fonts.body, Weight: 600})
	if cap.Bottom != "" {
		bottomWidth, _ := p.MeasureText(0, ui.Span{Text: cap.Bottom, Font: a.theme.Font, Size: a.fonts.caption})
		textWidth = max(textWidth, bottomWidth)
	}
	return max(minimum, float32(math.Ceil(float64(textWidth+24))))
}

func paintKeyboardKeycap(p *ui.Painter, bounds ui.Rect, a appearance, style keyboardKeycapStyle, cap keyboardKeycapCap, reduceMotion, hovered bool) {
	if bounds.W <= 0 || bounds.H <= 0 {
		return
	}
	shape := keyboardKeycapGeometry(style, bounds.H, cap.Pressed, reduceMotion)
	face := bounds
	if shape.Scale < 1 {
		face.W *= shape.Scale
		face.H *= shape.Scale
		face.X += (bounds.W - face.W) / 2
		face.Y += (bounds.H - face.H) / 2
	}
	faceColor := a.theme.Surface
	if cap.Pressed {
		faceColor = a.theme.SurfacePressed
	}
	borderColor := a.theme.Border
	if hovered {
		borderColor = a.theme.Text
	}
	const radius = float32(5)
	switch style {
	case keyboardKeycapMinimal:
		p.Fill(face, faceColor, radius)
		if hovered {
			p.Stroke(face, borderColor, radius, lineWidth)
		}
	case keyboardKeycapSlim:
		p.Fill(face, faceColor, radius)
		p.Stroke(face, borderColor, radius, lineWidth)
		rim := a.theme.Background
		if a.theme.Dark {
			rim = a.theme.Border
		}
		if cap.Pressed {
			rim = a.theme.SurfacePressed
		}
		if face.W > 10 {
			p.Fill(ui.Rect{X: face.X + 5, Y: face.Y + 0.5, W: face.W - 10, H: shape.TopRim}, rim, 0)
		}
	case keyboardKeycapMechanical:
		p.Fill(bounds, a.theme.Border, radius)
		p.Stroke(bounds, borderColor, radius, lineWidth)
		topOffset := max(float32(1.5), bounds.H*2/keyboardKeycapReferenceH)
		face.X += shape.FaceInset
		face.W -= shape.FaceInset * 2
		face.Y += topOffset + shape.Drop
		face.H = max(0, shape.FaceHeight-topOffset)
		mechFaceColor := a.theme.Background
		if a.theme.Dark {
			mechFaceColor = a.theme.Surface
		}
		if cap.Pressed {
			mechFaceColor = a.theme.SurfacePressed
		}
		if face.W > 0 && face.H > 0 {
			p.Fill(face, mechFaceColor, radius)
			p.Stroke(face, borderColor, radius, lineWidth)
		}
	default:
		p.Fill(ui.Rect{X: bounds.X, Y: bounds.Y + shape.Skirt, W: bounds.W, H: shape.FaceHeight}, a.theme.Border, radius)
		face.Y += shape.Drop
		face.H = shape.FaceHeight
		p.Fill(face, faceColor, radius)
		p.Stroke(face, borderColor, radius, lineWidth)
		rim := a.theme.Background
		if a.theme.Dark {
			rim = a.theme.Border
		}
		if cap.Pressed {
			rim = a.theme.SurfacePressed
		}
		if face.W > 10 {
			p.Fill(ui.Rect{X: face.X + 5, Y: face.Y + 0.5, W: face.W - 10, H: 0.5}, rim, 0)
		}
	}
	labelRect := face
	labelRect.X += 4
	labelRect.W -= 8
	if labelRect.W <= 0 || labelRect.H <= 0 {
		return
	}
	heightScale := min(float32(1), bounds.H/keyboardKeycapReferenceH)
	textScale := shape.Scale * max(float32(0.75), heightScale)
	if cap.Bottom == "" {
		paintKeycapText(p, labelRect, cap.Top, a, a.fonts.body*textScale, 500)
		return
	}
	topSize, bottomSize := a.fonts.title*textScale, a.fonts.caption*textScale
	_, topHeight := p.MeasureText(labelRect.W, ui.Span{Text: cap.Top, Font: a.theme.Font, Size: topSize, Weight: 600})
	_, bottomHeight := p.MeasureText(labelRect.W, ui.Span{Text: cap.Bottom, Font: a.theme.Font, Size: bottomSize})
	gap := float32(1)
	contentHeight := topHeight + gap + bottomHeight
	startY := labelRect.Y + (labelRect.H-contentHeight)/2
	paintKeycapText(p, ui.Rect{X: labelRect.X, Y: startY, W: labelRect.W, H: topHeight}, cap.Top, a, topSize, 600)
	paintKeycapText(p, ui.Rect{X: labelRect.X, Y: startY + topHeight + gap, W: labelRect.W, H: bottomHeight}, cap.Bottom, a, bottomSize, 400)
}

func paintKeycapText(p *ui.Painter, bounds ui.Rect, text string, a appearance, size float32, weight int) {
	if text == "" || bounds.W <= 0 || bounds.H <= 0 {
		return
	}
	layout := ui.ShapeRichTextWith(
		[]ui.Span{{Text: text, Font: a.theme.Font, Size: size, Weight: weight, Color: a.theme.Text}},
		ui.Font{Family: a.theme.Font, Size: size, Weight: weight},
		ui.TextShape{Width: bounds.W, Align: ui.Center},
	)
	_, height := layout.Size()
	p.TextLayout(layout, bounds.X, bounds.Y+(bounds.H-height)/2, a.theme.Text)
}
