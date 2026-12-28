package providers

import (
	"image/color"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"mimac.local/mimac/internal/testutil"
)

func TestEveryProviderMarkParsesAndRendersAsSupportedSVG(t *testing.T) {
	want := []string{
		"alibabacloud-color.svg", "anthropic.svg", "bailian-color.svg", "deepgram.svg", "deepseek.svg", "elevenlabs.svg",
		"gemini.svg", "groq.svg", "keyboard-i2.svg", "lmstudio.svg", "magpie.svg", "nvidia-color.svg", "ollama.svg",
		"openai.svg", "openrouter.svg", "qwen-color.svg", "siliconcloud-color.svg", "volcengine-color.svg", "xiaomi-color.svg",
	}
	entries, err := fs.ReadDir(Files, ".")
	testutil.NoError(t, err)
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		got = append(got, entry.Name())
		data, err := Files.ReadFile(entry.Name())
		testutil.NoError(t, err)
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

func TestNvidiaMarkUsesOfficialBrandGreen(t *testing.T) {
	data, err := Files.ReadFile("nvidia-color.svg")
	testutil.NoError(t, err)
	if !strings.Contains(string(data), "#76B900") {
		t.Fatalf("NVIDIA mark does not use official green #76B900: %s", data)
	}
}

func TestCompactMonochromeMarksFollowThemeTextColor(t *testing.T) {
	for _, name := range []string{"anthropic.svg", "deepgram.svg", "deepseek.svg", "elevenlabs.svg", "gemini.svg", "lmstudio.svg", "magpie.svg", "ollama.svg", "openrouter.svg"} {
		data, err := Files.ReadFile(name)
		testutil.NoError(t, err)
		if !strings.Contains(string(data), "currentColor") {
			t.Errorf("%s does not inherit the theme text color", name)
		}
	}
}
