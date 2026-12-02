package main

import (
	"errors"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/platform/siriglass"
)

const voiceOverlaySlot = 160

// The native material's shadow extends beyond its layout slot. Reserve a
// transparent tail; it is not a second surface or a caption container.
const voiceOverlayHeight = voiceOverlaySlot + int(2*windowInset)
const voiceOverlayFrameInterval = time.Second / 30

func voiceHUDPanel(title string, width, height int, draw *ui.Content) mygo.WindowOptions {
	// MyGo's Panel supplies the native nonactivating all-Spaces policy.
	return mygo.WindowOptions{
		Title: title, Width: width, Height: height, Content: draw,
		UseContentSize: true, Panel: true, PanelPointerOnly: true, IgnoreMouseEvents: true,
		Frameless: true, Transparent: true, Hidden: true, DisableResize: true, DisableShadow: true,
	}
}

// MyGo owns the nonactivating panel and frame scheduling. The native adapter
// owns only the material view inside it, never microphone or session state.
type voiceOverlayNative interface {
	UpdateInput(siriglass.InputState) error
	ClearInput() error
	UpdateMeters(bool, float32, siriglass.Meters) error
	Update(bool, float32) error
	Close() error
}

type mygoVoiceOverlay struct {
	window          *mygo.Window
	renderer        voiceOverlayNative
	read            func() voiceOverlayFrame
	failed          func(error)
	frame           voiceOverlayFrame
	trace           *voiceOverlayTrace
	visible, closed bool
	inputAttached   bool // Native observer resource, independent of window visibility.
	nativeVisible   bool // A failed show may also need a matching native hide.
	meters          siriglass.Meters
}

func newVoiceOverlayView(read func() voiceOverlayFrame, failed func(error)) (voiceOverlayView, error) {
	view := &mygoVoiceOverlay{read: read, failed: failed, frame: voiceOverlayFrame{DB: -60}}
	view.window = mygo.NewWindow(voiceHUDPanel("MiMac 语音状态", voiceOverlaySlot, voiceOverlayHeight, ui.View(view.draw)))
	renderer, err := siriglass.Open(view.window.NativeHandle())
	if renderer != nil {
		view.renderer = renderer
	}
	if err != nil {
		return view, err
	}
	view.window.OnClose(func(event *mygo.CloseEvent) {
		view.visible = false
		if view.closed {
			return
		}
		if err := view.renderer.Close(); err != nil {
			event.PreventDefault()
			view.window.Hide()
			view.failed(err)
			return
		}
		view.closed = true
		view.inputAttached = false
	})
	view.window.OnClosed(func() { view.visible = false })
	return view, nil
}

func (v *mygoVoiceOverlay) Update(frame voiceOverlayFrame) error {
	wake := frame.Visible && (!v.visible || v.frame.Token != frame.Token || v.frame.Input.IsRecording != frame.Input.IsRecording)
	if err := v.render(frame); err != nil {
		return err
	}
	if wake {
		v.window.Invalidate()
	}
	return nil
}

func voiceOverlayBounds(area mygo.Rectangle) mygo.Rectangle {
	width, height := voiceOverlaySlot, voiceOverlayHeight
	return mygo.Rectangle{X: area.X + max(0, (area.Width-width)/2), Y: area.Y + max(0, area.Height-height-int(windowInset)), Width: width, Height: height}
}

func (v *mygoVoiceOverlay) render(frame voiceOverlayFrame) error {
	if v.closed || v.window == nil || v.window.IsDestroyed() || v.renderer == nil {
		return errors.New("voice overlay: view is closed")
	}
	if !frame.Visible {
		return v.Hide()
	}
	// This panel is the floating scene. Scene policy belongs to the display
	// adapter, while capture and ownership come from the current Core snapshot.
	frame.Input.SceneMode = "island"
	if err := v.updateNative(frame); err != nil {
		return err
	}
	if !v.visible || v.frame.Token != frame.Token {
		area := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
		if area.Width > 0 && area.Height > 0 {
			v.window.SetBounds(voiceOverlayBounds(area))
		}
	}
	if !v.visible {
		v.window.ShowInactive()
	}
	if v.frame.Label != frame.Label {
		v.window.SetTitle(frame.Label)
	}
	v.visible = true
	v.frame = frame
	return nil
}

// updateNative is separated from AppKit placement so native refusal and
// resource ownership can be checked without creating an event loop or window.
func (v *mygoVoiceOverlay) updateNative(frame voiceOverlayFrame) error {
	var err error
	if v.inputAttached && v.frame.Token != frame.Token {
		err = v.clearNativeInput()
	}
	if err == nil && (!v.inputAttached || v.frame.Input != frame.Input) {
		err = v.renderer.UpdateInput(frame.Input)
		if err == nil {
			v.inputAttached = true
		}
	}
	if err != nil {
		return err
	}
	spectrum := frame.Spectrum
	db := frame.DB
	if !frame.Input.IsRecording {
		spectrum, db = siriglass.Spectrum{}, -60
	}
	meters := siriglass.MetersFromSpectrum(spectrum)
	if v.nativeVisible && v.visible && v.frame.Token == frame.Token && v.meters == meters {
		return nil
	}
	v.nativeVisible = true
	err = v.renderer.UpdateMeters(true, db, meters)
	frame.Spectrum = spectrum
	v.trace.render(frame, err)
	if err != nil {
		return err
	}
	v.meters = meters
	return nil
}

func (v *mygoVoiceOverlay) clearNativeInput() error {
	if !v.inputAttached {
		return nil
	}
	if err := v.renderer.ClearInput(); err != nil {
		return err
	}
	v.inputAttached = false
	return nil
}

func (v *mygoVoiceOverlay) draw(c *ui.Context) {
	// Transparent NSWindow does not clear MyGo's theme-backed content root.
	// Only the embedded native material changes. Repaint at the existing
	// interval without rebuilding the unchanged MyGo layout each time.
	c.Root().Background(ui.Transparent).Draw(func(p *ui.Painter, _ ui.Rect) {
		if v.closed || !v.visible {
			return
		}
		if err := v.render(v.read()); err != nil {
			v.failed(err)
			return
		}
		if interval := voiceSphereFrameInterval(v.frame, c.Preferences().ReduceMotion); interval > 0 {
			p.After(interval)
		}
	})
}

func voiceSphereFrameInterval(frame voiceOverlayFrame, reduce bool) time.Duration {
	if !frame.Visible || !frame.Input.IsRecording {
		return 0
	}
	if reduce {
		return 2 * voiceOverlayFrameInterval
	}
	return voiceOverlayFrameInterval
}

func (v *mygoVoiceOverlay) Hide() error {
	wasVisible, token := v.visible, v.frame.Token
	v.visible = false
	v.frame = voiceOverlayFrame{DB: -60}
	if wasVisible && v.window != nil && !v.window.IsDestroyed() {
		v.window.Hide()
	}
	if v.closed || v.renderer == nil {
		return nil
	}
	needsHide := wasVisible || v.inputAttached || v.nativeVisible
	err := v.clearNativeInput()
	if needsHide {
		hideErr := v.renderer.Update(false, -60)
		if hideErr == nil {
			v.nativeVisible = false
		}
		err = errors.Join(err, hideErr)
	}
	if wasVisible {
		v.trace.hidden(token, err)
	}
	return err
}

func (v *mygoVoiceOverlay) Close() error {
	if v.closed {
		return nil
	}
	v.visible = false
	if v.window != nil && !v.window.IsDestroyed() {
		v.window.Hide()
	}
	if v.renderer != nil {
		if err := v.renderer.Close(); err != nil {
			return err
		}
	}
	v.closed = true
	v.inputAttached = false
	if v.window != nil && !v.window.IsDestroyed() {
		v.window.Close()
	}
	return nil
}
