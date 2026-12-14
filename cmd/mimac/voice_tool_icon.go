// [INPUT] Discovered bundle identity and the adapter's fallback artwork.
// [OUTPUT] Cached settings and native menu icons for the same application.
// [POS] Voice tool artwork lookup. Keep CLAUDE.md in sync.
package main

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/voicetools"
)

type voiceToolIcon struct {
	path, version string
	location      voicetools.State
	bitmap        *ui.Bitmap
	menu          *mygo.MenuIcon
	menuLoaded    bool
	cancel        context.CancelFunc
}

func (s *shell) voiceToolArtwork(c *ui.Context, a appearance, tool *voiceTool) {
	var icon *ui.Bitmap
	if tool.systemArtwork != "" {
		icon = s.systemSymbol(tool.systemArtwork, a.theme.Dark, settingsIconSize)
	} else {
		icon = s.voiceToolIcon(tool)
	}
	if icon == nil {
		icon = s.systemSymbol("app", a.theme.Dark, settingsIconSize)
	}
	if icon != nil {
		ui.Image(c, icon).Width(settingsIconSize).Height(settingsIconSize).Fit(ui.Contain).Shrink(0)
	}
}

// Cache only view assets. Discovery owns application identity and location;
// MyGo asks the system for its icon without launching the application.
func (s *shell) voiceToolIcon(tool *voiceTool) *ui.Bitmap {
	if s.voiceToolIcons == nil {
		s.voiceToolIcons = make(map[string]*voiceToolIcon)
	}
	cached := s.voiceToolIcons[tool.id]
	if tool.busy {
		if cached == nil {
			cached = &voiceToolIcon{bitmap: loadVoiceToolIcon("", tool.fallbackIconPNG)}
			s.voiceToolIcons[tool.id] = cached
		}
		return cached.bitmap
	}
	if !tool.active {
		if cached == nil {
			cached = &voiceToolIcon{bitmap: loadVoiceToolIcon("", tool.fallbackIconPNG)}
			s.voiceToolIcons[tool.id] = cached
			if s.onboarding.window == nil || s.onboarding.step != onboardingStepVoice {
				s.locateVoiceToolIcon(tool, cached)
			}
		}
		return cached.bitmap
	}

	path, version := tool.snapshot.AppPath, tool.snapshot.Version
	if cached != nil && cached.cancel == nil && cached.path == path && cached.version == version {
		return cached.bitmap
	}
	if cached != nil && cached.cancel != nil {
		cached.cancel()
	}
	cached = &voiceToolIcon{path: path, version: version, bitmap: loadVoiceToolIcon(path, tool.fallbackIconPNG)}
	s.voiceToolIcons[tool.id] = cached
	return cached.bitmap
}

// Disabled adapters expose only bundle metadata for artwork. Their configuration
// discovery and actions stay disabled. Late results belong to this view cache.
func (s *shell) locateVoiceToolIcon(tool *voiceTool, icon *voiceToolIcon) {
	if tool.locateApplication == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	icon.cancel = cancel
	locate, locator, id, fallback := tool.locateApplication, s.toolLocator, tool.id, tool.fallbackIconPNG
	go func() {
		defer cancel()
		bundle, state, err := locate(ctx, locator)
		mygo.RunOnMain(func() {
			if ctx.Err() != nil || s.closing || s.voiceToolIcons[id] != icon {
				return
			}
			icon.cancel = nil
			icon.location = state
			if err == nil && state == voicetools.Ready {
				icon.path, icon.version = bundle.Path, bundle.Version
				icon.bitmap = loadVoiceToolIcon(bundle.Path, fallback)
				icon.menu, icon.menuLoaded = nil, false
			}
			s.invalidateDeviceView()
		})
	}()
}

func voiceToolIconPNG(path string) []byte {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".app") {
		return nil
	}
	data, _ := mygo.Shell.FileIcon(path, int(settingsIconSize*2))
	return data
}

func (s *shell) voiceToolMenuIcon(tool *voiceTool) *mygo.MenuIcon {
	s.voiceToolIcon(tool)
	cached := s.voiceToolIcons[tool.id]
	if !cached.menuLoaded {
		cached.menuLoaded = true
		if data := voiceToolIconPNG(cached.path); len(data) != 0 {
			cached.menu, _ = mygo.NewMenuIcon(data, false)
		}
		if cached.menu == nil && len(tool.fallbackIconPNG) != 0 {
			cached.menu, _ = mygo.NewMenuIcon(tool.fallbackIconPNG, false)
		}
	}
	return cached.menu
}

func loadVoiceToolIcon(path string, fallback []byte) *ui.Bitmap {
	if data := voiceToolIconPNG(path); len(data) != 0 {
		if bitmap, err := ui.DecodeBitmap(data); err == nil {
			return bitmap
		}
	}
	if len(fallback) == 0 {
		return nil
	}
	bitmap, _ := ui.DecodeBitmap(fallback)
	return bitmap
}
