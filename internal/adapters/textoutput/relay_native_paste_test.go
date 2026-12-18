//go:build darwin

package textoutput

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"mimac.local/mimac/internal/testutil"
)

func TestDictationRelayNativePasteFixture(t *testing.T) {
	dir := os.Getenv("MIMAC_RELAY_PASTE_FIXTURE_DIR")
	if dir == "" {
		t.Skip("requires an explicitly launched, test-owned paste fixture")
	}
	pid, err := strconv.ParseInt(os.Getenv("MIMAC_RELAY_PASTE_FIXTURE_PID"), 10, 32)
	if err != nil || pid <= 0 {
		t.Fatal("invalid fixture PID")
	}
	type fixtureState struct {
		PID                              int64
		Focus, Source, Target            string
		Pastes, CommandVDown, CommandVUp int
		PasswordLength                   int
		Opaque, ReadOnly, Second         string
		CopyOnPaste                      bool
	}
	state := func(focus string, ready func(fixtureState) bool) fixtureState {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		var got fixtureState
		for time.Now().Before(deadline) {
			front, err := frontmostProcessID()
			if err != nil || front != int32(pid) {
				t.Fatalf("fixture lost frontmost focus: pid=%d err=%v", front, err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "state.json"))
			if err == nil && json.Unmarshal(data, &got) == nil && got.PID == pid &&
				got.Focus == focus && (ready == nil || ready(got)) {
				return got
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("fixture did not report %s: %+v", focus, got)
		return fixtureState{}
	}
	focus := func(where string) {
		t.Helper()
		command := filepath.Join(dir, "focus")
		testutil.NoError(t, os.WriteFile(command+".next", []byte(where), 0600))
		testutil.NoError(t, os.Rename(command+".next", command))
		state(where, nil)
	}
	api, err := loadNativeAPI()
	testutil.NoError(t, err)
	if api.isProcessTrusted() == 0 || !api.preflightPostEvent() {
		t.Fatal("fixture runner requires existing Accessibility and PostEvent grants")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))
	board := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	initialCount := board.changeCount()
	before, err := board.readItems()
	if err != nil || board.changeCount() != initialCount {
		t.Fatalf("cannot snapshot original clipboard: %v", err)
	}
	initial := []pasteboardItem{
		{{kind: pasteTextType, data: []byte("fixture baseline")}, {kind: "test.fixture.binary", data: []byte{0, 42, 255}}},
		{{kind: "test.fixture.secondary", data: []byte{1, 3, 5}}, {kind: "test.fixture.empty"}},
	}
	newCopy := []pasteboardItem{{{kind: pasteTextType, data: []byte("r5-new-copy")}}}
	t.Cleanup(func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
		defer pool.Send(objc.RegisterName("drain"))
		currentCount := board.changeCount()
		items, err := board.readItems()
		if err != nil {
			t.Errorf("clipboard teardown read: %v", err)
			return
		}
		if samePasteboardItems(items, initial) || samePasteboardItems(items, newCopy) {
			count, err := board.replace(currentCount, before)
			if errors.Is(err, ErrClipboardChanged) {
				return // A later owner remains in control.
			}
			if err != nil {
				t.Errorf("clipboard teardown: %v", err)
				return
			}
			actual, err := board.readItems()
			if board.changeCount() == count && (err != nil || !samePasteboardItems(before, actual)) {
				t.Errorf("clipboard teardown byte verification failed: %v", err)
			}
		}
	})
	if _, err := board.replace(initialCount, initial); err != nil {
		t.Fatalf("could not seed isolated clipboard experiment: %v", err)
	}

	focus("source")
	source, _ := captureRelayEditor(int32(pid))
	if source == nil {
		t.Fatal("the fixture source is unavailable to AX")
	}
	r := &DictationRelay{capture: captureRelayEditor}
	defer r.Close()
	r.target.observe(context.Background(), source, false)
	focus("target")
	const sentence = "换焦点原生粘贴🎙"
	target, err := CaptureFinalDictationTarget()
	// The strict IME policy must not borrow the clipboard when the
	// receiver might still commit. Only owned text may use this route.
	if target != nil {
		target.Close()
		t.Fatal("strict capture accepted a paste-only target")
	}
	if !errors.Is(err, ErrNotEditable) {
		t.Fatalf("strict capture: %v", err)
	}
	target, err = CaptureOwnedDeliveryTarget()
	testutil.NoError(t, err, "owned final capture")
	if !target.target.snapshot.pasteText {
		target.Close()
		t.Fatal("fixture unexpectedly exposes a direct setter")
	}
	target.Close()
	got := r.Settle(sentence, DictationRelayDelivery{Allowed: true, ReceiverStopped: true})
	if got.Delivery != DeliveryConfirmedInserted || !got.Delivered || !got.ClipboardHandled {
		t.Errorf("relay result = %+v", got)
	}
	final := state("target", func(s fixtureState) bool { return s.CommandVUp >= 1 })
	if final.Source != "source" || final.Target != sentence || final.Pastes != 1 || final.CommandVDown != 1 || final.CommandVUp != 1 {
		t.Fatalf("fixture delivery = %+v", final)
	}
	after, err := board.readItems()
	if err != nil || !samePasteboardItems(initial, after) {
		t.Fatal("original clipboard was not restored byte for byte")
	}
	generation := board.changeCount()
	focus("source")
	source, _ = captureRelayEditor(int32(pid))
	if source == nil {
		t.Fatal("the fixture source is unavailable for the password check")
	}
	passwordRelay := &DictationRelay{capture: captureRelayEditor}
	defer passwordRelay.Close()
	passwordRelay.target.observe(context.Background(), source, false)
	focus("password")
	target, err = CaptureFinalDictationTarget()
	if target != nil {
		target.Close()
	}
	if !errors.Is(err, ErrSecureInput) {
		t.Fatalf("password capture: %v", err)
	}
	if got := passwordRelay.Settle(sentence, DictationRelayDelivery{Allowed: true, ReceiverStopped: true}); got.Delivery != DeliveryBlockedBeforeSend || got.Delivered || got.ClipboardHandled {
		t.Fatalf("password delivery reported output: %+v", got)
	}
	final = state("password", nil)
	if final.PasswordLength != 0 || final.Pastes != 1 || board.changeCount() != generation {
		t.Fatalf("password focus mutated fixture or clipboard: %+v", final)
	}
	t.Logf("A→B: %s; exact UTF-16=%t, original unchanged, %d paste and %d/%d key events; restored %d clipboard items byte-for-byte",
		got.Delivery, final.Target == sentence, final.Pastes, final.CommandVDown, final.CommandVUp, len(after))

	for _, where := range []string{"container", "readonly"} {
		focus(where)
		target, err := CaptureFinalDictationTarget()
		if target != nil {
			target.Close()
			t.Fatalf("%s was accepted for output", where)
		}
		if !errors.Is(err, ErrNotEditable) && !errors.Is(err, ErrNoFocusedElement) {
			t.Fatalf("%s preflight: %v", where, err)
		}
		if final := state(where, nil); final.Pastes != 1 || final.CommandVDown != 1 ||
			final.ReadOnly != "read only" || board.changeCount() != generation {
			t.Fatalf("%s preflight caused output", where)
		}
		t.Logf("%s: %s, 0 added key pairs, unchanged clipboard", where, DeliveryBlockedBeforeSend)
	}

	for _, stale := range []string{"second window", "expired target"} {
		focus("target")
		target, err := CaptureOwnedDeliveryTarget()
		testutil.NoError(t, err)
		if stale == "second window" {
			focus("second")
		} else {
			target.target.snapshot.capturedAt = time.Now().Add(-finalTargetLifetime - time.Second)
		}
		_, err = target.InsertFinal(sentence, false)
		if DictationDeliveryStatus(err) != DeliveryBlockedBeforeSend || !errors.Is(err, ErrNoInsertionTarget) {
			t.Errorf("%s insertion: %s %v", stale, DictationDeliveryStatus(err), err)
		}
		target.Close()
		if board.changeCount() != generation {
			t.Fatalf("%s touched the clipboard", stale)
		}
		t.Logf("%s: %s", stale, DictationDeliveryStatus(err))
	}

	focus("opaque")
	target, err = CaptureOwnedDeliveryTarget()
	testutil.NoError(t, err)
	_, err = target.InsertFinal(sentence, false)
	target.Close()
	final = state("opaque", func(s fixtureState) bool { return s.CommandVUp >= 2 })
	if DictationDeliveryStatus(err) != DeliverySentUnverified || !errors.Is(err, ErrSentUnverified) ||
		final.Opaque != sentence || final.Pastes != 2 || final.CommandVDown != 2 || final.CommandVUp != 2 {
		t.Fatalf("unverified paste: status=%s error=%v fixture=%+v", DictationDeliveryStatus(err), err, final)
	}
	t.Logf("opaque: %s; fixture confirms exact output, one added paste and one key pair", DictationDeliveryStatus(err))

	focus("target")
	copyCommand := filepath.Join(dir, "focus")
	testutil.NoError(t, os.WriteFile(copyCommand+".next", []byte("copy-on-paste"), 0600))
	testutil.NoError(t, os.Rename(copyCommand+".next", copyCommand))
	state("target", func(s fixtureState) bool { return s.CopyOnPaste })
	target, err = CaptureOwnedDeliveryTarget()
	testutil.NoError(t, err)
	_, err = target.InsertFinal("续写", true)
	target.Close()
	final = state("target", func(s fixtureState) bool { return s.CommandVUp >= 3 })
	items, readErr := board.readItems()
	if err != nil || readErr != nil || !samePasteboardItems(items, newCopy) || final.Target != sentence+"续写" ||
		final.Pastes != 3 || final.CommandVDown != 3 || final.CommandVUp != 3 {
		t.Fatalf("new clipboard owner: delivery=%v clipboard_read=%v matching_copy=%t fixture=%+v",
			err, readErr, samePasteboardItems(items, newCopy), final)
	}
	t.Logf("user copy: %s; one added paste, new owner preserved", DictationDeliveryStatus(err))
}
