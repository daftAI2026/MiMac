package dotscope

import (
	"image"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The CPU path and MyGo's reference fragment interpreter share the same
// normalized frame. Check every premultiplied component, including alpha.
func TestSoftwareMaterialMatchesFragment(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	s := Snapshot{Pose: Pose{Width: 16, Height: 10, Scale: 1, Opacity: 1, Grid: .9, Live: .85, Glow: .34, Softness: .1, Shift: .2}, Columns: 5, Rows: 3, Pitch: 2.6}
	for n := 0; n < 14; n++ {
		s.Dots = append(s.Dots, [2]float32{float32(n%6) / 5, float32(n%3) * .5})
	}
	for _, dark := range []bool{true, false} {
		if !dark {
			s.Pose.Opacity = .71
			s.Pose.Scale = .82
			s.Pose.Cool = .41
			s.Pose.Fail = .3
		}
		paint := func(shader bool) *image.RGBA {
			v := ui.NewTester(func(c *ui.Context) {
				c.Root().Background(ui.Transparent).Draw(func(p *ui.Painter, b ui.Rect) {
					if shader {
						r.drawShader(p, b, s, materialPalette(dark, s.Pose.Cool, s.Pose.Fail), dark)
					} else {
						r.Draw(p, b, s, dark)
					}
				})
			}, 20, 14)
			return v.Image()
		}
		want, got := paint(true), paint(false)
		if want.Bounds() != got.Bounds() || want.RGBAAt(10, 7).A == 0 {
			t.Fatal("invalid reference image")
		}
		for i, v := range want.Pix {
			delta := int(v) - int(got.Pix[i])
			if delta < -1 || delta > 1 {
				t.Fatalf("dark=%v pixel=(%d,%d) component=%d fragment=%d cpu=%d", dark, i%want.Stride/4, i/want.Stride, i%4, v, got.Pix[i])
			}
		}
	}
}
