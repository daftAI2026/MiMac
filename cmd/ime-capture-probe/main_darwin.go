//go:build darwin

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/imecapture"
	"mimac.local/mimac/internal/platform/inputsource"
	"mimac.local/mimac/internal/platform/runningapp"
)

const probeBundleID = "dev.mimac.imecaptureprobe"

type probeFocus struct {
	FrontPID            int32   `json:"front_pid"`
	FrontError          string  `json:"front_error,omitempty"`
	InputSource         string  `json:"input_source,omitempty"`
	InputSourceError    string  `json:"input_source_error,omitempty"`
	AppActive           bool    `json:"app_active"`
	Key                 bool    `json:"key"`
	Main                bool    `json:"main"`
	Visible             bool    `json:"visible"`
	MouseTransparent    bool    `json:"mouse_transparent"`
	Nonactivating       bool    `json:"nonactivating"`
	Opacity             float64 `json:"opacity"`
	WindowNumber        int     `json:"window_number"`
	TextResponder       bool    `json:"text_responder"`
	CurrentInputContext bool    `json:"current_input_context"`
	ResponderHasContext bool    `json:"responder_has_context"`
}

type probeRecord struct {
	Kind      string     `json:"kind"`
	At        time.Time  `json:"at"`
	ElapsedNS int64      `json:"elapsed_ns"`
	Mode      string     `json:"mode"`
	PID       int        `json:"pid"`
	Bytes     int        `json:"bytes,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
	Text      *string    `json:"text,omitempty"`
	Focus     probeFocus `json:"focus"`
}

func selector(name string) objc.SEL { return objc.RegisterName(name) }

func sharedApplication() objc.ID {
	return objc.Send[objc.ID](objc.ID(objc.GetClass("NSApplication")), selector("sharedApplication"))
}

func snapshotProbeFocus(window *mygo.Window) probeFocus {
	front, frontErr := runningapp.FrontmostPID()
	source, sourceErr := inputsource.CurrentID()
	snapshot := probeFocus{
		FrontPID: front, InputSource: source,
		AppActive: objc.Send[bool](sharedApplication(), selector("isActive")),
	}
	if frontErr != nil {
		snapshot.FrontError = frontErr.Error()
	}
	if sourceErr != nil {
		snapshot.InputSourceError = sourceErr.Error()
	}
	if window == nil {
		return snapshot
	}
	native := objc.ID(window.NativeHandle())
	responder := objc.Send[objc.ID](native, selector("firstResponder"))
	protocol := objc.GetProtocol("NSTextInputClient")
	snapshot.Key = window.IsFocused()
	snapshot.CurrentInputContext = imecapture.ActiveContext(window)
	snapshot.Main = objc.Send[bool](native, selector("isMainWindow"))
	snapshot.Visible = objc.Send[bool](native, selector("isVisible"))
	snapshot.MouseTransparent = objc.Send[bool](native, selector("ignoresMouseEvents"))
	// NSWindowStyleMaskNonactivatingPanel, from the AppKit SDK.
	snapshot.Nonactivating = objc.Send[uint](native, selector("styleMask"))&(1<<7) != 0
	snapshot.Opacity = objc.Send[float64](native, selector("alphaValue"))
	snapshot.WindowNumber = objc.Send[int](native, selector("windowNumber"))
	snapshot.TextResponder = objc.Send[bool](responder, selector("conformsToProtocol:"), protocol)
	if snapshot.TextResponder {
		snapshot.ResponderHasContext = objc.Send[objc.ID](responder, selector("inputContext")) != 0
	}
	return snapshot
}

func runProbe(mode string, duration time.Duration, recordText bool) error {
	switch mode {
	case "hidden", "passive", "panel", "window":
	default:
		return errors.New("mode must be hidden, passive, panel or window")
	}
	if duration < time.Second || duration > 2*time.Minute {
		return errors.New("duration must be between 1s and 2m")
	}
	bundle := objc.Send[objc.ID](objc.ID(objc.GetClass("NSBundle")), selector("mainBundle"))
	identity := objc.Send[objc.ID](bundle, selector("bundleIdentifier"))
	if objc.Send[string](identity, selector("UTF8String")) != probeBundleID {
		return fmt.Errorf("probe requires the %s diagnostic bundle", probeBundleID)
	}
	if !mygo.App.RequestSingleInstanceLock() {
		return errors.New("diagnostic bundle is already running")
	}

	var window *mygo.Window
	var traceErr error
	var expiry *time.Timer
	start := time.Now()
	encoder := json.NewEncoder(os.Stdout)
	emit := func(event imecapture.Event) {
		if traceErr != nil {
			return
		}
		now := time.Now()
		result := probeRecord{
			Kind: event.Kind, At: now.UTC(), ElapsedNS: now.Sub(start).Nanoseconds(),
			Mode: mode, PID: os.Getpid(), Focus: snapshotProbeFocus(window),
		}
		if event.Kind == "insert" || event.Kind == "marked" {
			digest := sha256.Sum256([]byte(event.Text))
			result.Bytes, result.SHA256 = len(event.Text), hex.EncodeToString(digest[:])
			if recordText {
				result.Text = &event.Text
			}
		}
		traceErr = encoder.Encode(result)
	}
	sink := imecapture.NewSink(emit)

	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.WhenReady(func() {
		emit(imecapture.Event{Kind: "before-window"})
		window = mygo.NewWindow(mygo.WindowOptions{
			Title: "IME Capture Probe", Width: 48, Height: 24, Hidden: true,
			Panel: mode != "window", PanelPointerOnly: mode == "passive",
			Frameless: true, Transparent: true, Opacity: 0.01, IgnoreMouseEvents: true,
			Content: ui.View(func(c *ui.Context) {
				c.Root().Background(ui.Transparent)
				ui.Box(c).Size(48, 24).Key("capture").HandleTextInput(sink).AutoFocus()
			}),
		})
		window.OnFocus(func() {
			if (mode == "panel" || mode == "window") && window.IsFocused() && sink.Arm() {
				emit(imecapture.Event{Kind: "focus"})
			}
		})
		finished := false
		finish := func(reason string) {
			if finished {
				return
			}
			finished = true
			sink.Close()
			emit(imecapture.Event{Kind: reason})
			window.Destroy()
			window = nil
			emit(imecapture.Event{Kind: "after-destroy"})
			mygo.App.Quit()
		}
		window.OnBlur(func() {
			sink.Close()
			emit(imecapture.Event{Kind: "blur"})
			// Close outside the AppKit key-window notification.
			go mygo.RunOnMain(func() { finish("focus-lost") })
		})
		switch mode {
		case "passive":
			window.ShowInactive()
		case "panel", "window":
			window.Show()
		}
		go mygo.RunOnMain(func() {
			if !finished {
				emit(imecapture.Event{Kind: "window-presented"})
			}
		})
		expiry = time.AfterFunc(duration, func() { mygo.RunOnMain(func() { finish("timeout") }) })
	})
	mygo.App.OnQuit(func() {
		if expiry != nil {
			expiry.Stop()
		}
		sink.Close()
	})
	return errors.Join(mygo.App.Run(), traceErr)
}

func main() {
	mode := flag.String("mode", "", "hidden, passive, panel (takes keyboard), or window (activates the probe)")
	duration := flag.Duration("duration", 5*time.Second, "capture time between 1s and 2m")
	recordText := flag.Bool("record-text", false, "include the probe's received text in local stdout JSON")
	flag.Parse()
	if err := runProbe(*mode, *duration, *recordText); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
