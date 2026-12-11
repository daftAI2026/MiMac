//go:build darwin

package textoutput

import (
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

type windowEditorResult struct {
	Text           string
	Pastes         int
	Down           int
	Up             int
	PasswordLength int
}

func matrixPasteboard(t *testing.T) nativePasteboard {
	t.Helper()
	runtime.LockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	t.Cleanup(func() {
		pool.Send(objc.RegisterName("drain"))
		runtime.UnlockOSThread()
	})
	return nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
}

func assertMatrixClipboard(t *testing.T, board nativePasteboard, want []pasteboardItem) {
	t.Helper()
	got, err := board.readItems()
	if err != nil || !samePasteboardItems(want, got) {
		t.Fatalf("pasteboard items differ from the byte snapshot: %v", err)
	}
}

// Seed only after preserving all existing data. Cleanup restores the user's
// snapshot only if this test's synthetic items are still present.
func seedMatrixPasteboard(t *testing.T) (nativePasteboard, []pasteboardItem) {
	t.Helper()
	board := matrixPasteboard(t)
	generation := board.changeCount()
	before, err := board.readItems()
	if err != nil || board.changeCount() != generation {
		t.Fatalf("could not snapshot original clipboard: %v", err)
	}
	seed := []pasteboardItem{
		{{kind: pasteTextType, data: []byte("matrix original")}, {kind: "test.matrix.binary", data: []byte{0, 42, 255}}},
		{{kind: "test.matrix.secondary", data: []byte{1, 3, 5}}, {kind: "test.matrix.empty"}},
	}
	if _, err := board.replace(generation, seed); err != nil {
		t.Fatalf("could not seed clipboard: %v", err)
	}
	t.Cleanup(func() {
		count := board.changeCount()
		current, err := board.readItems()
		if err != nil {
			t.Errorf("read clipboard at cleanup: %v", err)
			return
		}
		if !samePasteboardItems(seed, current) {
			return // Another copy or a failed restore owns the clipboard.
		}
		if _, err = board.replace(count, before); err != nil {
			if !errors.Is(err, errPasteboardChanged) {
				t.Errorf("restore clipboard at cleanup: %v", err)
			}
			return
		}
		assertMatrixClipboard(t, board, before)
	})
	assertMatrixClipboard(t, board, seed)

	return board, seed
}

func runOwnedWindowMatrix(t *testing.T, pid int32, command func(string, string) matrixResult, sentence string) {
	api, err := loadNativeAPI()
	if err != nil {
		t.Fatal(err)
	}
	board, seed := seedMatrixPasteboard(t)

	focusRole := func(want string) {
		t.Helper()
		front, err := frontmostProcessID()
		if err != nil || front != pid {
			t.Fatalf("fixture lost frontmost focus: pid=%d err=%v", front, err)
		}
		element, owner, err := focusedElementWithTimeout(api, pid, 250*time.Millisecond)
		if err != nil || owner != pid {
			t.Fatalf("could not get fixture focused element: pid=%d err=%v", owner, err)
		}
		defer api.cfRelease(element)
		role, err := api.requiredAttribute(element, "AXRole")
		if err != nil {
			t.Fatal(err)
		}
		defer api.cfRelease(role)
		if !api.stringEquals(role, want) {
			t.Fatalf("fixture focus did not expose %s", want)
		}
		if want == "AXWindow" {
			for _, attr := range []string{"AXIsEditable", "AXSelectedTextRange"} {
				ref, err := api.optionalAttribute(element, attr)
				if ref != 0 {
					api.cfRelease(ref)
				}
				if err != nil || ref != 0 {
					t.Fatalf("window unexpectedly exposes %s: %v", attr, err)
				}
			}
		}
	}
	expectBlocked := func(capture func() (*DictationTarget, error), want error) {
		t.Helper()
		target, err := capture()
		if target != nil {
			target.Close()
			t.Fatal("negative control acquired a delivery target")
		}
		if DictationDeliveryStatus(err) != DeliveryBlockedBeforeSend || !errors.Is(err, want) {
			t.Fatalf("negative control: %s, %v", DictationDeliveryStatus(err), err)
		}
	}

	command("reset", "window")
	focusRole("AXWindow")
	generation := board.changeCount()
	expectBlocked(CaptureFinalDictationTarget, ErrNotEditable)
	if after := command("snapshot", "window").WindowEditor; after != (windowEditorResult{}) || board.changeCount() != generation {
		t.Fatalf("legacy path changed the fixture or clipboard: %+v", after)
	}
	t.Log("RED legacy capture: blocked_before_send (available-to-copy in direct completion), 0 pastes, 0/0 key events, clipboard generation unchanged")

	target, err := CaptureOwnedDeliveryTarget()
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	handled, err := target.InsertFinal(sentence, false)
	if !handled || DictationDeliveryStatus(err) != DeliverySentUnverified {
		t.Fatalf("owned final delivery: handled=%t, status=%s, error=%v", handled, DictationDeliveryStatus(err), err)
	}
	if _, err := target.InsertFinal(sentence, false); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatalf("duplicate delivery: %v", err)
	}
	want := windowEditorResult{Text: sentence, Pastes: 1, Down: 1, Up: 1}
	if after := command("snapshot", "window").WindowEditor; after != want {
		t.Fatalf("owned final delivery did not paste exactly once: %+v", after)
	}
	assertMatrixClipboard(t, board, seed)
	t.Log("GREEN owned capture: sent_unverified, exact text, 1 paste, 1/1 key events, 2 items / 4 formats restored byte for byte")

	// Exercise the same target through the IME origin and rebind path.
	origin, err := CaptureIMEDictationFocus(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	handled, err = origin.InsertFinal(sentence, false, func() bool { return true })
	if !handled || DictationDeliveryStatus(err) != DeliverySentUnverified {
		t.Fatalf("IME slot delivery: handled=%t, status=%s, error=%v", handled, DictationDeliveryStatus(err), err)
	}
	want = windowEditorResult{Text: sentence + sentence, Pastes: 2, Down: 2, Up: 2}
	if after := command("snapshot", "window").WindowEditor; after != want {
		t.Fatalf("IME origin did not paste exactly once: %+v", after)
	}
	assertMatrixClipboard(t, board, seed)

	generation = board.changeCount()
	for _, tc := range []struct {
		name string
		run  func()
	}{
		{"NSSecureTextField", func() {
			command("reset", "secure")
			expectBlocked(CaptureOwnedDeliveryTarget, ErrSecureInput)
		}},
		{"AXButton", func() {
			command("focus", "button")
			focusRole("AXButton")
			expectBlocked(CaptureOwnedDeliveryTarget, ErrNotEditable)
		}},
		{"SecureEventInput", func() {
			command("focus", "window")
			focusRole("AXWindow")
			command("secure_event_input", "enable")
			defer command("secure_event_input", "disable")
			if !secureEventInputEnabled(api) {
				t.Fatal("EnableSecureEventInput was not observable")
			}
			expectBlocked(CaptureOwnedDeliveryTarget, ErrSecureInput)
		}},
	} {
		tc.run()
		if after := command("snapshot", "").WindowEditor; after != want || board.changeCount() != generation {
			t.Fatalf("%s changed fixture or clipboard: %+v", tc.name, after)
		}
		t.Logf("%s: blocked_before_send, 0 additional pastes or key events, clipboard generation unchanged", tc.name)
	}
	assertMatrixClipboard(t, board, seed)
}

// Finder can be checked once the last fixture has exited and macOS has
// returned it to the foreground. This test never opens or edits a Finder window.
func TestNativeFinderBlocksOwnedDelivery(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_FINDER_NEGATIVE") != "1" {
		t.Skip("requires real Finder in the foreground")
	}
	if _, err := loadNativeAPI(); err != nil {
		t.Fatal(err)
	}
	board := matrixPasteboard(t)
	pid, err := frontmostProcessID()
	if err != nil {
		t.Fatal(err)
	}
	app := runningApplication(pid)
	bundle := cstrings.NSStringToString(app.Send(objc.RegisterName("bundleIdentifier")))
	if bundle != "com.apple.finder" {
		t.Fatalf("Finder is not in the foreground: pid=%d bundle=%q", pid, bundle)
	}
	before := board.changeCount()
	target, err := CaptureOwnedDeliveryTarget()
	if target != nil {
		target.Close()
		t.Fatal("Finder acquired a delivery target")
	}
	if DictationDeliveryStatus(err) != DeliveryBlockedBeforeSend || !errors.Is(err, ErrNotEditable) || board.changeCount() != before {
		t.Fatalf("Finder control: %s, %v, clipboard changed=%t", DictationDeliveryStatus(err), err, board.changeCount() != before)
	}
	t.Logf("real Finder PID %d: blocked_before_send, capture stopped before output, clipboard generation unchanged", pid)
}
