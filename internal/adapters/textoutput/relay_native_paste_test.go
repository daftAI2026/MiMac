//go:build darwin

package textoutput

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"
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
		PID                   int64
		Focus, Source, Target string
		Pastes, CommandVDown  int
		PasswordLength        int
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
		if err := os.WriteFile(command+".next", []byte(where), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(command+".next", command); err != nil {
			t.Fatal(err)
		}
		state(where, nil)
	}
	api, err := loadNativeAPI()
	if err != nil {
		t.Fatal(err)
	}
	if api.isProcessTrusted() == 0 || !api.preflightPostEvent() {
		t.Fatal("fixture runner requires existing Accessibility and PostEvent grants")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))
	board := nativePasteboard(objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard")))
	before, err := board.readItems()
	if err != nil {
		t.Fatal(err)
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
	if err != nil {
		t.Fatalf("final capture: %v", err)
	}
	if !target.target.snapshot.pasteText {
		target.Close()
		t.Fatal("fixture unexpectedly exposes a direct setter")
	}
	target.Close()
	got := r.Settle(sentence, DictationRelayDelivery{Allowed: true, ReceiverStopped: true})
	if !got.Delivered || !got.ClipboardHandled {
		t.Errorf("relay result = %+v", got)
	}
	final := state("target", func(s fixtureState) bool { return s.Pastes > 0 })
	if final.Source != "source" || final.Target != sentence || final.Pastes != 1 {
		t.Fatalf("fixture delivery = %+v", final)
	}
	after, err := board.readItems()
	if err != nil || !reflect.DeepEqual(before, after) {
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
	if got := passwordRelay.Settle(sentence, DictationRelayDelivery{Allowed: true, ReceiverStopped: true}); got.Delivered || got.ClipboardHandled {
		t.Fatalf("password delivery reported output: %+v", got)
	}
	final = state("password", nil)
	if final.PasswordLength != 0 || final.Pastes != 1 || board.changeCount() != generation {
		t.Fatalf("password focus mutated fixture or clipboard: %+v", final)
	}
	t.Logf("native destination = %q; original field unchanged; paste actions = %d, Cmd+V down = %d; original clipboard restored (%d items); password length = %d",
		final.Target, final.Pastes, final.CommandVDown, len(before), final.PasswordLength)
}
