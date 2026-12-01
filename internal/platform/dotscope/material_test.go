package dotscope

import (
	"image/color"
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
