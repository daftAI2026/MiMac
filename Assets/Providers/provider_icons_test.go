package providers

import (
	"image/color"
	"io/fs"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestEveryProviderMarkParsesAndRendersAsSupportedSVG(t *testing.T) {
	want := []string{
		"alibabacloud-color.svg", "bailian-color.svg", "groq.svg", "nvidia-color.svg",
		"openai.svg", "qwen-color.svg", "siliconcloud-color.svg", "volcengine-color.svg",
	}
	entries, err := fs.ReadDir(Files, ".")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		got = append(got, entry.Name())
		data, err := Files.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		icon, err := ui.ParseSVG(data)
		if err != nil {
			t.Errorf("%s failed to parse: %v", entry.Name(), err)
			continue
		}
		if unsupported := icon.Unsupported(); len(unsupported) != 0 {
			t.Errorf("%s uses SVG features MyGo does not render: %v", entry.Name(), unsupported)
		}
		w, h := icon.Size()
		if w <= 0 || h <= 0 {
			t.Errorf("%s has invalid size %gx%g", entry.Name(), w, h)
			continue
		}
		rendered := icon.Image(48, 48, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		visible := false
		for y := rendered.Bounds().Min.Y; y < rendered.Bounds().Max.Y && !visible; y++ {
			for x := rendered.Bounds().Min.X; x < rendered.Bounds().Max.X; x++ {
				if rendered.RGBAAt(x, y).A != 0 {
					visible = true
					break
				}
			}
		}
		if !visible {
			t.Errorf("%s rendered no visible pixels", entry.Name())
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("embedded provider marks = %v, want %v", got, want)
	}
}
