package main

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/xiaomi"
)

func TestMappingColumnsKeepReferenceFrameAndRatioAcrossSizes(t *testing.T) {
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		t.Fatal(err)
	}
	s := &shell{voiceToolsState: voiceToolsState{}}
	s.deviceProfiles = []devicePlugin{{Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID}}
	s.selectedProfile = profile.ID
	s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "ellipsis", size: accessoryIconSize}: nil}
	for _, width := range []int{windowMinWidth - int(sidebarWidth), windowWidth, windowWidth + 240} {
		for _, textSize := range []int{-1, 0, 1} {
			a := appAppearance(false, textSize)
			var frameHeight float32
			view := ui.NewTester(func(c *ui.Context) {
				c.SetTheme(&a.theme)
				frameHeight = mappingReferenceFrameHeight(a.fonts.caption, mappingRowHeight(c, a))
				settingsContentInsets(ui.Box(c).Fill()).Children(func() { s.mappingSettings(c, a) })
			}, width, windowMinHeight)
			view.Frame()
			preview, hasPreview := view.Find("遥控器预览")
			list, hasList := view.Find("按键设置")
			if !hasPreview || !hasList || math.Abs(float64(preview.H-frameHeight)) > 0.1 ||
				math.Abs(float64(list.H-preview.H)) > 0.1 || math.Abs(float64(list.W/preview.W-mappingListRatio)) > 0.02 {
				t.Fatalf("width=%d text=%d frame=%.1f preview=%+v mapping=%+v", width, textSize, frameHeight, preview, list)
			}
		}
	}
}

func TestCenteredSidebarSymbolsPreserveInkAndShareOpticalCenter(t *testing.T) {
	widths := []int{3, 6, 11, 4}
	sources := make([]image.Image, 0, len(widths)+1)
	maxWidth := 0
	for i, width := range widths {
		img := image.NewNRGBA(image.Rect(0, 0, 18, 18))
		left, top := 1+(i*5)%5, 2+(i*3)%7
		for y := top; y < top+3; y++ {
			for x := left; x < left+width; x++ {
				img.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
			}
		}
		sources = append(sources, img)
		maxWidth = max(maxWidth, width)
	}
	sources = append(sources, image.NewNRGBA(image.Rect(0, 0, 18, 18)))
	centered := centeredSidebarSymbols(sources)
	for i, source := range sources {
		before, after := alphaBounds(source), alphaBounds(centered[i])
		if source.Bounds() != centered[i].Bounds() || before.Empty() != after.Empty() {
			t.Fatalf("symbol %d changed its canvas or emptiness: before=%v after=%v", i, before, after)
		}
		if before.Empty() {
			continue
		}
		if before.Dx() != after.Dx() || before.Min.Y != after.Min.Y || before.Max.Y != after.Max.Y ||
			math.Abs(float64(after.Min.X+after.Max.X-maxWidth)) > 1 {
			t.Fatalf("symbol %d optical bounds before=%v after=%v, widest ink=%d", i, before, after, maxWidth)
		}
	}
}

func alphaBounds(img image.Image) image.Rectangle {
	var ink image.Rectangle
	for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
		for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
			_, _, _, alpha := img.At(x, y).RGBA()
			if alpha != 0 {
				if ink.Empty() {
					ink = image.Rect(x, y, x+1, y+1)
				} else {
					ink = image.Rect(min(ink.Min.X, x), min(ink.Min.Y, y), max(ink.Max.X, x+1), max(ink.Max.Y, y+1))
				}
			}
		}
	}
	return ink
}
