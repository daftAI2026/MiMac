//go:build darwin

package imecapture

import (
	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func send[T any](receiver objc.ID, name string) T {
	return objc.Send[T](receiver, objc.RegisterName(name))
}

// ActiveContext verifies the current AppKit input context belongs to this
// window's key responder. Existence of a local inputContext alone is weaker.
func ActiveContext(window *mygo.Window) bool {
	return activeContext(window) != 0
}

func activeContext(window *mygo.Window) objc.ID {
	if window == nil || !window.IsFocused() {
		return 0
	}
	native := objc.ID(window.NativeHandle())
	if native == 0 {
		return 0
	}
	responder := send[objc.ID](native, "firstResponder")
	if responder == 0 || !objc.Send[bool](responder, objc.RegisterName("conformsToProtocol:"), objc.GetProtocol("NSTextInputClient")) {
		return 0
	}
	context := send[objc.ID](responder, "inputContext")
	if context == 0 || context != send[objc.ID](objc.ID(objc.GetClass("NSTextInputContext")), "currentInputContext") {
		return 0
	}
	return context
}

// OpenPanel, the closer and the ownership check belong to the MyGo owner thread.
// validate must confirm the expected foreground process and input source.
func OpenPanel(sink *Sink, validate func() bool, interrupt func(string), shortcutEvent func(uintptr) bool) (closePanel func(), ownsKeyboard func() bool) {
	window := mygo.NewWindow(mygo.WindowOptions{
		Title: "MiMac Input Method Capture", Width: 48, Height: 24, Hidden: true,
		Panel: true, Frameless: true, Transparent: true, Opacity: 0.01, IgnoreMouseEvents: true,
		Content: ui.View(func(c *ui.Context) {
			c.Root().Background(ui.Transparent)
			ui.Box(c).Size(48, 24).Key("capture").HandleTextInput(sink).AutoFocus()
		}),
	})
	off := window.OnBlur(func() { interrupt("blur") })
	// This slot receives asynchronous IME edits. AppKit key-down edits could
	// equally be ordinary typing. Retire the slot before the surface can
	// attribute that keyboard event's text to dictation.
	const keyDownMask = 1 << 10 // NSEventMaskKeyDown
	eventClass := objc.ID(objc.GetClass("NSEvent"))
	handler := objc.NewBlock(func(_ objc.Block, event objc.ID) objc.ID {
		eventWindow := send[objc.ID](event, "window")
		ourEvent := eventWindow == objc.ID(window.NativeHandle()) || (eventWindow == 0 && window.IsFocused())
		if ourEvent && !shortcutEvent(send[uintptr](event, "CGEvent")) {
			interrupt("key_down")
		}
		return event
	})
	monitor := objc.Send[objc.ID](eventClass, objc.RegisterName("addLocalMonitorForEventsMatchingMask:handler:"), uint64(keyDownMask), handler)
	handler.Release()
	close := func() {
		off()
		if monitor != 0 {
			objc.Send[objc.ID](eventClass, objc.RegisterName("removeMonitor:"), monitor)
		}
		window.Destroy()
	}
	window.Show()
	context := activeContext(window)
	if monitor == 0 || context == 0 || !validate() {
		close()
		return nil, nil
	}
	// A key panel's current context can still receive plain text on the first
	// key. Explicitly activate the capture client before accepting IME edits.
	send[objc.ID](context, "activate")
	if activeContext(window) != context || !validate() || !sink.Arm() {
		close()
		return nil, nil
	}
	return close, func() bool { return activeContext(window) == context }
}
