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
	"structs"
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

// replayNativeFixture sends a known draft and final directly to this process's
// responder. No keyboard event or system input source is used to deliver them.
func replayNativeFixture(window *mygo.Window, sink *imecapture.Sink) error {
	type textRange struct {
		_                structs.HostLayout
		Location, Length uint
	}
	const draft, final = "中间", "中间层"
	responder := objc.Send[objc.ID](objc.ID(window.NativeHandle()), selector("firstResponder"))
	stringClass := objc.ID(objc.GetClass("NSString"))
	implicitRange := textRange{Location: 1<<63 - 1}
	marked := objc.Send[objc.ID](stringClass, selector("stringWithUTF8String:"), draft)
	objc.Send[objc.ID](responder, selector("setMarkedText:selectedRange:replacementRange:"), marked, textRange{Location: uint(ui.UTF16Len(draft))}, implicitRange)
	if receipt := sink.Receipt(); receipt.Revision != 1 || receipt.Complete || receipt.Confirmed != "" {
		return errors.New("synthetic draft did not reach the sink as marked text")
	}
	committed := objc.Send[objc.ID](stringClass, selector("stringWithUTF8String:"), final)
	objc.Send[objc.ID](responder, selector("insertText:replacementRange:"), committed, implicitRange)
	if receipt := sink.Receipt(); receipt.Revision != 2 || !receipt.Complete || receipt.Confirmed != final {
		return errors.New("synthetic commit did not replace the draft with one confirmed result")
	}
	return nil
}

func runProbe(mode string, duration time.Duration, recordText, zeroAlpha bool, frontPID int, replayFixture bool) error {
	switch mode {
	case "hidden", "passive", "panel", "window":
	default:
		return errors.New("mode must be hidden, passive, panel or window")
	}
	if duration < time.Second || duration > 2*time.Minute {
		return errors.New("duration must be between 1s and 2m")
	}
	if frontPID < 0 || (replayFixture && (frontPID <= 0 || mode != "panel")) {
		return errors.New("fixture replay requires panel mode and a positive foreground fixture PID")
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
	var probeErr error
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
		if frontPID > 0 {
			baseline := snapshotProbeFocus(nil)
			validScope := func() bool {
				front, frontErr := runningapp.FrontmostPID()
				source, sourceErr := inputsource.CurrentID()
				return frontErr == nil && sourceErr == nil && front == int32(frontPID) &&
					baseline.InputSource != "" && source == baseline.InputSource
			}
			if !validScope() {
				probeErr = errors.New("foreground fixture or input source is unavailable")
				mygo.App.Quit()
				return
			}
			sink.Guard(func() bool { return validScope() && imecapture.ActiveContext(window) })
		}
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
		if zeroAlpha {
			// MyGo treats zero in WindowOptions as an unspecified initial opacity.
			window.SetOpacity(0)
			emit(imecapture.Event{Kind: "zero-alpha-prepared"})
		}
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
			if finished {
				return
			}
			emit(imecapture.Event{Kind: "window-presented"})
			if replayFixture {
				focus := snapshotProbeFocus(window)
				if focus.FrontPID != int32(frontPID) || !focus.CurrentInputContext {
					probeErr = errors.New("fixture replay requires the expected foreground and the probe's current input context")
					finish("fixture-blocked")
					return
				}
				if probeErr = replayNativeFixture(window, sink); probeErr != nil {
					finish("fixture-failed")
					return
				}
				finish("fixture-complete")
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
	return errors.Join(mygo.App.Run(), traceErr, probeErr)
}

func main() {
	mode := flag.String("mode", "", "hidden, passive, panel (takes keyboard), or window (activates the probe)")
	duration := flag.Duration("duration", 5*time.Second, "capture time between 1s and 2m")
	recordText := flag.Bool("record-text", false, "include the probe's received text in local stdout JSON")
	zeroAlpha := flag.Bool("zero-alpha", false, "set the capture window opacity to zero before showing it")
	frontPID := flag.Int("front-pid", 0, "require this external foreground PID and an unchanged input source for capture")
	replayFixture := flag.Bool("replay-fixture", false, "deliver a fixed synthetic draft and commit to this probe's own responder")
	flag.Parse()
	if err := runProbe(*mode, *duration, *recordText, *zeroAlpha, *frontPID, *replayFixture); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
