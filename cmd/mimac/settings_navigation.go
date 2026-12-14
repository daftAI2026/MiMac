package main

import (
	"image"
	"image/draw"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	brand "mimac.local/mimac/Assets/Brand"
	"mimac.local/mimac/internal/platform/symbols"
)

func (s *shell) navigationItems(c *ui.Context, a appearance, entries []navigationEntry, symbolPointSize float32, page settingsPage, selectPage func(settingsPage)) {
	list := ui.Column(c).Key("settings-navigation-list").Role(ui.RoleTabList).Label("导航").Gap(spaceXS).FillWidth()
	var selected ui.Rect
	list.Children(func() {
		for _, entry := range entries {
			active := entry.page == page
			bounds := s.navigationItem(c, a, entries, symbolPointSize, entry, active, selectPage)
			if active {
				selected = bounds
			}
		}
	})
	movingSelectionBackground(c, list, selected, a.theme.SurfacePressed, controlRadius, "navigation-selection")
}

func (s *shell) navigationItem(c *ui.Context, a appearance, entries []navigationEntry, symbolPointSize float32, entry navigationEntry, selected bool, selectPage func(settingsPage)) ui.Rect {
	page := entry.page
	row := ui.ButtonBase(c).Key("navigation/"+string(page)).Role(ui.RoleTab).Label(string(page)).AccessSelected(selected).FocusRing(false).Justify(ui.Start).AlignItems(ui.Center).Gap(sidebarLabelGap).
		Padding(spaceXS, spaceMD, spaceXS, sidebarItemInset).MinHeight(navigationHeight).FillWidth().Radius(controlRadius)
	if !selected && row.Hovered() {
		row.Background(a.theme.SurfaceHover)
	}
	if row.Pressed() {
		row.Background(a.theme.SurfacePressed)
	}
	if row.FocusVisible() {
		row.Border(lineWidth, a.theme.Focus)
	}
	row.Children(func() {
		ui.Box(c).Width(settingsIconSize).Height(settingsIconSize).Shrink(0).Justify(ui.Center).AlignItems(ui.Start).Children(func() {
			if icon := s.navigationSymbol(entries, entry.symbol, symbolPointSize, a.theme.Dark); icon != nil {
				ui.Image(c, icon).Width(sidebarIconSize).Height(sidebarIconSize).Fit(ui.Contain).Shrink(0)
			}
		})
		weight := 400
		if selected {
			weight = 600
		}
		ui.Text(c, string(page)).FontSize(a.fonts.body).FontWeight(weight)
	})
	if row.Clicked() && !selected {
		selectPage(page)
		c.Invalidate()
	}
	return row.LayoutBounds()
}

const deviceIconSymbol = "externaldrive"

type navigationEntry struct {
	page   settingsPage
	symbol string
}

var sidebarEntries = []navigationEntry{
	{pageHistory, "clock.arrow.circlepath"},
	{pageMappings, "point.topleft.down.curvedto.point.bottomright.up"},
	{pagePlugins, "puzzlepiece.extension"},
	{pageGeneral, "gearshape"},
}

func (s *shell) navigationSymbol(entries []navigationEntry, name string, symbolPointSize float32, dark bool) *ui.Bitmap {
	key := symbolKey{name: name, dark: dark, size: symbolPointSize, sidebar: true}
	if bitmap, exists := s.navigationSymbols[key]; exists {
		return bitmap
	}
	if s.navigationSymbols == nil {
		s.navigationSymbols = make(map[symbolKey]*ui.Bitmap)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.symbol
	}
	var pixels []image.Image
	var err error
	if symbolPointSize == sidebarIconSize {
		pixels, err = symbols.Images(names, dark, float64(sidebarIconSize), float64(sidebarSymbolWeight))
	} else {
		pixels, err = symbols.ImagesAtNativeSize(names, dark, float64(symbolPointSize), float64(sidebarIconSize), float64(sidebarSymbolWeight))
	}
	var aligned []image.Image
	if err == nil {
		aligned = centeredSidebarSymbols(pixels)
	}
	for i, entry := range entries {
		entryKey := symbolKey{name: entry.symbol, dark: dark, size: symbolPointSize, sidebar: true}
		var bitmap *ui.Bitmap
		if i < len(aligned) {
			bitmap = ui.NewBitmap(aligned[i])
		}
		s.navigationSymbols[entryKey] = bitmap
	}
	return s.navigationSymbols[key]
}

type symbolKey struct {
	name    string
	size    float32
	weight  float64
	dark    bool
	sidebar bool
	tint    ui.Color
}

func (s *shell) systemSymbol(name string, dark bool, size float32, tint ...ui.Color) *ui.Bitmap {
	key := symbolKey{name: name, dark: dark, size: size}
	if len(tint) > 0 {
		key.tint = tint[0]
	}
	return s.symbolBitmap(key)
}

func (s *shell) symbolBitmap(key symbolKey) *ui.Bitmap {
	if s.navigationSymbols == nil {
		s.navigationSymbols = make(map[symbolKey]*ui.Bitmap)
	}
	if bitmap, exists := s.navigationSymbols[key]; exists {
		return bitmap
	}
	var bitmap *ui.Bitmap
	var pixels []image.Image
	var err error
	if key.tint.A != 0 {
		pixels, err = symbols.ImagesInColor([]string{key.name}, key.dark, float64(key.size), key.weight, [4]uint8{key.tint.R, key.tint.G, key.tint.B, key.tint.A})
	} else {
		pixels, err = symbols.Images([]string{key.name}, key.dark, float64(key.size), key.weight)
	}
	if err == nil && len(pixels) == 1 {
		bitmap = ui.NewBitmap(pixels[0])
	}
	s.navigationSymbols[key] = bitmap
	return bitmap
}

// Anchor the widest painted icon at the column's left edge and center every
// other glyph on it. Whole-pixel translations preserve the native raster.
// This runs only once for each cached appearance, never on a draw frame.
func centeredSidebarSymbols(sources []image.Image) []image.Image {
	bounds := make([]image.Rectangle, len(sources))
	maxWidth := 0
	for i, src := range sources {
		r := src.Bounds()
		ink := image.Rectangle{Min: r.Max, Max: r.Min}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if _, _, _, a := src.At(x, y).RGBA(); a != 0 {
					ink.Min.X = min(ink.Min.X, x)
					ink.Min.Y = min(ink.Min.Y, y)
					ink.Max.X = max(ink.Max.X, x+1)
					ink.Max.Y = max(ink.Max.Y, y+1)
				}
			}
		}
		if ink.Empty() {
			ink = image.Rectangle{}
		}
		bounds[i] = ink
		maxWidth = max(maxWidth, ink.Dx())
	}
	out := make([]image.Image, len(sources))
	for i, src := range sources {
		r := src.Bounds()
		dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
		if !bounds[i].Empty() {
			left := (maxWidth - bounds[i].Dx()) / 2
			draw.Draw(dst, dst.Bounds(), src, image.Pt(bounds[i].Min.X-left, r.Min.Y), draw.Src)
		}
		out[i] = dst
	}
	return out
}

func (s *shell) settingsEntry(c *ui.Context, a appearance, open func()) {
	selected := s.page == pageAbout
	if s.brandMark == nil {
		s.brandMark = ui.MustParseSVG([]byte(brand.SVG))
	}
	row := ui.ButtonBase(c).Label("关于 MiMac").AccessSelected(selected).FocusRing(false).
		Justify(ui.Start).AlignItems(ui.Center).Gap(sidebarLabelGap).
		Padding(0, spaceMD, 0, sidebarItemInset).MinHeight(navigationHeight).
		FillWidth().Radius(controlRadius).Cursor(ui.CursorPointer)
	if selected {
		row.Background(a.theme.SurfacePressed)
	} else if row.Hovered() {
		row.Background(a.theme.SurfaceHover)
	}
	if row.Pressed() {
		row.Background(a.theme.SurfacePressed)
	}
	if row.FocusVisible() {
		row.Border(lineWidth, a.theme.Focus)
	}
	row.Children(func() {
		ui.Icon(c, s.brandMark).FontSize(settingsIconSize).TextColor(a.theme.Text)
		ui.Text(c, mygo.App.Name()).FontSize(a.fonts.body).TextColor(a.theme.Text)
	})
	if row.Clicked() {
		open()
	}
}
