//go:build darwin

// [INPUT] Explicit native editor fixture and synthetic fallback.
// [OUTPUT] One verified editor write or manual retrieval for an opaque destination.
// [POS] Native capture settlement checks.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/runningapp"
	"mimac.local/mimac/internal/testutil"
)

type matrixWindowEditor struct {
	Text             string
	Pastes, Down, Up int
	PasswordLength   int
}
type fixtureResult struct {
	Seq, PID     int
	Error        string
	TextView     string
	WindowEditor matrixWindowEditor
	Other        string
	Web          map[string]string
}

func nativeFixtureCommands(t *testing.T) (int, func(*testing.T, string, string) fixtureResult) {
	t.Helper()
	dir := os.Getenv("MIMAC_TEXT_MATRIX_DIR")
	if dir == "" {
		t.Skip("requires the explicit TextMatrix fixture")
	}
	pidFile, err := os.ReadFile(filepath.Join(dir, "pid"))
	testutil.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidFile)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid fixture PID: %q", pidFile)
	}

	var result fixtureResult
	if data, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
		testutil.NoError(t, json.Unmarshal(data, &result))
	}
	seq := result.Seq
	command := func(t *testing.T, action, target string) fixtureResult {
		t.Helper()
		seq++
		data, err := json.Marshal(map[string]any{"seq": seq, "action": action, "target": target})
		testutil.NoError(t, err)
		path := filepath.Join(dir, "command.json")
		testutil.NoError(t, os.WriteFile(path+".tmp", data, 0600))
		testutil.NoError(t, os.Rename(path+".tmp", path))
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if data, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
				var reply fixtureResult
				if json.Unmarshal(data, &reply) == nil && reply.Seq == seq {
					if reply.PID != pid || reply.Error != "" {
						t.Fatalf("fixture command %s: %+v", action, reply)
					}
					return reply
				}
			}
		}
		t.Fatalf("fixture command %s timed out", action)
		return fixtureResult{}
	}
	return pid, command
}

func TestNativeDictationWorkflowOwnedWindowDelivery(t *testing.T) {
	pid, command := nativeFixtureCommands(t)

	for _, destination := range []string{"textview", "window"} {
		t.Run("empty deadline/"+destination, func(t *testing.T) {
			baseline := command(t, "reset", destination)
			front, err := runningapp.FrontmostPID()
			if err != nil || front != int32(pid) || baseline.TextView != "L|old|R" || baseline.WindowEditor != (matrixWindowEditor{}) {
				t.Fatalf("fixture not ready: pid=%d err=%v baseline=%+v", front, err, baseline)
			}
			if destination == "window" {
				target, err := textoutput.CaptureFinalDictationTarget()
				if target != nil {
					_ = target.Close()
				}
				if !errors.Is(err, textoutput.ErrNotEditable) {
					t.Fatalf("expected opaque AX window target: %v", err)
				}
			}
			origin, err := textoutput.CaptureIMEDictationFocus(int32(pid))
			testutil.NoError(t, err)
			defer origin.Close()
			before := nativeFixtureClipboardDigest(t)

			token := xiaomiRouteSessionToken(t, 1)
			keyboardHeld := true
			r := newIMECaptureRelay(token, origin, func() bool {
				front, err := runningapp.FrontmostPID()
				return err == nil && front == int32(pid)
			}, func(fn func()) { fn() })
			r.panel = func() { keyboardHeld = false }
			r.ownsKeyboard = func() bool { return keyboardHeld }
			t.Cleanup(r.Stop)
			const final = "合成兜底验收"
			s := &shell{stagedIMECapture: r}
			s.preferencesState.value.KeepDictationText = true
			p := &historyPress{token: token, id: "empty", text: true}
			s.beginDictationRelay(p)
			if !r.sink.Arm() {
				t.Fatal("could not arm empty slot")
			}
			p.released.Store(true)
			s.beginIMECaptureFinish(token)(nil)
			s.relayTranscriber = func(_ context.Context, rate int, pcm []int16) (dictationFinal, error) {
				if rate != 16000 || !slices.Equal(pcm, []int16{11, 22, 33}) {
					return dictationFinal{}, errors.New("fallback did not receive the complete synthetic source")
				}
				return dictationFinal{text: final, recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
			}
			post := make(chan func(), 1)
			s.settleAudioRelay(p, audiosession.Completion{
				Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true,
				Recording: &audiosession.ReceiverPCM{
					Token: token, SampleRate: 16000, Samples: []int16{11, 22, 33}, Status: audiosession.PCMHistoryComplete,
				},
			}, func(fn func()) { post <- fn })
			select {
			case fn := <-post:
				fn()
			case <-time.After(10 * time.Second):
				t.Fatal("empty slot did not settle")
			}
			wantCopy, wantText := "", "L|"+final+"|R"
			if destination == "window" {
				// A window identity cannot certify the absence of a native edit.
				wantCopy, wantText = final, baseline.TextView
			}
			if keyboardHeld || !r.heldToDeadline || p.pendingFinal.source != dictationhistory.TranscriptSourceFallback ||
				s.uninsertedDictation != wantCopy {
				t.Fatalf("deadline held=%t sealed=%t history=%s copy=%q",
					keyboardHeld, r.heldToDeadline, p.pendingFinal.source, s.uninsertedDictation)
			}
			if got := s.completeAudioRelay(p, dictationFinal{text: final}, true, false); got != relaySuperseded {
				t.Fatalf("repeat settlement: %v", got)
			}
			// A late producer reply cannot edit the sealed slot.
			r.sink.ReplaceText(nil, final)
			if got := command(t, "snapshot", destination); got.TextView != wantText || got.WindowEditor != baseline.WindowEditor {
				t.Fatalf("unexpected final editor state: %+v", got)
			}
			if nativeFixtureClipboardDigest(t) != before {
				t.Fatal("clipboard did not match its baseline")
			}
			t.Log("empty slot deadline, editor evidence and clipboard verified")
		})
	}

	for _, destination := range []string{"window", "secure", "button"} {
		t.Run(destination, func(t *testing.T) {
			command(t, "reset", "window")
			const sourceText = "L|old|R"
			if got := command(t, "focus", "textview").TextView; got != sourceText {
				t.Fatalf("fixture source: %q", got)
			}
			front, err := runningapp.FrontmostPID()
			if err != nil || front != int32(pid) {
				t.Fatalf("fixture never acquired focus: %d, %v", front, err)
			}
			origin, err := textoutput.CaptureIMEDictationFocus(int32(pid))
			testutil.NoError(t, err, "capture fixture source")
			testutil.NoError(t, origin.Close())
			testIMECaptureRecovery(t, nil, func() {
				command(t, "focus", destination)
				if destination == "window" {
					strict, err := textoutput.CaptureFinalDictationTarget()
					if strict != nil {
						_ = strict.Close()
					}
					if !errors.Is(err, textoutput.ErrNotEditable) {
						t.Fatalf("fixture destination must lack positive AX editor evidence: %v", err)
					}
				}
			}, func(s *shell, want string) {
				got := command(t, "snapshot", destination)
				if got.TextView != sourceText || got.WindowEditor != (matrixWindowEditor{}) || s.uninsertedDictation != want {
					t.Fatalf("source=%q destination=%+v copy=%q", got.TextView, got.WindowEditor, s.uninsertedDictation)
				}
			})
		})
	}
}

// Hash the ordered pasteboard flavors in memory. No clipboard content or
// digest is written to the test output.
func nativeFixtureClipboardDigest(t *testing.T) [32]byte {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))
	board := objc.ID(objc.GetClass("NSPasteboard")).Send(objc.RegisterName("generalPasteboard"))
	generation := objc.Send[int](board, objc.RegisterName("changeCount"))
	items := board.Send(objc.RegisterName("pasteboardItems"))
	h := sha256.New()
	for i := range objc.Send[int](items, objc.RegisterName("count")) {
		item := items.Send(objc.RegisterName("objectAtIndex:"), i)
		types := item.Send(objc.RegisterName("types"))
		for j := range objc.Send[int](types, objc.RegisterName("count")) {
			kind := types.Send(objc.RegisterName("objectAtIndex:"), j)
			data := item.Send(objc.RegisterName("dataForType:"), kind)
			if data == 0 {
				t.Fatal("unreadable clipboard flavor")
			}
			length := objc.Send[int](data, objc.RegisterName("length"))
			ptr := objc.Send[*byte](data, objc.RegisterName("bytes"))
			_, _ = fmt.Fprintf(h, "%d/%d/%q/%d:", i, j, cstrings.NSStringToString(kind), length)
			_, _ = h.Write(unsafe.Slice(ptr, length))
		}
	}
	if objc.Send[int](board, objc.RegisterName("changeCount")) != generation {
		t.Fatal("clipboard changed during snapshot")
	}
	return [32]byte(h.Sum(nil))
}
