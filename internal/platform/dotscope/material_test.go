package dotscope

import (
	"image/color"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestRendererDrawsAndUpdatesSyntheticDots(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer() error = %v", err)
	}

	snapshot := Snapshot{
		Pose:    Pose{Width: 112, Height: PlateHeight, Opacity: 1, Scale: 1, Grid: 1, Live: 1},
		Columns: 1,
		Rows:    1,
		Pitch:   2.6,
		Dots:    [][2]float32{{0, 0}},
	}
	view := ui.NewTester(func(c *ui.Context) {
		c.Root().Background(ui.Transparent)
		ui.Box(c).Fill().Draw(func(p *ui.Painter, bounds ui.Rect) {
			renderer.Draw(p, bounds, snapshot, true)
		})
	}, 144, 64)

	center := func() color.RGBA { return view.Image().RGBAAt(72, 32) }
	before := center()
	if before.A < 200 {
		t.Fatalf("idle plate center alpha = %d, want a visible plate", before.A)
	}
	if corner := view.Image().RGBAAt(2, 2); corner.A != 0 {
		t.Fatalf("outside plate alpha = %d, want transparent", corner.A)
	}

	snapshot.Dots[0] = [2]float32{1, 1}
	view.Frame()
	after := center()
	if after.R <= before.R+30 || after.G <= before.G+30 || after.B <= before.B+30 {
		t.Fatalf("lit dot pixel = %+v, idle pixel = %+v; expected a bright warm core", after, before)
	}
	if after.A < before.A {
		t.Fatalf("lit dot reduced alpha: idle %+v, lit %+v", before, after)
	}
}

func TestRendererUsesAppearancePalette(t *testing.T) {
	dark := materialPalette(true, 0, 0)
	light := materialPalette(false, 0, 0)
	if dark.plate == light.plate || dark.base == light.base {
		t.Fatalf("appearance palettes are not distinct: dark=%+v light=%+v", dark, light)
	}
	processing := materialPalette(true, 1, 0)
	failure := materialPalette(true, 0, 1)
	if processing.base == dark.base || failure.base == dark.base {
		t.Fatalf("state palette did not respond: idle=%+v processing=%+v failure=%+v", dark.base, processing.base, failure.base)
	}
}

func TestRendererDefaultRecordingPaletteUsesTheFullWarmNeutralColors(t *testing.T) {
	palette := materialPalette(true, 0, 0)
	wantBase := [3]float32{0.86, 0.83, 0.77}
	wantCore := [3]float32{0.98, 0.96, 0.92}
	wantPlate := [4]float32{17.0 / 255, 17.0 / 255, 20.0 / 255, 0.94}
	wantRim := [4]float32{1, 1, 1, 0.11}
	wantShadow := [4]float32{0, 0, 0, 0.5}
	if palette.base != wantBase || palette.core != wantCore || palette.plate != wantPlate ||
		palette.rim != wantRim || palette.shadow != wantShadow {
		t.Fatalf("default recording palette = %+v, want base %v, core %v, plate %v, rim %v, shadow %v",
			palette, wantBase, wantCore, wantPlate, wantRim, wantShadow)
	}

	processing := materialPalette(true, 1, 0)
	if processing.base != [3]float32{0.70, 0.78, 0.90} || processing.core != [3]float32{0.92, 0.95, 1.0} {
		t.Fatalf("processing palette = base %v core %v, want the blue state colors", processing.base, processing.core)
	}
	failure := materialPalette(true, 0, 1)
	if failure.base != [3]float32{1.0, 0.38, 0.31} || failure.core != [3]float32{1.0, 0.66, 0.6} {
		t.Fatalf("failure palette = base %v core %v, want the coral state colors", failure.base, failure.core)
	}
}

func TestRendererSaturationMatchesDotScopeColorOptions(t *testing.T) {
	original := materialPaletteWithSaturation(true, 0, 0, 1)
	reduced := materialPaletteWithSaturation(true, 0, 0, 0.5)
	monochrome := materialPaletteWithSaturation(true, 0, 0, 0)
	if original.base == reduced.base || reduced.base == monochrome.base {
		t.Fatalf("saturation choices did not affect dot color: original=%v reduced=%v monochrome=%v", original.base, reduced.base, monochrome.base)
	}
	if monochrome.base[0] != monochrome.base[1] || monochrome.base[1] != monochrome.base[2] ||
		monochrome.core[0] != monochrome.core[1] || monochrome.core[1] != monochrome.core[2] {
		t.Fatalf("zero saturation was not monochrome: base=%v core=%v", monochrome.base, monochrome.core)
	}
	if original.plate != reduced.plate || reduced.plate != monochrome.plate {
		t.Fatalf("dot color preference changed the fixed recording plate: %v / %v / %v", original.plate, reduced.plate, monochrome.plate)
	}
}

func TestRendererContinuousSaturationCoversFullRangeAndClampsInvalidValues(t *testing.T) {
	mono := materialPaletteWithSaturation(true, 0, 0, 0)
	half := materialPaletteWithSaturation(true, 0, 0, 0.5)
	orig := materialPaletteWithSaturation(true, 0, 0, 1)
	vivid := materialPaletteWithSaturation(true, 0, 0, 1.75)
	peak := materialPaletteWithSaturation(true, 0, 0, 2.5)

	chroma := func(c [3]float32) float32 {
		return max(c[0], max(c[1], c[2])) - min(c[0], min(c[1], c[2]))
	}
	if chroma(mono.base) != 0 ||
		!(chroma(mono.base) < chroma(half.base) && chroma(half.base) < chroma(orig.base) &&
			chroma(orig.base) < chroma(vivid.base) && chroma(vivid.base) < chroma(peak.base)) {
		t.Fatalf("continuous saturation chroma did not increase monotonically: mono=%v half=%v orig=%v vivid=%v peak=%v",
			mono.base, half.base, orig.base, vivid.base, peak.base)
	}
	if got := materialPaletteWithSaturation(true, 0, 0, 4.0); got != peak {
		t.Fatalf("saturation above max was not clamped to 2.5: got=%+v want=%+v", got, peak)
	}
	if got := materialPaletteWithSaturation(true, 0, 0, -1.0); got != mono {
		t.Fatalf("negative saturation was not clamped to 0: got=%+v want=%+v", got, mono)
	}
	if got := materialPaletteWithSaturation(true, 0, 0, float32(math.NaN())); got != mono {
		t.Fatalf("NaN saturation was not clamped safely: got=%+v want=%+v", got, mono)
	}

	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer() error = %v", err)
	}
	snapshot := Snapshot{
		Pose:    Pose{Width: 112, Height: PlateHeight, Opacity: 1, Scale: 1, Grid: 1, Live: 1},
		Columns: 1, Rows: 1, Pitch: 2.6,
		Dots: [][2]float32{{1, 1}},
	}
	sampleAt := func(saturation float32) color.RGBA {
		view := ui.NewTester(func(c *ui.Context) {
			c.Root().Background(ui.Transparent)
			ui.Box(c).Fill().Draw(func(p *ui.Painter, bounds ui.Rect) {
				renderer.DrawWithSaturation(p, bounds, snapshot, true, saturation)
			})
		}, 144, 64)
		return view.Image().RGBAAt(72, 32)
	}
	monoPixel := sampleAt(0)
	origPixel := sampleAt(1)
	peakPixel := sampleAt(2.5)
	spread := func(px color.RGBA) int {
		hi := max(int(px.R), max(int(px.G), int(px.B)))
		lo := min(int(px.R), min(int(px.G), int(px.B)))
		return hi - lo
	}
	if spread(monoPixel) > 1 {
		t.Fatalf("monochrome render pixel was not neutral: %+v", monoPixel)
	}
	if !(spread(origPixel) > spread(monoPixel) && spread(peakPixel) > spread(origPixel)) {
		t.Fatalf("rendered saturation spread did not increase: mono=%+v orig=%+v peak=%+v", monoPixel, origPixel, peakPixel)
	}
}

func TestRendererDrawsWideAndTallPlatesWithoutClipping(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("NewRenderer() error = %v", err)
	}
	cases := []struct {
		name           string
		width, height  float32
		panelW, panelH int
	}{
		{name: "min", width: 40, height: 14, panelW: 104, panelH: 62},
		{name: "default", width: 112, height: 26, panelW: 176, panelH: 74},
		{name: "wide", width: 280, height: 26, panelW: 344, panelH: 74},
		{name: "max", width: 280, height: 40, panelW: 344, panelH: 88},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := Snapshot{
				Pose:    Pose{Width: tc.width, Height: tc.height, Opacity: 1, Scale: 1, Grid: 1, Live: 1},
				Columns: 1, Rows: 1, Pitch: 2.6,
				Dots: [][2]float32{{1, 1}},
			}
			view := ui.NewTester(func(c *ui.Context) {
				c.Root().Background(ui.Transparent)
				ui.Box(c).Fill().Draw(func(p *ui.Painter, bounds ui.Rect) {
					renderer.DrawWithSaturation(p, bounds, snapshot, true, 1)
				})
			}, tc.panelW, tc.panelH)
			img := view.Image()
			center := img.RGBAAt(tc.panelW/2, tc.panelH/2)
			if center.A < 200 {
				t.Fatalf("plate center alpha = %d, want opaque plate", center.A)
			}
			// Left, right, top and bottom border pixels must remain fully transparent (no plate/shadow clipping).
			for y := 0; y < tc.panelH; y++ {
				if a := img.RGBAAt(0, y).A; a != 0 {
					t.Fatalf("left border clipped at y=%d (alpha=%d)", y, a)
				}
				if a := img.RGBAAt(tc.panelW-1, y).A; a != 0 {
					t.Fatalf("right border clipped at y=%d (alpha=%d)", y, a)
				}
			}
			for x := 0; x < tc.panelW; x++ {
				if a := img.RGBAAt(x, 0).A; a != 0 {
					t.Fatalf("top border clipped at x=%d (alpha=%d)", x, a)
				}
				if a := img.RGBAAt(x, tc.panelH-1).A; a != 0 {
					t.Fatalf("bottom border clipped at x=%d (alpha=%d)", x, a)
				}
			}
		})
	}
}
