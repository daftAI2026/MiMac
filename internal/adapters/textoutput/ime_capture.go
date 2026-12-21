// [INPUT] Original editor, commit focus and press clipboard generation.
// [OUTPUT] Verified original evidence and one guarded final insertion.
// [POS] Native capture handoff.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"time"
)

// IMEDictationFocus retains the original input context without a delivery
// lease. InsertFinal acquires a transport after the panel returns the keyboard.
type IMEDictationFocus struct {
	origin     *Target
	observed   *relayField
	commit     *Target
	bindFailed bool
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
		pid: pid, axTimeout: 250 * time.Millisecond, focusOnly: true, ownedText: true,
	})
	if err != nil {
		return nil, err
	}
	focus := &IMEDictationFocus{origin: origin}
	if observer, ok := n.(interface{ captureIMEOriginalEditor(snapshot) relayEditor }); ok && origin.snapshot.imeField {
		if editor := observer.captureIMEOriginalEditor(origin.snapshot); editor != nil {
			before, input, read := readIMEOriginalEditor(editor)
			if read && n.checkFocus(origin.snapshot) == nil {
				focus.observed = &relayField{editor: editor, before: before, anchorInput: input}
			} else {
				editor.close()
			}
		}
	}
	return focus, nil
}

func (f *IMEDictationFocus) CheckFocus() error { return f.origin.CheckFocus() }

func (f *IMEDictationFocus) CanObserveOriginalCommit() bool {
	f.origin.mu.Lock()
	defer f.origin.mu.Unlock()
	return f.observed != nil
}

// OriginalUnchanged requires a positive readback. A missing observation or
// an unrecognized edit cannot prove that the input method wrote nothing.
func (f *IMEDictationFocus) OriginalUnchanged() bool {
	f.origin.mu.Lock()
	defer f.origin.mu.Unlock()
	field := f.observed
	if f.origin.closed || field == nil {
		return false
	}
	current, input, read := readIMEOriginalEditor(field.editor)
	return read && input == field.anchorInput && current == field.before
}

// ObserveOriginalCommit only reads the editor bound before the slot took the
// keyboard. A replacement at the original selection with an unchanged hardware
// input count is evidence that the editor already received the text.
func (f *IMEDictationFocus) ObserveOriginalCommit() string {
	f.origin.mu.Lock()
	defer f.origin.mu.Unlock()
	if f.origin.closed || f.observed == nil {
		return ""
	}
	field := f.observed
	current, input, read := readIMEOriginalEditor(field.editor)
	if !read || input != field.anchorInput {
		return ""
	}
	field.current = current
	return field.anchoredInsertion()
}

func readIMEOriginalEditor(editor relayEditor) (relayDocument, relayInput, bool) {
	focus, ok := editor.(interface{ stillFocused() bool })
	if !ok || !focus.stillFocused() {
		return relayDocument{}, relayInput{}, false
	}
	if keys, ok := editor.(interface{ userKeyHeld() bool }); ok && keys.userKeyHeld() {
		return relayDocument{}, relayInput{}, false
	}
	input := readRelayInput(editor)
	doc, err := editor.read()
	read := err == nil && !doc.composing && !doc.unreadableValue && !doc.unreadableSelection &&
		focus.stillFocused() && input.known && input == readRelayInput(editor)
	return doc, input, read
}

// BindCommitFocus snapshots only the identity and selection of the external
// editor at a native post-release segment. Keep the original editor separately
// for late-write detection. No delivery lease or clipboard is acquired here.
func (f *IMEDictationFocus) BindCommitFocus() error {
	origin := f.origin
	origin.mu.Lock()
	defer origin.mu.Unlock()
	if origin.closed || origin.submitted {
		return ErrNoInsertionTarget
	}
	_ = f.commit.Close()
	f.commit, f.bindFailed = nil, true
	saved := origin.snapshot
	target, err := captureRequestWithContext(context.Background(), origin.native, captureRequest{
		pid: saved.processID, axTimeout: saved.axTimeout, focusOnly: true, ownedText: true,
	})
	if err != nil {
		return err
	}
	next := target.snapshot
	if !next.imeField || next.processID != saved.processID || next.processStart == 0 || next.processStart != saved.processStart || next.window == 0 {
		_ = target.Close()
		return ErrTargetChanged
	}
	f.commit, f.bindFailed = target, false
	return nil
}

func (f *IMEDictationFocus) Close() error {
	f.origin.mu.Lock()
	_ = f.commit.Close()
	f.commit = nil
	if f.observed != nil {
		f.observed.editor.close()
		f.observed = nil
	}
	f.origin.mu.Unlock()
	return f.origin.Close()
}

// HasFieldIdentity reports whether capture identified an editable element.
func (f *IMEDictationFocus) HasFieldIdentity() bool {
	f.origin.mu.Lock()
	defer f.origin.mu.Unlock()
	return !f.origin.closed && f.origin.snapshot.imeField
}

func (f *IMEDictationFocus) InsertFinal(text string, keep bool, allowed func() bool) (bool, error) {
	return f.InsertFinalWithClipboardGuard(text, keep, allowed, nil)
}

func (f *IMEDictationFocus) InsertFinalWithClipboardGuard(text string, keep bool, allowed func() bool, guard *ClipboardGuard) (bool, error) {
	origin := f.origin
	origin.mu.Lock()
	defer origin.mu.Unlock()
	if origin.closed || origin.submitted {
		return false, ErrNoInsertionTarget
	}
	origin.submitted = true
	if f.bindFailed {
		return false, ErrTargetChanged
	}
	saved := origin.snapshot
	if f.commit != nil {
		saved = f.commit.snapshot
	}
	if err := origin.native.checkFocus(saved); err != nil {
		return false, err
	}
	// Bind the short delivery lease after the slot is closed, then match the
	// new snapshot against the last bound process, window, field and selection.
	dest, err := captureRequestWithContext(context.Background(), origin.native, captureRequest{
		pid: saved.processID, axTimeout: saved.axTimeout, finalDelivery: true, ownedText: true,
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
	return dest.insertFinalWithClipboardGuard(text, keep, allowed, guard)
}
