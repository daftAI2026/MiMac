//go:build darwin

package dotscope

import "github.com/ebitengine/purego/objc"

// UseModelWindowAnimation lets the dot model own the entire visual transition.
// Call on the main thread with the NSWindow handle supplied by MyGo.
func UseModelWindowAnimation(window uintptr) {
	const nsWindowAnimationBehaviorNone = 2 // AppKit NSWindow.h
	objc.Send[objc.ID](objc.ID(window), objc.RegisterName("setAnimationBehavior:"), nsWindowAnimationBehaviorNone)
}
