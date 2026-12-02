package textoutput

import (
	"context"
	"time"
)

// IMEDictationFocus retains the original input context without a delivery
// lease. InsertFinal acquires a transport after the panel returns the keyboard.
type IMEDictationFocus struct {
	origin *Target
}

type imeFocusNative interface {
	native
	sameIMEFocus(snapshot, snapshot) bool
}

func CaptureIMEDictationFocus(pid int32) (*IMEDictationFocus, error) {
	if pid <= 0 {
		return nil, ErrNoFrontmostApp
	}
	return captureIMEDictationFocus(defaultNative(), pid)
}

func captureIMEDictationFocus(n native, pid int32) (*IMEDictationFocus, error) {
	if _, ok := n.(imeFocusNative); !ok {
		return nil, ErrUnsupported
	}
	origin, err := captureRequestWithContext(context.Background(), n, captureRequest{
		pid: pid, axTimeout: 250 * time.Millisecond, focusOnly: true,
	})
	if err != nil {
		return nil, err
	}
	return &IMEDictationFocus{origin: origin}, nil
}

func (f *IMEDictationFocus) CheckFocus() error { return f.origin.CheckFocus() }
func (f *IMEDictationFocus) Close() error      { return f.origin.Close() }

func (f *IMEDictationFocus) InsertFinal(text string, keep bool, allowed func() bool) (bool, error) {
	origin := f.origin
	origin.mu.Lock()
	defer origin.mu.Unlock()
	if origin.closed || origin.submitted {
		return false, ErrNoInsertionTarget
	}
	origin.submitted = true
	saved := origin.snapshot
	if saved.selection == 0 {
		return false, ErrNoInsertionTarget
	}
	if err := origin.native.checkFocus(saved); err != nil {
		return false, err
	}
	// Bind the short delivery lease after the slot is closed, then match the
	// new snapshot against the process, window, field and selection at key-down.
	dest, err := captureRequestWithContext(context.Background(), origin.native, captureRequest{
		pid: saved.processID, axTimeout: saved.axTimeout, finalDelivery: true,
	})
	if err != nil {
		return false, err
	}
	defer dest.Close()
	if !origin.native.(imeFocusNative).sameIMEFocus(saved, dest.snapshot) {
		return false, ErrTargetChanged
	}
	if err := origin.native.checkFocus(saved); err != nil {
		return false, err
	}
	return dest.insertFinalGuarded(text, keep, allowed)
}
