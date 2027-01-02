package main

import "github.com/egoist/mygo/ui"

func movingSelectionBackground(c *ui.Context, container ui.Element, selected ui.Rect, color ui.Color, radius float32, key string) {
	if selected.H <= 0 {
		c.AnimationFrame()
		return
	}
	parent := container.LayoutBounds()
	if parent.H <= 0 {
		c.AnimationFrame()
		return
	}
	y := container.AnimateTo(key+"/y", selected.Y-parent.Y, selectionMotion)
	height := container.AnimateTo(key+"/height", selected.H, selectionMotion)
	container.Draw(func(p *ui.Painter, bounds ui.Rect) {
		if height > 0 && bounds.W > 0 {
			p.Fill(ui.Rect{X: bounds.X, Y: bounds.Y + y, W: bounds.W, H: height}, color, radius)
		}
	})
}

// The two static rings remain legible on both light and dark key artwork.
func paintSelectionOutline(p *ui.Painter, bounds ui.Rect, radius float32) {
	const w = modelSelectionLine
	p.Stroke(bounds, ui.Hex("#09090b"), radius, w)
	inner := ui.Rect{X: bounds.X + w, Y: bounds.Y + w, W: bounds.W - 2*w, H: bounds.H - 2*w}
	if inner.W > 0 && inner.H > 0 {
		p.Stroke(inner, modelHighlight, max(0, radius-w), w)
	}
}
