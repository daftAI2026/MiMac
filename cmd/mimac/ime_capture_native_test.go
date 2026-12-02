//go:build darwin

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/platform/runningapp"
)

func TestNativeDictationWorkflowOwnedWindowDelivery(t *testing.T) {
	dir := os.Getenv("MIMAC_TEXT_MATRIX_DIR")
	if dir == "" {
		t.Skip("requires the explicit TextMatrix fixture")
	}
	pidFile, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidFile)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid fixture PID: %q", pidFile)
	}

	type editor struct {
		Text             string
		Pastes, Down, Up int
		PasswordLength   int
	}
	type fixtureResult struct {
		Seq, PID     int
		Error        string
		TextView     string
		WindowEditor editor
	}
	var result fixtureResult
	if data, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
	}
	seq := result.Seq
	command := func(t *testing.T, action, target string) fixtureResult {
		t.Helper()
		seq++
		data, err := json.Marshal(map[string]any{"seq": seq, "action": action, "target": target})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "command.json")
		if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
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
			if err != nil {
				t.Fatalf("capture fixture source: %v", err)
			}
			if err := origin.Close(); err != nil {
				t.Fatal(err)
			}
			testIMECaptureRecovery(t, false, func() (finalDictationTarget, error) {
				front, err := runningapp.FrontmostPID()
				if err != nil || front != int32(pid) {
					t.Fatalf("fixture lost foreground: %d, %v", front, err)
				}
				target, err := captureRecoveryDictationTarget()
				switch destination {
				case "secure":
					if !errors.Is(err, textoutput.ErrSecureInput) {
						t.Errorf("protected field capture: %v", err)
					}
				case "button":
					if !errors.Is(err, textoutput.ErrNotEditable) {
						t.Errorf("noneditable button capture: %v", err)
					}
				}
				if err != nil {
					return nil, err
				}
				// Confirm the short lease before letting the host send any text.
				if got := target.(*textoutput.DictationTarget).CapturedProcessID(); got != int32(pid) {
					_ = target.Close()
					t.Fatalf("delivery bound a different process: %d", got)
				}
				return target, nil
			}, func() {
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
				expected := editor{}
				if destination == "window" {
					expected = editor{Text: want, Pastes: 1, Down: 1, Up: 1}
					want = ""
				}
				if got.TextView != sourceText || got.WindowEditor != expected || s.uninsertedDictation != want {
					t.Fatalf("source=%q destination=%+v copy=%q", got.TextView, got.WindowEditor, s.uninsertedDictation)
				}
			})
		})
	}
}
