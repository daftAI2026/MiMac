//go:build darwin

package textoutput

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Native compatibility uses an explicitly launched, test-owned native/browser
// fixture. It never targets an arbitrary application or changes privacy grants.
// The GUI fixture writes only its own synthetic text; the adapter does not read
// input contents. Command/result exchange lives in a caller-selected cache dir.
func TestNativeEditableMatrix(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_MATRIX_EXPECT_UNSUPPORTED") == "1" {
		t.Skip("explicit unsupported-target rejection run, not an editable-support test")
	}
	runNativeMatrix(t, false)
}

func TestNativeUnsupportedWebMatrix(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_MATRIX_EXPECT_UNSUPPORTED") != "1" {
		t.Skip("requires explicit unsupported browser fixture")
	}
	if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" {
		t.Fatal("unsupported-target matrix requires the web-only fixture")
	}
	runNativeMatrix(t, true)
}

func runNativeMatrix(t *testing.T, expectUnsupported bool) {
	const matrixText = "mImAc听写🙂✓中文长句 AbCd é é 🇨🇳 👨‍👩‍👧‍👦 Привет 完整输出"
	dir := os.Getenv("MIMAC_TEXT_MATRIX_DIR")
	if dir == "" {
		t.Skip("requires explicit native TextMatrix fixture")
	}
	pidBytes, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(pidBytes))
	if err != nil || pid <= 0 {
		t.Fatal("invalid fixture PID")
	}
	kinds := []string{"textview", "field", "input", "textarea", "editable", "rich"}
	rejectKinds := []string{"textview", "input", "textarea", "editable", "rich"}
	secureKinds := []string{"secure", "password"}
	if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") == "1" {
		kinds = []string{"input", "textarea", "editable"}
		rejectKinds = kinds
		secureKinds = []string{"password"}
	}
	if _, err := loadNativeAPI(); err != nil {
		t.Fatal(err)
	}
	seq := 0
	if data, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
		var prior struct {
			Seq int `json:"seq"`
		}
		_ = json.Unmarshal(data, &prior)
		seq = prior.Seq
	}
	command := func(t *testing.T, action, target string) matrixResult {
		t.Helper()
		if front, err := frontmostProcessID(); err != nil || front != int32(pid) {
			t.Fatalf("fixture lost foreground: got %d want %d err %v", front, pid, err)
		}
		seq++
		data, _ := json.Marshal(map[string]any{"seq": seq, "action": action, "target": target})
		path := filepath.Join(dir, "command.json")
		if err := os.WriteFile(path+".tmp", data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		poll := 20 * time.Millisecond
		if action == "rewrap" || action == "same_range" {
			poll = 2 * time.Millisecond
		}
		for time.Now().Before(deadline) {
			if data, err := os.ReadFile(filepath.Join(dir, "result.json")); err == nil {
				var result matrixResult
				if json.Unmarshal(data, &result) == nil && result.Seq == seq {
					if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") == "1" && result.Web["hasFocus"] != "true" {
						t.Fatal("fixture document lost foreground")
					}
					if result.PID != pid || result.Error != "" {
						t.Fatalf("fixture failed: %+v", result)
					}
					return result
				}
			}
			time.Sleep(poll)
		}
		t.Fatalf("fixture command %s timed out", action)
		return matrixResult{}
	}
	if !expectUnsupported && os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") == "1" && os.Getenv("MIMAC_TEXT_MATRIX_FORCED_BROWSER_AX") != "1" {
		command(t, "reset", "input")
		started := time.Now()
		prepared, err := captureRequestWithContext(context.Background(), defaultNative(), captureRequest{
			pid: int32(pid), axTimeout: 250 * time.Millisecond, prepareEditor: true,
		})
		if err != nil {
			t.Fatalf("default renderer AX preparation returned %v after %s", err, time.Since(started))
		}
		prepared.Close()
		waitForMatrixDOMFocus(t, int32(pid), "input")
		t.Logf("default renderer AX preparation bound the focused input after %d ms", time.Since(started).Milliseconds())
	}

	if !expectUnsupported && os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") == "1" {
		runDirectBudgetMatrix(t, int32(pid), command, matrixText)
	}
	if !expectUnsupported && os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" {
		// Focus the self-owned editor without querying AX first. The probe child
		// calls Capture exactly once; it accepts only a successful target or the
		// explicit not-yet-ready result. A second fresh child runs after AX settles.
		command(t, "reset", "textview")
		command(t, "focus_cold", "rich")
		runNativeColdAXProbeChild(t)
		waitForMatrixDOMFocus(t, int32(pid), "rich")
		runNativeColdCaptureChild(t)
	}
	capture := func(t *testing.T, kind string) (*Target, error) {
		t.Helper()
		if _, err := loadNativeAPI(); err != nil {
			t.Fatal(err)
		}
		front, err := frontmostProcessID()
		if err != nil || front != int32(pid) {
			t.Fatalf("fixture must be frontmost: got %d want %d err %v", front, pid, err)
		}
		// Browser engines construct their AX tree lazily. Synchronize our fixture's
		// requested DOM focus before capture; never retry an output operation.
		if kind == "input" || kind == "textarea" || kind == "editable" || kind == "rich" || kind == "password" {
			waitForMatrixDOMFocus(t, int32(pid), kind)
		}
		if expectUnsupported && kind != "password" {
			api, _ := loadNativeAPI()
			element, _, err := focusedElement(api, int32(pid))
			if err != nil {
				t.Fatal(err)
			}
			defer api.cfRelease(element)
			operation, opErr := hasTextOperation(api, element)
			marker, markerErr := api.optionalAttribute(element, "AXSelectedTextMarkerRange")
			if marker != 0 {
				defer api.cfRelease(marker)
			}
			if opErr != nil || markerErr != nil || operation || marker == 0 {
				t.Fatalf("fixture is not marker-only: operation=%t marker=%t errors=%v/%v", operation, marker != 0, opErr, markerErr)
			}
			t.Log("confirmed marker-only target; verifying rejection, not text support")
		}
		target, err := Capture()
		if target != nil && target.snapshot.processID != int32(pid) {
			_ = target.Close()
			t.Fatal("captured a different process")
		}
		return target, err
	}
	if !expectUnsupported && os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" {
		for _, dest := range []string{"textview", "field"} {
			t.Run("deliver_to_current_"+dest, func(t *testing.T) {
				// Start and move between two controls inside one foreground PID.
				command(t, "reset", dest)
				command(t, "focus", "textview")
				command(t, "focus", "field")
				command(t, "focus", dest)
				// Request a fixture-owned selection so preserving its surrounding
				// text is an observable part of the delivery contract.
				command(t, "selection", dest)
				target, err := CaptureFocusedDictationTarget()
				if err != nil {
					t.Fatal(err)
				}
				defer target.Close()
				if target.CapturedProcessID() != int32(pid) {
					t.Fatal("delivery target is not the self-owned fixture")
				}
				if err := target.Insert(matrixText); err != nil {
					t.Fatal(err)
				}
				state := command(t, "snapshot", dest)
				other := "field"
				if dest == "field" {
					other = "textview"
				}
				if state.value(dest) != matrixText+"L|old|R" || state.value(other) != "L|old|R" {
					t.Fatal("sentence or preexisting text changed in the wrong field")
				}
				if err := target.Insert(matrixText); !errors.Is(err, ErrAlreadySubmitted) {
					t.Fatalf("second submission = %v", err)
				}
			})
		}
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			command(t, "reset", kind)
			target, err := capture(t, kind)
			if expectUnsupported {
				if target != nil {
					_ = target.Close()
				}
				if !errors.Is(err, ErrUnsupportedTarget) {
					t.Fatalf("unsupported target Capture = %v, want ErrUnsupportedTarget", err)
				}
				if state := command(t, "snapshot", kind); state.value(kind) != matrixValue(kind, "old") || state.Other != "untouched" {
					t.Fatal("rejected target changed fixture text")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			api, _ := loadNativeAPI()
			marker, markerErr := api.optionalAttribute(target.snapshot.element, "AXSelectedTextMarkerRange")
			t.Logf("native text-operation capability: %t; selected marker: %t (error %v)", target.snapshot.marker != 0 && !target.snapshot.unicodeText, marker != 0, markerErr)
			if marker != 0 {
				api.cfRelease(marker)
			}
			if err := target.Insert(matrixText); err != nil {
				t.Fatalf("Insert: %v; fixture after request: %q", err, command(t, "snapshot", kind).value(kind))
			}
			state := command(t, "snapshot", kind)
			deadline := time.Now().Add(2 * time.Second)
			want := matrixValue(kind, matrixText)
			for state.value(kind) != want && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
				state = command(t, "snapshot", kind)
			}
			if got := state.value(kind); got != want {
				t.Fatalf("actual fixture value %q, want exact selected-range replacement", got)
			}
			if kind == "rich" {
				assertRichEditorPreserved(t, state)
			}
			if err := target.Insert("duplicate"); !errors.Is(err, ErrAlreadySubmitted) {
				t.Fatalf("second insertion = %v", err)
			}
			afterDuplicate := command(t, "snapshot", kind)
			if afterDuplicate.value(kind) != state.value(kind) {
				t.Fatal("one-shot insertion changed text twice")
			}
			if kind == "rich" {
				assertRichEditorPreserved(t, afterDuplicate)
			}
			if err := target.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := capture(t, kind)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			if err := next.Insert("续写"); err != nil {
				t.Fatal(err)
			}
			deadline = time.Now().Add(2 * time.Second)
			want = matrixValue(kind, matrixText+"续写")
			for {
				state = command(t, "snapshot", kind)
				if state.value(kind) == want {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("second dictation did not append: %q", state.value(kind))
				}
				time.Sleep(20 * time.Millisecond)
			}
			if kind == "rich" {
				assertRichEditorPreserved(t, state)
			}
		})
	}
	if expectUnsupported {
		rejectKinds = nil
	} // Capture rejects before an output lease exists.
	for _, kind := range rejectKinds {
		for _, action := range []string{"focus", "selection"} {
			t.Run("reject_"+kind+"_"+action, func(t *testing.T) {
				command(t, "reset", kind)
				target, err := capture(t, kind)
				if err != nil {
					t.Fatal(err)
				}
				defer target.Close()
				changed := kind
				if action == "focus" {
					changed = "other"
				}
				command(t, action, changed)
				if err := target.Insert("must not appear"); !errors.Is(err, ErrTargetChanged) {
					t.Fatalf("changed target Insert = %v", err)
				}
				state := command(t, "snapshot", changed)
				if state.value(kind) != matrixValue(kind, "old") || state.Other != "untouched" {
					t.Fatal("changed target received text")
				}
			})
		}
	}
	if !expectUnsupported && os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") == "1" {
		for _, kind := range kinds {
			t.Run("large_"+kind, func(t *testing.T) {
				command(t, "reset", kind)
				target, err := capture(t, kind)
				if err != nil {
					t.Fatal(err)
				}
				defer target.Close()
				text := strings.Repeat("A中", MaxTextBytes/4)
				if err := target.Insert(text); err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(3 * time.Second)
				for {
					state := command(t, "snapshot", kind)
					if state.value(kind) == "L|"+text+"|R" && state.Web["enterCount"] == "0" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("large insert mismatch: bytes=%d enter=%s", len(state.value(kind)), state.Web["enterCount"])
					}
					time.Sleep(20 * time.Millisecond)
				}
			})
		}
		for _, kind := range kinds {
			t.Run("final_receipt_"+kind, func(t *testing.T) {
				command(t, "reset", kind)
				waitForMatrixDOMFocus(t, int32(pid), kind)
				target, err := CaptureFinalDictationTarget()
				if err != nil {
					t.Fatal(err)
				}
				defer target.Close()
				clipboard, err := target.InsertFinal(matrixText, false)
				if (err != nil && !errors.Is(err, ErrSentUnverified)) || clipboard {
					t.Fatalf("final browser delivery status=%s, used clipboard=%t: %v", DictationDeliveryStatus(err), clipboard, err)
				}
				final := command(t, "snapshot", kind)
				deadline := time.Now().Add(time.Second)
				for final.value(kind) != matrixValue(kind, matrixText) && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
					final = command(t, "snapshot", kind)
				}
				if final.value(kind) != matrixValue(kind, matrixText) || final.Web["pasteCount"] != "0" ||
					final.Web["enterCount"] != "0" || final.Other != "untouched" {
					t.Fatal("final browser delivery did not replace the original selection exactly once")
				}
				t.Logf("Unicode selected-range replacement independently verified by DOM; adapter receipt=%s", DictationDeliveryStatus(err))
			})
		}

		for _, kind := range kinds {
			t.Run("owned_receipt_"+kind, func(t *testing.T) {
				command(t, "reset", kind)
				waitForMatrixDOMFocus(t, int32(pid), kind)
				board, initial := seedMatrixPasteboard(t)
				generation := board.changeCount()
				target, err := CaptureOwnedDeliveryTarget()
				if err != nil {
					t.Fatal(err)
				}
				defer target.Close()
				handled, err := target.InsertFinal(matrixText, false)
				status := DictationDeliveryStatus(err)
				if handled || (status != DeliveryConfirmedInserted && status != DeliverySentUnverified) {
					t.Fatalf("owned browser final delivery=%s, clipboard=%t: %v", status, handled, err)
				}
				want := matrixValue(kind, matrixText)
				final := command(t, "snapshot", kind)
				deadline := time.Now().Add(time.Second)
				for final.value(kind) != want && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
					final = command(t, "snapshot", kind)
				}
				if final.value(kind) != want || final.Web["pasteCount"] != "0" ||
					final.Web["enterCount"] != "0" || final.Other != "untouched" {
					t.Fatalf("owned browser delivery=%s, focus=%q, paste events=%s, baseline retained=%t, stale clipboard pasted=%t, final bytes=%d (want %d)",
						status, final.Web["focused"], final.Web["pasteCount"], final.value(kind) == matrixValue(kind, "old"),
						strings.Contains(final.value(kind), "matrix original"), len(final.value(kind)), len(want))
				}
				assertMatrixClipboard(t, board, initial)
				if board.changeCount() != generation {
					t.Fatal("whole-text delivery changed the clipboard generation")
				}
				t.Logf("exact browser replacement, 0 pastes, clipboard untouched, adapter receipt=%s", status)
			})
		}

		t.Run("direct_final_custom_editor", func(t *testing.T) {
			board, initial := seedMatrixPasteboard(t)
			command(t, "reset", "opaque")
			waitForMatrixDOMFocus(t, int32(pid), "opaque")
			api, err := loadNativeAPI()
			if err != nil {
				t.Fatal(err)
			}
			element, owner, err := focusedElementWithTimeout(api, int32(pid), 250*time.Millisecond)
			if err != nil || owner != int32(pid) {
				t.Fatalf("could not read composite editor focus: pid=%d err=%v", owner, err)
			}
			role, err := api.requiredAttribute(element, "AXRole")
			if err != nil {
				api.cfRelease(element)
				t.Fatal(err)
			}
			roleName := ""
			for _, candidate := range []string{"AXWebArea", "AXGroup", "AXScrollArea", "AXTextArea"} {
				if api.stringEquals(role, candidate) {
					roleName = candidate
					break
				}
			}
			api.cfRelease(role)
			if roleName == "" {
				api.cfRelease(element)
				t.Fatal("composite editor did not expose a supported AX container/text role")
			}
			if err := validateEditableElement(api, element); !errors.Is(err, ErrNotEditable) {
				api.cfRelease(element)
				t.Fatalf("fixture must lack positive AX editor evidence, got %v", err)
			}
			writable, _, err := api.attributeWritability(element, "AXSelectedText")
			if err != nil || writable {
				api.cfRelease(element)
				t.Fatalf("fixture unexpectedly exposes writable AXSelectedText: writable=%t err=%v", writable, err)
			}
			marker, err := api.optionalAttribute(element, "AXSelectedTextMarkerRange")
			hasMarker := marker != 0
			if hasMarker {
				api.cfRelease(marker)
			}
			api.cfRelease(element)
			if err != nil {
				t.Fatalf("could not read optional fixture marker: %v", err)
			}

			target, err := CaptureDirectFinalDeliveryTarget()
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			if target.target == nil || !target.target.snapshot.pasteText || target.target.snapshot.marker != 0 {
				t.Fatal("composite editor did not bind to the direct final paste fallback")
			}
			begin := time.Now()
			handled, err := target.InsertFinal(matrixText, false)
			end := time.Now()
			status := DictationDeliveryStatus(err)
			if !handled || (status != DeliverySentUnverified && status != DeliveryConfirmedInserted) {
				t.Fatalf("owned composite delivery=%s clipboard=%t: %v", status, handled, err)
			}
			final := command(t, "snapshot", "opaque")
			if event, parseErr := strconv.ParseInt(final.Web["pasteAtMs"], 10, 64); parseErr == nil && event > 0 {
				t.Logf("synthetic paste handler at %d ms after insert began, %d ms relative to adapter return",
					event-begin.UnixMilli(), event-end.UnixMilli())
			}
			if final.Web["opaque"] != matrixValue("opaque", matrixText) || final.Web["pasteCount"] != "1" ||
				final.Web["enterCount"] != "0" || final.Other != "untouched" {
				t.Fatalf("composite paste did not replace exactly once: role=%s result=%+v", roleName, final.Web)
			}
			assertMatrixClipboard(t, board, initial)
			t.Logf("direct %s without editor evidence or a writable AX setter (marker exposed=%t): exact replacement, one paste, clipboard restored; status=%s",
				roleName, hasMarker, status)

			for _, control := range []struct{ name, text string }{
				{"CR", "before\rafter"}, {"LF", "before\nafter"}, {"Tab", "before\tafter"},
				{"Escape", "before\x1bafter"}, {"line separator", "before\u2028after"},
				{"paragraph separator", "before\u2029after"},
			} {
				t.Run(control.name, func(t *testing.T) {
					command(t, "reset", "opaque")
					waitForMatrixDOMFocus(t, int32(pid), "opaque")
					before := command(t, "snapshot", "opaque")
					count := board.changeCount()
					target, err := CaptureDirectFinalDeliveryTarget()
					if err != nil {
						t.Fatal(err)
					}
					defer target.Close()
					handled, err := target.InsertFinal(control.text, false)
					if handled || !errors.Is(err, ErrUnsupportedText) || DictationDeliveryStatus(err) != DeliveryBlockedBeforeSend {
						t.Fatalf("control was not blocked before sending: clipboard=%t err=%v", handled, err)
					}
					after := command(t, "snapshot", "opaque")
					if after.Web["pasteCount"] != "0" || after.Web["keyCount"] != "0" ||
						after.Web["opaque"] != before.Web["opaque"] || board.changeCount() != count {
						t.Fatalf("control dispatch changed the field or clipboard: %+v", after.Web)
					}
				})
			}

			for _, negative := range []struct {
				name, target string
				want         error
			}{
				{name: "read-only textarea", target: "readonly", want: ErrNotEditable},
				{name: "password", target: "password", want: ErrSecureInput},
				{name: "button", target: "button", want: ErrNotEditable},
			} {
				t.Run(negative.name, func(t *testing.T) {
					if negative.target == "button" {
						command(t, "reset", "input")
						command(t, "focus", negative.target)
					} else {
						command(t, "reset", negative.target)
					}
					if negative.target != "button" {
						waitForMatrixDOMFocus(t, int32(pid), negative.target)
					}
					implicitReadonly := false
					if negative.target == "readonly" {
						focused, owner, focusErr := focusedElementWithTimeout(api, int32(pid), 250*time.Millisecond)
						if focusErr != nil || owner != int32(pid) {
							t.Fatalf("could not inspect synthetic readonly target: pid=%d err=%v", owner, focusErr)
						}
						t.Logf("synthetic readonly AX metadata: %s", directFinalAXEvidence(api, focused))
						editable, known, editErr := api.deliveryBooleanAttribute(focused, "AXIsEditable")
						readonly, readErr := api.readOnlyAttribute(focused)
						implicitReadonly = editErr == nil && readErr == nil && (!known || editable) && !readonly
						api.cfRelease(focused)
					}
					before := board.changeCount()
					rejected, captureErr := CaptureDirectFinalDeliveryTarget()
					if rejected != nil {
						defer rejected.Close()
					}
					if implicitReadonly {
						// Chromium exposes no explicit denial for this real readonly
						// textarea. A candidate may receive one event, never a retry.
						if captureErr != nil || rejected == nil {
							t.Fatalf("implicit readonly capture: %v", captureErr)
						}
						_, insertErr := rejected.InsertFinal(matrixText, false)
						if DictationDeliveryStatus(insertErr) != DeliverySentUnverified {
							t.Fatalf("implicit readonly incorrectly settled: %v", insertErr)
						}
						if _, retryErr := rejected.InsertFinal(matrixText, false); !errors.Is(retryErr, ErrAlreadySubmitted) {
							t.Fatalf("second attempt: %v", retryErr)
						}
					} else if rejected != nil || !errors.Is(captureErr, negative.want) {
						t.Fatalf("explicit rejection target=%t capture=%v, want %v", rejected != nil, captureErr, negative.want)
					}
					after := command(t, "snapshot", negative.target)
					if implicitReadonly {
						keys, keyErr := strconv.Atoi(after.Web["keyCount"])
						pastes, pasteErr := strconv.Atoi(after.Web["pasteCount"])
						if keyErr != nil || pasteErr != nil || keys < 0 || keys > 1 || pastes < 0 || pastes > 1 || after.Web["enterCount"] != "0" {
							t.Fatalf("unexpected implicit readonly events: keys=%d pastes=%d", keys, pastes)
						}
						assertMatrixClipboard(t, board, initial)
						t.Logf("implicit readonly unchanged, keys=%d pastes=%d, sent_unverified", keys, pastes)
					} else if after.Web["pasteCount"] != "0" || after.Web["keyCount"] != "0" || board.changeCount() != before {
						t.Fatalf("explicit negative emitted output or changed clipboard: %+v", after.Web)
					}
					if negative.target == "readonly" && after.Web["readonly"] != "readonly baseline" {
						t.Fatal("read-only field changed")
					}
					if after.Web["opaque"] != matrixValue("opaque", "old") || after.Other != "untouched" {
						t.Fatal("negative control modified another editable target")
					}

				})
			}
			assertMatrixClipboard(t, board, initial)
		})

		runResponderMatrix(t, int32(pid), command, matrixText)
		t.Run("direct_same_range_switch", func(t *testing.T) { runSameRangeMatrix(t, int32(pid), command, matrixText) })
		for _, phase := range []string{"capture", "revalidate"} {
			t.Run("direct_final_transient_ancestor_"+phase, func(t *testing.T) {
				command(t, "reset", "input")
				waitForMatrixDOMFocus(t, int32(pid), "input")
				d, err := CaptureDirectFinalDeliveryTarget()
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				base, err := loadNativeAPI()
				if err != nil {
					t.Fatal(err)
				}
				state := &d.target.snapshot
				api := resumeDirectFinalAX(base, *state)
				parent, err := api.requiredAttribute(state.element, "AXParent")
				if err != nil {
					t.Fatal(err)
				}
				defer api.cfRelease(parent)
				injected := false
				read := api.copyMultiple
				api.copyMultiple = func(e, a uintptr, opts uint32, v *uintptr) int32 {
					if !injected && api.cfEqual(e, parent) != 0 {
						injected = true
						return -25202
					}
					return read(e, a, opts, v)
				}
				if phase == "capture" {
					element := state.element
					verify := func() error { return api.secureState(element) }
					err = retryDirectFinalCaptureOperation(api, state, &element, verify(), verify)
				} else {
					err = directFinalConfirmOrRefetch(api, state, matrixText)
				}
				if err != nil || !injected || state.directFinalReads != 1 || state.directFinalAXCode != -25202 {
					t.Fatalf("ancestor recovery injected=%t reads=%d err=%v", injected, state.directFinalReads, err)
				}
				if err := confirmSnapshot(api, *state); err != nil {
					t.Fatal(err)
				}
			})
		}
		for _, code := range []int32{-25202, -25204} {
			t.Run("direct_final_borrowed_refetch_"+strconv.Itoa(int(-code)), func(t *testing.T) {
				board, initial := seedMatrixPasteboard(t)
				command(t, "reset", "opaque")
				waitForMatrixDOMFocus(t, int32(pid), "opaque")
				d, err := CaptureDirectFinalDeliveryTarget()
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				base, err := loadNativeAPI()
				if err != nil {
					t.Fatal(err)
				}
				state := &d.target.snapshot
				api := resumeDirectFinalAX(base, *state)
				read := api.copyAttributeValue
				inject := false
				api.copyAttributeValue = func(e, a uintptr, v *uintptr) int32 {
					if inject && api.stringEquals(a, "AXFocusedUIElement") {
						inject = false
						return code
					}
					return read(e, a, v)
				}
				// Inject the transient only after the clipboard is borrowed.
				// Both preflights use the actual app, window and AX hierarchy.
				tx := &pasteTransaction{wait: func() {}}
				checked, admitted := 0, 0
				err = tx.run(board, matrixText, false, func() error {
					checked++
					inject = checked == 2
					return directFinalConfirmOrRefetch(api, state, matrixText)
				}, func() error { admitted++; return nil })
				if err != nil || checked != 2 || admitted != 1 || state.directFinalReads != 1 || state.directFinalAXCode != code {
					t.Fatalf("borrowed validation checks=%d admitted=%d reads=%d code=%d err=%v", checked, admitted, state.directFinalReads, state.directFinalAXCode, err)
				}
				assertMatrixClipboard(t, board, initial)
				inject = true
				if err := directFinalConfirmOrRefetch(api, state, matrixText); err == nil || inject {
					t.Fatalf("second transient retried: %v", err)
				}
			})
		}

		for _, switched := range []string{"other", "password"} {
			t.Run("direct_final_switch_to_"+switched, func(t *testing.T) {
				board, initial := seedMatrixPasteboard(t)
				command(t, "reset", "input")
				waitForMatrixDOMFocus(t, int32(pid), "input")
				d, err := CaptureDirectFinalDeliveryTarget()
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				before := board.changeCount()
				if state := command(t, "focus", switched); state.Web["focused"] != switched {
					t.Fatal("fixture failed to switch")
				}
				_, err = d.InsertFinal(matrixText, false)
				if !errors.Is(err, ErrTargetChanged) && !errors.Is(err, ErrSecureInput) {
					t.Fatalf("switch was not rejected by focus or protection: %v", err)
				}
				state := command(t, "snapshot", switched)
				if state.Other != "untouched" || state.Web["input"] != matrixValue("input", "old") || state.Web["keyCount"] != "0" || state.Web["pasteCount"] != "0" || board.changeCount() != before {
					t.Fatal("switch emitted output")
				}
				assertMatrixClipboard(t, board, initial)
			})
		}

		t.Run("direct_final_known_multiline_editor", func(t *testing.T) {
			board, initial := seedMatrixPasteboard(t)
			command(t, "reset", "textarea")
			waitForMatrixDOMFocus(t, int32(pid), "textarea")
			target, err := CaptureDirectFinalDeliveryTarget()
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			const text = "第一行\nsecond line"
			handled, err := target.InsertFinal(text, false)
			status := DictationDeliveryStatus(err)
			if status != DeliveryConfirmedInserted && status != DeliverySentUnverified {
				t.Fatalf("multiline delivery = %s, %v", status, err)
			}
			after := command(t, "snapshot", "textarea")
			wantPastes := "0"
			if handled {
				wantPastes = "1"
			}
			if after.Web["textarea"] != matrixValue("textarea", text) || after.Web["pasteCount"] != wantPastes ||
				after.Web["enterCount"] != "0" || after.Other != "untouched" {
				t.Fatalf("multiline text did not replace exactly once: %+v", after.Web)
			}
			assertMatrixClipboard(t, board, initial)
		})

		for _, scenario := range []struct{ action, target, focused, result string }{
			{"focus", "container", "container", "container_only"},
			{"focus", "readonly", "readonly", "explicit_deny"},
			{"focus_document", "input", "", "container_only"},
		} {
			t.Run("no_final_delivery_"+scenario.target, func(t *testing.T) {
				command(t, "reset", "input")
				focus := command(t, scenario.action, scenario.target)
				if focus.Web["focused"] != scenario.focused {
					t.Fatalf("unexpected browser focus: %q", focus.Web["focused"])
				}
				if scenario.focused != "" {
					waitForMatrixDOMFocus(t, int32(pid), scenario.focused)
				}
				editor, _, capability, captureErr := captureRelayEditorDetailed(int32(pid), false)
				if editor != nil {
					editor.close()
					t.Fatal("relay accepted a target without editing evidence")
				}
				if capability != scenario.result {
					t.Fatalf("capability = %s, want %s (native error %v)", capability, scenario.result, captureErr)
				}
				target, err := CaptureFinalDictationTarget()
				if target != nil {
					target.Close()
					t.Fatal("final capture allowed an unfocused writable descendant or read-only target")
				}
				if !errors.Is(err, ErrNotEditable) && !errors.Is(err, ErrNoFocusedElement) && !errors.Is(err, ErrUnsupportedTarget) {
					t.Fatalf("final capture error = %v", err)
				}
				after := command(t, "snapshot", "input")
				if after.Web["input"] != matrixValue("input", "old") || after.Web["containerChild"] != "child baseline" ||
					after.Web["readonly"] != "readonly baseline" || after.Web["pasteCount"] != "0" || after.Web["keyCount"] != "0" {
					t.Fatalf("rejected target received output: %+v", after.Web)
				}
				t.Logf("DOM focus=%q capability=%s, 0 key events and 0 paste events", scenario.focused, capability)
			})
		}

		t.Run("focus_changes_during_dispatch", func(t *testing.T) {
			command(t, "reset", "input")
			target, err := capture(t, "input")
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			command(t, "redirect", "input")
			text := "首字后焦点改变，后续文字必须不进入别的输入框 Aa🙂"
			if err := target.Insert(text); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(2 * time.Second)
			var state matrixResult
			for {
				state = command(t, "snapshot", "input")
				if state.Web["focused"] == "other" || time.Now().After(deadline) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if state.value("input") != "L|"+text+"|R" || state.Other != "untouched" || state.Web["focused"] != "other" || state.Web["enterCount"] != "0" {
				t.Fatalf("text dispatch crossed fields or submitted: original=%q other=%q focus=%q enter=%s", state.value("input"), state.Other, state.Web["focused"], state.Web["enterCount"])
			}
		})
		for name, text := range map[string]string{"newline": "line\nline", "tab": "a\tb", "escape": "a\x1bb"} {
			t.Run("reject_control_"+name, func(t *testing.T) {
				command(t, "reset", "input")
				target, err := capture(t, "input")
				if err != nil {
					t.Fatal(err)
				}
				defer target.Close()
				if !target.snapshot.unicodeText {
					t.Skip("control rejection applies to event transport only")
				}
				if err := target.Insert(text); !errors.Is(err, ErrUnsupportedText) {
					t.Fatalf("control Insert = %v", err)
				}
				state := command(t, "snapshot", "input")
				if state.value("input") != "L|old|R" || state.Other != "untouched" || state.Web["enterCount"] != "0" {
					t.Fatal("rejected control changed fixture")
				}
			})
		}
	}
	for _, kind := range secureKinds {
		t.Run("reject_"+kind, func(t *testing.T) {
			command(t, "reset", kind)
			target, err := capture(t, kind)
			if target != nil {
				_ = target.Close()
			}
			if !errors.Is(err, ErrSecureInput) {
				t.Fatalf("secure target Capture = %v", err)
			}
		})
	}
	if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" && !expectUnsupported {
		t.Run("direct_final_webkit_composite", func(t *testing.T) {
			board, initial := seedMatrixPasteboard(t)
			focus := command(t, "reset", "composite")
			if focus.Web["focused"] != "composite" {
				t.Fatalf("WebKit did not focus the composite editor: %q", focus.Web["focused"])
			}
			waitForMatrixDOMFocus(t, int32(pid), "composite")
			target, err := CaptureDirectFinalDeliveryTarget()
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			// WebKit's native paste path can canonically compose decomposed accents.
			fixtureText := strings.ReplaceAll(matrixText, "e\u0301", "é")
			handled, err := target.InsertFinal(fixtureText, false)
			if status := DictationDeliveryStatus(err); status != DeliveryConfirmedInserted && status != DeliverySentUnverified {
				t.Fatalf("WebKit direct delivery = %s, %v", status, err)
			}
			after := command(t, "snapshot", "composite")
			wantPasteCount := "0"
			if handled {
				wantPasteCount = "1"
			}
			if after.Web["composite"] != matrixValue("composite", fixtureText) ||
				after.Web["pasteCount"] != wantPasteCount || after.Other != "untouched" {
				t.Fatalf("WebKit value=%q want=%q; paste count=%q want=%q; other=%q",
					after.Web["composite"], matrixValue("composite", fixtureText), after.Web["pasteCount"], wantPasteCount, after.Other)
			}
			assertMatrixClipboard(t, board, initial)
			t.Logf("WebKit composite: exact replacement, paste count %s; status=%s", after.Web["pasteCount"], DictationDeliveryStatus(err))
		})
		runNativeResponderGuards(t, command)
		t.Run("owned_window", func(t *testing.T) {
			runOwnedWindowMatrix(t, int32(pid), func(action, kind string) matrixResult {
				return command(t, action, kind)
			}, matrixText)
		})
	}
	command(t, "reset", kinds[0])
}

type matrixResult struct {
	Seq          int                `json:"seq"`
	PID          int                `json:"pid"`
	Error        string             `json:"error"`
	TextView     string             `json:"textview"`
	Field        string             `json:"field"`
	Other        string             `json:"other"`
	Web          map[string]string  `json:"web"`
	WindowEditor windowEditorResult `json:"windowEditor"`
}

func matrixValue(kind, text string) string {
	_ = kind
	return "L|" + text + "|R"
}

func assertRichEditorPreserved(t *testing.T, state matrixResult) {
	t.Helper()
	want := map[string]string{
		"richList":        "• keep item",
		"richTail":        "[comment]tail",
		"richDecorations": "bullet:false:•|comment:false:[comment]",
		"richStructure":   "P,UL,P",
	}
	for key, value := range want {
		if got := state.Web[key]; got != value {
			t.Fatalf("rich editor structure %s = %q, want %q", key, got, value)
		}
	}
}

func waitForMatrixDOMFocus(t *testing.T, pid int32, kind string) {
	t.Helper()
	api, err := loadNativeAPI()
	if err != nil {
		t.Fatal(err)
	}
	name, err := api.makeString(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer api.cfRelease(name)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		element, _, err := focusedElement(api, pid)
		if err == nil {
			identifier, _ := api.optionalAttribute(element, "AXDOMIdentifier")
			ready := identifier != 0 && api.cfEqual(identifier, name) != 0
			if identifier != 0 {
				api.cfRelease(identifier)
			}
			api.cfRelease(element)
			if ready {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("fixture AX focus for %q did not settle", kind)
}

func runNativeColdAXProbeChild(t *testing.T) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestNativeColdAXProbeChild$", "-test.v")
	command.Env = append(os.Environ(), "MIMAC_TEXT_MATRIX_COLD_AX_PROBE=1")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("cold AX probe child failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "COLD_AX_PROBE=ready") && !strings.Contains(string(output), "COLD_AX_PROBE=not-ready") {
		t.Fatalf("cold AX probe child did not report a recognized first-Capture result:\n%s", output)
	}
	t.Logf("cold AX first-Capture probe: %s", strings.TrimSpace(string(output)))
}

// TestNativeColdAXProbeChild makes one Capture before the parent queries the
// focused web target's AXDOMIdentifier. ErrNoFocusedElement is an expected
// not-ready observation; this child never retries Capture or inserts text.
func TestNativeColdAXProbeChild(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_MATRIX_COLD_AX_PROBE") != "1" {
		t.Skip("runs only as an unprimed AX child of the native matrix")
	}
	dir := os.Getenv("MIMAC_TEXT_MATRIX_DIR")
	pidBytes, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	wantPID, err := strconv.Atoi(string(pidBytes))
	if err != nil || wantPID <= 0 {
		t.Fatal("invalid fixture PID")
	}
	started := time.Now()
	target, err := Capture()
	if errors.Is(err, ErrNoFocusedElement) {
		if target != nil {
			_ = target.Close()
		}
		t.Logf("COLD_AX_PROBE=not-ready firstCaptureErr=%v testPID=%d targetPID=%d elapsed_ms=%d", err, os.Getpid(), wantPID, time.Since(started).Milliseconds())
		return
	}
	if err != nil {
		t.Fatalf("first cold AX Capture returned unexpected error: %v", err)
	}
	defer target.Close()
	if target.snapshot.processID != int32(wantPID) {
		t.Fatalf("cold AX Capture target PID = %d, want fixture PID %d", target.snapshot.processID, wantPID)
	}
	api, err := loadNativeAPI()
	if err != nil {
		t.Fatal(err)
	}
	identifier, err := api.optionalAttribute(target.snapshot.element, "AXDOMIdentifier")
	if err != nil || identifier == 0 {
		t.Fatalf("first Capture succeeded without a readable AXDOMIdentifier: id=%d err=%v", identifier, err)
	}
	defer api.cfRelease(identifier)
	want, err := api.makeString("rich")
	if err != nil {
		t.Fatal(err)
	}
	defer api.cfRelease(want)
	if api.cfEqual(identifier, want) == 0 {
		t.Fatalf("first Capture DOM ID differs from rich: pid=%d", target.snapshot.processID)
	}
	t.Logf("COLD_AX_PROBE=ready testPID=%d targetPID=%d domID=rich elapsed_ms=%d", os.Getpid(), target.snapshot.processID, time.Since(started).Milliseconds())
}

// TestNativeColdCaptureChild runs only in a fresh test process. Its first
// textoutput native operation is Capture, so it does not warm loadNativeAPI
// before the measurement.
func TestNativeColdCaptureChild(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_MATRIX_COLD_CAPTURE_CHILD") != "1" {
		t.Skip("runs only as a child process of the native matrix")
	}
	dir := os.Getenv("MIMAC_TEXT_MATRIX_DIR")
	pidBytes, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	wantPID, err := strconv.Atoi(string(pidBytes))
	if err != nil || wantPID <= 0 {
		t.Fatal("invalid fixture PID")
	}
	started := time.Now()
	target, err := Capture()
	if target != nil {
		defer target.Close()
	}
	if err != nil {
		t.Fatalf("first cold Capture: %v", err)
	}
	if target.snapshot.processID != int32(wantPID) {
		t.Fatalf("cold Capture target PID = %d, want fixture PID %d", target.snapshot.processID, wantPID)
	}
	if kind := os.Getenv("MIMAC_TEXT_MATRIX_COLD_CAPTURE_KIND"); kind != "" {
		api, err := loadNativeAPI()
		if err != nil {
			t.Fatal(err)
		}
		identifier, err := api.optionalAttribute(target.snapshot.element, "AXDOMIdentifier")
		if err != nil {
			t.Fatal(err)
		}
		if identifier == 0 {
			t.Fatal("cold captured web target has no AXDOMIdentifier")
		}
		defer api.cfRelease(identifier)
		want, err := api.makeString(kind)
		if err != nil {
			t.Fatal(err)
		}
		defer api.cfRelease(want)
		if api.cfEqual(identifier, want) == 0 {
			t.Fatalf("cold Capture DOM ID differs from %q", kind)
		}
	}
	t.Logf("cold first Capture testPID=%d targetPID=%d domID=%s started=%s elapsed_ms=%d", os.Getpid(), target.snapshot.processID, os.Getenv("MIMAC_TEXT_MATRIX_COLD_CAPTURE_KIND"), started.Format(time.RFC3339Nano), time.Since(started).Milliseconds())
}

func runNativeColdCaptureChild(t *testing.T) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestNativeColdCaptureChild$")
	command.Env = append(os.Environ(), "MIMAC_TEXT_MATRIX_COLD_CAPTURE_CHILD=1", "MIMAC_TEXT_MATRIX_COLD_CAPTURE_KIND=rich")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("cold Capture child process failed: %v\n%s", err, output)
	}
	t.Logf("cold Capture child output: %s", strings.TrimSpace(string(output)))
}

func (m matrixResult) value(kind string) string {
	switch kind {
	case "textview":
		return m.TextView
	case "field":
		return m.Field
	default:
		return m.Web[kind]
	}
}
