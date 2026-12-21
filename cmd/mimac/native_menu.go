package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Defer native menu tracking until the current render completes. Native Click
// commits directly on MyGo's main thread, even if the window becomes occluded.
func (s *shell) popupMenu(menu *mygo.Menu, bounds ui.Rect) {
	window := s.window
	sh := s.sheet
	if sh != nil {
		window, _ = sh.window.(*mygo.Window)
	}
	if s.menuOpen || window == nil || s.closing {
		return
	}
	s.menuOpen = true
	go func() {
		mygo.RunOnMain(func() {
			defer func() { s.menuOpen = false }()
			if s.closing || s.sheet != sh || (sh == nil && s.window != window) || window.IsDestroyed() {
				return
			}
			menu.PopupAt(window, int(bounds.X), int(bounds.Y+bounds.H))
		})
	}()
}
