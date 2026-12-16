package dotscope

import (
	"image"
	"math"

	"github.com/egoist/mygo/ui"
)

// The software painter interprets Fragment once per pixel. Evaluate the
// same material directly, computing each dot's light and radius once per
// frame. The GPU still uses the shader in material.go.
func drawSoftwarePlate(p *ui.Painter, bounds ui.Rect, s Snapshot, palette materialColors, dark bool) bool {
	dpi := p.Scale()
	w, h := bounds.W*dpi, bounds.H*dpi
	x0, y0 := bounds.X*dpi, bounds.Y*dpi
	// Keep the interpreter for fractional sampling or unusual canvas sizes.
	if !(w >= 1 && h >= 1 && w <= 1024 && h <= 768) || w != float32(int(w)) || h != float32(int(h)) || x0 != float32(int(x0)) || y0 != float32(int(y0)) {
		return false
	}
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	pose := s.Pose
	scale := max(pose.Scale, .001)
	aa := .75/(dpi*scale) + pose.Softness*.72
	radius := pose.Height * .5
	distance := func(x, y float32) float32 {
		q := absDot(x) - pose.Width*.5 + radius
		return lengthDot(max(q, 0), y) - radius
	}
	pitch := max(s.Pitch, .001)
	cx, cy := float32(s.Columns-1)*.5, float32(s.Rows-1)*.5
	unlit, full, curve, glowStrength := float32(.085), float32(1), float32(.75), float32(.19)
	if dark {
		unlit, full, curve, glowStrength = .07, .96, .9, .30
	}
	presence := .5 + .5*max(pose.Live, pose.Cool)
	type spot struct {
		x, y, r, mask, alpha, glow float32
		color                      [3]float32
	}
	var dots [MaxDots]spot
	for k := 0; k < s.Columns*s.Rows; k++ {
		d := &dots[k]
		d.x = (float32(k%s.Columns)-cx)*pitch + pose.Shift
		d.y = (float32(k/s.Columns) - cy) * pitch
		d.mask = dotStep(1.4, 4.6, -distance(d.x, d.y))
		if d.mask == 0 {
			continue
		}
		var power, fresh float32
		if k < len(s.Dots) {
			power = float32(dotCode(s.Dots[k][0])) / 65535
			fresh = float32(dotCode(s.Dots[k][1])) / 65535
		}
		power = max(power, .00001)
		row := absDot(d.y) / max(radius, .001)
		floor := unlit * (1 - .7*dotStep(.35, .95, row)) * presence * pose.Grid
		d.alpha = floor + (full-floor)*float32(math.Pow(float64(power), float64(curve*(1.4-.4*fresh))))
		d.r = (.25 + .17*float32(math.Pow(float64(power), .6))) * (1 + .18*(fresh-1)*dotStep(.03, .2, power)) * pitch
		d.color = mix3(palette.base, palette.core, min(power*power*1.1, .9)*(.3+.7*fresh))
		if power > .05 {
			d.glow = .132 * power * power
		}
	}
	middle := mix3(palette.base, palette.core, .5)
	for j := 0; j < int(h); j++ {
		y := ((float32(j)+.5)/dpi - bounds.H*.5) / scale
		j0 := int(math.Floor(float64(y/pitch + cy + .5)))
		for i := 0; i < int(w); i++ {
			x := ((float32(i)+.5)/dpi - bounds.W*.5) / scale
			dist := distance(x, y)
			shape := dotStep(aa, -aa, dist)
			var out [4]float32
			over := func(c [3]float32, a float32) {
				if a <= 0 {
					return
				}
				a = min(a, 1)
				for k, v := range c {
					out[k] = v*a + out[k]*(1-a)
				}
				out[3] = a + out[3]*(1-a)
			}
			shadow := float32(1 / (1 + math.Exp(float64(2*distance(x, y-3)/6.5))))
			over([3]float32(palette.shadow[:3]), palette.shadow[3]*shadow)
			over([3]float32(palette.plate[:3]), palette.plate[3]*shape)
			over([3]float32(palette.rim[:3]), palette.rim[3]*dotStep(aa, -aa, absDot(dist)-.3))
			if shape > 0 {
				if pose.Glow > .01 {
					t := min(lengthDot(x, y)/(34+20*pose.Glow), 1)
					over(mix3(middle, palette.base, t), glowStrength*.55*min(1, pose.Glow)*(1-t)*shape)
				}
				i0 := int(math.Floor(float64((x-pose.Shift)/pitch + cx + .5)))
				for row := max(j0-1, 0); row <= min(j0+1, s.Rows-1); row++ {
					for col := max(i0-1, 0); col <= min(i0+1, s.Columns-1); col++ {
						d := &dots[row*s.Columns+col]
						if d.mask == 0 {
							continue
						}
						r := lengthDot(x-d.x, y-d.y)
						if d.glow > 0 {
							over(d.color, d.glow*d.mask*shape*dotStep(aa, -aa, r-2*d.r))
						}
						over(d.color, d.alpha*d.mask*shape*dotStep(aa, -aa, r-d.r))
					}
				}
			}
			a := out[3] * pose.Opacity
			if a == 0 {
				continue
			}
			noise := func(x, y float32) float32 {
				t := x*.06711056 + y*.00583715
				n := float32(52.9829189) * (t - float32(math.Floor(float64(t))))
				return n - float32(math.Floor(float64(n)))
			}
			px, py := x0+float32(i), y0+float32(j)
			bias := (noise(px, py) - noise(px+17, py+31)) / 255 * a
			idx := j*img.Stride + i*4
			for k := 0; k < 3; k++ {
				img.Pix[idx+k] = byte(min(max(out[k]*pose.Opacity+bias, 0), a)*255 + .5)
			}
			img.Pix[idx+3] = byte(a*255 + .5)
		}
	}
	p.ImageRegion(ui.NewBitmap(img), ui.Rect{}, bounds, ui.ImageOptions{})
	return true
}

func dotCode(v float32) uint16       { return uint16(math.Round(float64(finiteClamp(v, 0, 1) * 65535))) }
func absDot(x float32) float32       { return float32(math.Abs(float64(x))) }
func lengthDot(x, y float32) float32 { return float32(math.Sqrt(float64(x*x + y*y))) }
func dotStep(a, b, x float32) float32 {
	t := min(max((x-a)/(b-a), 0), 1)
	return t * t * (3 - 2*t)
}
