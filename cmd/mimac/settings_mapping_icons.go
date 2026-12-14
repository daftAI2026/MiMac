// [INPUT] A mapping choice and the brand artwork used by the plugin catalog.
// [OUTPUT] A cached icon for the native voice menu.
// [POS] Mapping menu artwork. Keep CLAUDE.md in sync.
package main

import (
	"bytes"
	"image/png"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/platform/symbols"
)

var mappingMenuArtwork = struct {
	sync.Mutex
	icons map[string]*mygo.MenuIcon
}{icons: make(map[string]*mygo.MenuIcon)}

func (s *shell) mappingVoiceMenuIcon(choice mappingVoiceChoice) *mygo.MenuIcon {
	symbol := "waveform"
	if choice.tool != nil && choice.provider == (speechProvider{}) && choice.offlineID == "" {
		symbol = choice.tool.systemArtwork
		if symbol == "" {
			if icon := s.voiceToolMenuIcon(choice.tool); icon != nil {
				return icon
			}
			symbol = "app"
		}
	}

	asset := providerArtwork(choice.artwork)
	key := choice.artwork
	if asset == nil {
		if s.window == nil {
			return nil
		}
		key = symbol
	}
	mappingMenuArtwork.Lock()
	defer mappingMenuArtwork.Unlock()
	if icon, exists := mappingMenuArtwork.icons[key]; exists {
		return icon
	}
	var icon *mygo.MenuIcon
	if asset != nil {
		icon, _ = mygo.NewMenuIconSVG(asset, !strings.HasSuffix(choice.artwork, "-color.svg"))
	} else if images, err := symbols.Images([]string{symbol}, false, 16, 0); err == nil && len(images) == 1 {
		var data bytes.Buffer
		if png.Encode(&data, images[0]) == nil {
			icon, _ = mygo.NewMenuIcon(data.Bytes(), true)
		}
	}
	mappingMenuArtwork.icons[key] = icon
	return icon
}
