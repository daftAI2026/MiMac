//go:build darwin && mimac_direct_matrix

// Opt in via script/verify_browser_text_output.py --direct-workflow.
// Editors are disposable browser or Cocoa fixtures checked by PID.
// [INPUT] 合成按键、音频和真实编辑器
// [OUTPUT] 用例与回放进度、逐项核对计数、宿主定稿、窗口读取失败、安全输入源切换、滚动后同叶验证、重建后自动与手动插入、光标读空、选区缺失与漂移、发键计数、独立留存选择、首存、历史回执及未发稿的菜单插入
// [POS] 按键、音频会话、投递与历史的全链路回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/inputsource"
	"mimac.local/mimac/internal/platform/runningapp"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/testutil/dotfixture"
	"mimac.local/mimac/internal/voicetools"
)

// Use the application's actual dispatcher, including the handoff between
// Transcript on the audio worker and the completion on the main thread.
func TestMain(m *testing.M) {
	if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" {
		os.Exit(m.Run())
	}
	result := make(chan int, 1)
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.OnWindowAllClosed(func() {})
	mygo.App.WhenReady(func() {
		go func() {
			result <- m.Run()
			mygo.App.Quit()
		}()
	})
	if err := mygo.App.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(<-result)
}

func TestNativeDirectHostMatrix(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" {
		t.Skip("requires the disposable native fixture")
	}
	if os.Getenv("MIMAC_TEXT_MATRIX_P0_ONLY") == "1" {
		runMatrixRoute(t, openAISpeechToolID, []matrixCase{
			{"pipeline_exact", "input", "input", "", false, nil},
			{"pipeline_ambiguous", "textarea", "textarea", "", false, nil},
			{"pipeline_model", "input", "input", "", false, nil},
			{"pipeline_model_no_history", "input", "input", "", false, nil},
			{"pipeline_model_off", "input", "input", "", false, nil},
			{"pipeline_model_failure", "textarea", "textarea", "", false, nil},
			{"history_audio_only", "input", "input", "", false, nil},
			{"history_text_only", "textarea", "textarea", "", false, nil},
			{"history_disabled", "input", "input", "", false, nil},
			{"pipeline_password", "input", "password", "", false, textoutput.ErrSecureInput},
			{"preempt", "input", "textarea", "same_range", true, nil},
		})
		return
	}
	local := browserDirectMatrixCases()
	scrollOnly := os.Getenv("MIMAC_TEXT_MATRIX_SCROLL_ONLY") == "1"
	if scrollOnly {
		local = browserDirectScrollMatrixCases()
	} else if os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") == "cocoa" {
		local = cocoaDirectMatrixCases()
	}

	if os.Getenv("MIMAC_TEXT_MATRIX_RECOVERY_ONLY") == "1" {
		cases := []matrixCase{}
		for _, tc := range local {
			switch tc.name {
			case "post_destroy_gap_caret", "rebuild_gap_caret_persistent", "destroy_reused_id", "rebuild_gap_caret", "post_destroy_unnamed", "destroy_unnamed", "lock_gap_caret", "adopt_gap_caret_borrow", "adopt_gap_caret_post", "post_destroy_and_rebuild", "post_destroy_to_sibling", "marker_range_once", "marker_range_persistent", "offline_dot", "destroy_to_sibling", "rebuild_gap_off", "destroy_and_rebuild", "adopt_gap_persistent", "second_field_same_range", "selection_drift", "adopt_gap_post":
				cases = append(cases, tc)
			}
		}
		runMatrixRoute(t, localASRToolID, cases)
		return
	}
	if !t.Run("local", func(t *testing.T) { runMatrixRoute(t, localASRToolID, local) }) {
		return
	}
	if scrollOnly {
		return
	}
	// Of these two routes, only batch recognition admits a new press during drain. Verify it
	// with the real batch sink pointed at the same loopback HTTP protocol.
	t.Run("batch", func(t *testing.T) {
		from := "opaque"
		if os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") == "cocoa" {
			from = "input"
		}
		runMatrixRoute(t, openAISpeechToolID, []matrixCase{
			{"foreign_press", "input", "input", "", false, nil},
			{"preempt", from, "textarea", "same_range", true, nil},
		})
	})
}

// TestNativeDirectSlowAXRegression is the focused before/after entry point for
// the slow AX read regression and its true-overdeadline negative control.
func TestNativeDirectSlowAXRegression(t *testing.T) {
	if os.Getenv("MIMAC_TEXT_MATRIX_WEB_ONLY") != "1" {
		t.Skip("requires the disposable native fixture")
	}
	if got := textoutput.MatrixDirectFinalBudgetMS(); got != 600 {
		t.Fatalf("direct-final budget changed: got %d ms, want 600 ms", got)
	}
	runMatrixRoute(t, localASRToolID, slowAXDirectMatrixCases())
}

func runMatrixRoute(t *testing.T, toolID string, cases []matrixCase) {
	pid, command := nativeFixtureCommands(t)
	requireFocus := func(t *testing.T, action, field string) fixtureResult {
		t.Helper()
		result := command(t, action, field)
		var front int32
		var err error
		mygo.RunOnMain(func() { front, err = runningapp.FrontmostPID() })
		if err != nil || front != int32(pid) || result.Web["hasFocus"] != "true" || result.Web["focused"] != field {
			t.Fatalf("lost fixture focus during %s (pid=%d front=%d, focused=%s)", action, pid, front, result.Web["focused"])
		}
		return result
	}
	currentSource := func(t *testing.T) string {
		t.Helper()
		var id string
		var err error
		mygo.RunOnMain(func() { id, err = inputsource.CurrentID() })
		if err != nil || id == "" {
			t.Fatalf("cannot observe input source: %v", err)
		}
		return id
	}

	requests, finals, count, url := directMatrixServer(t)
	dir := t.TempDir()
	mygo.RunOnMain(func() { mygo.App.SetPath(mygo.PathUserData, dir) })
	s, _ := liveHostFixture(t, nil)
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		t.Fatal(err)
	}
	s.selectedProfile = profile.ID
	s.deviceProfiles = []devicePlugin{{Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID}}
	initialPreferences := defaultHostPreferences()
	initialPreferences.VoicePresentation = voicePresentationFollowTool
	initialPreferences.DirectVoicePresentation = voicePresentationDotBar
	initialPreferences.ShowLiveText = len(cases) > 0 && cases[0].name == "offline_dot"
	if err := saveHostPreferences(filepath.Join(dir, "preferences.json"), initialPreferences); err != nil {
		t.Fatal(err)
	}
	if err := saveToolPreferences(filepath.Join(dir, "tools.json"), toolPreferences{
		Version: 1, Enabled: []string{toolID}, Current: toolID,
	}); err != nil {
		t.Fatal(err)
	}
	mygo.RunOnMain(s.loadPreferences)
	if s.preferencesState.path != filepath.Join(dir, "preferences.json") || s.preferencesState.value.ShowLiveText != initialPreferences.ShowLiveText || s.preferencesState.value.VoicePresentation != voicePresentationFollowTool || s.preferencesState.value.DirectVoicePresentation != voicePresentationDotBar {
		t.Fatalf("cold preferences were not restored: path=%q live_text=%t", s.preferencesState.path, s.preferencesState.value.ShowLiveText)
	}
	// Intercept only the next audio completion after the HTTP request.
	// The worker binds the final focus before posting. Never stall the UI thread.
	var hold atomic.Bool
	queued := make(chan func(), 1)
	s.audioPost = func(fn func()) {
		if hold.Swap(false) {
			queued <- fn
			return
		}
		mygo.RunOnMain(fn)
	}
	s.remoteState.postMain = mygo.RunOnMain
	s.liveAudio.backend = ""
	s.tools = builtInVoiceTools()
	s.toolPreferencesPath = filepath.Join(dir, "tools.json")
	loadedTools, err := readToolPreferences(s.toolPreferencesPath)
	if err != nil {
		t.Fatal(err)
	}
	s.toolPreferences = loadedTools
	if failed := s.restoreVoiceTools(loadedTools, func(id string) error {
		tool := s.voiceToolByID(id)
		if tool == nil {
			return fmt.Errorf("saved voice tool %q is unavailable", id)
		}
		tool.active = true
		return nil
	}); failed {
		t.Fatal("saved voice tools did not restore")
	}
	if s.currentVoiceTool != toolID {
		t.Fatalf("tools.json current was not restored: got %q want %q", s.currentVoiceTool, toolID)
	}
	tool := s.selectedVoiceTool()
	if toolID == localASRToolID {
		tool.snapshot = tool.discover(t.Context(), voicetools.Locator{})
	} else {
		tool.snapshot = voicetools.Snapshot{State: voicetools.Ready}
	}
	if !s.directTextVoiceSelected() {
		t.Fatalf("fixture unavailable: %v", tool.snapshot.State)
	}
	var pipeline *vocabularyHost
	if os.Getenv("MIMAC_TEXT_MATRIX_P0_ONLY") == "1" {
		pipeline = p0Vocabulary(t, true)
		mygo.RunOnMain(func() {
			s.vocabulary = pipeline
			s.preferencesState.value.CleanupEnabled = true
			s.preferencesState.value.CleanupSpacing = true
		})
	}
	sources := make(chan *appleRouteTestPCMSource, 1)
	tool.audioRouteFactory = func(ctx context.Context, cfg audioRouteConfig) (liveAudioRoute, error) {
		source := func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
			src := &appleRouteTestPCMSource{hostPCMSource: newHostPCMSource()}
			select {
			case sources <- src:
				return src, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		closeDevice := func() error { return nil }
		if toolID == openAISpeechToolID {
			client, err := openaispeech.NewClient(openaispeech.Config{BaseURL: url + "/v1", Model: "fixture"})
			if err != nil {
				return nil, err
			}
			return newOpenAISpeechRoute(cfg.Generation, source, closeDevice, func(context.Context) (localRecognizer, error) { return client.NewSink(), nil }, beginDirectTranscript, openaispeech.DefaultTimeout)
		}
		return newLocalASRRoute(ctx, cfg, source, closeDevice, beginDirectTranscript, mygo.Power.KeepRunning)
	}
	t.Cleanup(func() {
		mygo.RunOnMain(func() {
			s.closing = true
			if s.historyJobs != nil {
				s.historyJobs.close()
			}
			if s.audioSession != nil {
				s.audioSession.cancel()
			}
		})
		if s.historyDone != nil {
			waitHostSignal(t, s.historyDone)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if s.audioSession != nil {
			if err := s.audioSession.close(ctx); err != nil {
				t.Error(err)
			}
		}
		mygo.RunOnMain(func() {
			if err := s.plugins.Close(); err != nil {
				t.Error(err)
			}
		})
	})
	var coldDots matrixDots
	if len(cases) > 0 && cases[0].name == "offline_dot" {
		coldDots.library = dotfixture.Library(t, ".")
	}
	attempts := 0
	var delivered bridge.SessionToken

	var deliveryErr error
	var mutations atomic.Int32
	mygo.RunOnMain(func() {
		s.coordinator.voiceAdmitted = s.revokeVoiceDesktop
		s.coordinator.preflightAction = s.preflightToolAction
		if coldDots.library != "" {
			s.voiceOverlay.open = coldDots.open
		}
		s.applyVoicePresentationSelection()
		s.syncVoiceBinding()
		s.refreshLiveAudio()
		// The completion receiver captured its dispatcher above. In this direct
		// route only historyMutationFinished posts through the remaining hook.
		s.audioPost = func(fn func()) { mutations.Add(1); mygo.RunOnMain(fn) }
		if h := s.audioSession; h != nil {
			deliver := h.deliver
			h.deliver = func(token bridge.SessionToken, text string) (bool, error) {
				attempts++
				delivered = token
				// A change between releasing the reply and consuming it
				// must never allow the test to type outside its own PID.
				if front, err := runningapp.FrontmostPID(); err != nil || front != int32(pid) {
					t.Error("browser lost foreground before delivery")
					return false, textoutput.ErrTargetChanged
				}
				start := time.Now()
				handled, err := deliver(token, text)

				deliveryErr = err
				t.Logf("session=%d delivery=%v result=%s%s", token.ID(), time.Since(start), dictationOutputErrorCode(err), directFinalTraceFields(textoutput.DeliveryDiagnostics(err)))
				return handled, err
			}
		}
	})
	if s.liveAudio.connection == nil {
		t.Fatal("audio route did not start", s.report.AudioError)
	}
	waitHostSignal(t, s.liveAudio.connection.Done())
	device, _ := bridge.NewDevice("live-host", 1)
	input := s.inputSource.(*fakeInputSourceController)
	historySize := 0
	completed := 0
	for n, tc := range cases {
		if !t.Run(tc.name, func(t *testing.T) {
			slowAX := tc.slowAX()
			textoutput.ResetMatrixAXStats()
			for deadline := time.Now().Add(3 * time.Second); !s.liveAudio.connection.Ready(); time.Sleep(time.Millisecond) {
				if err := s.liveAudio.connection.Err(); err != nil || time.Now().After(deadline) {
					t.Fatalf("route not ready: %v", err)
				}
			}
			// Return through an ordinary field when secure input was the prior
			// target; then focus the requested field for this press.
			if n > 0 && matrixSecureField(cases[n-1].end) && tc.start != "input" {
				requireFocus(t, "reset", "input")
			}
			dots := &coldDots

			before := requireFocus(t, "reset", tc.start)
			initial := currentSource(t)
			text := fmt.Sprintf("同句验证 %d MiMac 中文🙂", n+1)
			if tc.name == "preempt" {
				text = "上一句排队 MiMac 中文🙂"
			}
			raw := text
			if pipeline != nil {
				raw = "用node js写，支持API和3个，v1.02 0017"
				text = raw
				switch tc.name {
				case "pipeline_exact", "history_audio_only", "history_text_only", "history_disabled":
					text = "用Node.js写，支持 API 和 3 个，v1.02 0017"
				case "pipeline_model", "pipeline_model_no_history", "pipeline_model_off", "pipeline_model_failure":
					raw = "我们明天上午开会，改成明天下午开会。"
					text = raw
					if tc.name == "pipeline_model" || tc.name == "pipeline_model_no_history" {
						text = "我们明天下午开会。"
					}
				case "pipeline_ambiguous":
					raw = "Cloud Code 与 Google Cloud Code"
					text = raw
				}
			}
			var corrections atomic.Int32
			if strings.HasPrefix(tc.name, "pipeline_model") {
				service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					corrections.Add(1)
					body, _ := io.ReadAll(r.Body)
					if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || !strings.Contains(string(body), raw) {
						t.Error("unexpected correction input")
					}
					if tc.name == "pipeline_model_failure" {
						w.WriteHeader(503)
						return
					}
					// Deliberately exceed the entire AX delivery budget.
					time.Sleep(650 * time.Millisecond)
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"model":"selected","choices":[{"index":0,"message":{"role":"assistant","content":"我们明天下午开会。"},"finish_reason":"stop"}]}`)
				}))
				defer service.Close()
				panel := speechPanelFixture(t, service.URL)
				if tc.name == "pipeline_model_no_history" {
					// Same model name, two accounts. The manual account must receive no traffic.
					other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("speech sent to the manual account") }))
					defer other.Close()
					real := panel.selection.Active
					manual := addSpeechConnection(t, panel, other.URL)
					cfg, err := panel.selection.edit(manual, "selected", false, true)
					testutil.NoError(t, err)
					panel.selection = cfg
					chooseSpeechForTest(t, &shell{languageModels: panel}, real)
				}
				if tc.name != "pipeline_model_off" {
					toggleModelForTest(t, &shell{languageModels: panel}, true)
				}
				mygo.RunOnMain(func() { s.languageModels = panel })
				defer mygo.RunOnMain(func() { s.languageModels = nil })
			}
			saveHistory := tc.name != "history_disabled" && tc.name != "pipeline_model_no_history"
			keepText := saveHistory && tc.name != "history_audio_only"
			keepAudio := saveHistory && tc.name != "history_text_only"
			var board *textoutput.MatrixClipboard
			selectionGap := tc.name == "post_destroy_gap_caret" || tc.rebuildGap() || tc.lockGap() || tc.adoptedGap() || tc.name == "missing_before_post" || tc.name == "drift_after_gap"
			if strings.HasPrefix(tc.name, "marker_range_") || tc.keep || tc.action != "" || matrixUsesPaste(tc.end) || selectionGap || slowAX || tc.slowBoard() || tc.inputCounterChange() {
				board = textoutput.SeedMatrixClipboard(t, text)
				if tc.name == "legacy_formats" {
					board.Copy(t, "legacy")
				}
			}
			mygo.RunOnMain(func() {
				if tc.name == "copy_before_post" {
					board.CopyBeforePost()
				}
				s.setHistoryRetention(false, keepText)
				s.setHistoryRetention(true, keepAudio)
				s.preferencesState.value.CopyDictationToClipboard = tc.keep
				if n > 0 {
					s.preferencesState.value.ShowLiveText = false
					s.syncVoiceOverlay()
				}
				if tc.name == "offline_dot" {
					if !s.voicePresentationActive() || s.voiceOverlay.err != nil || s.voiceOverlay.mode != voicePresentationDotBar || s.voiceOverlay.view != nil || s.window != nil || !s.preferencesState.value.ShowLiveText {
						t.Errorf("invalid cold state: active=%t mode=%q err=%v", s.voicePresentationActive(), s.voiceOverlay.mode, s.voiceOverlay.err)
					}
					t.Logf("cold active=%t mode=%s opened=%t", s.voicePresentationActive(), s.voiceOverlay.mode, s.voiceOverlay.view != nil)
				}
			})
			priorAttempts := attempts
			priorMutations := mutations.Load()
			preempt := tc.name == "preempt"
			blocked := tc.reject != nil
			press, err := bridge.NewPressToken(device, s.voiceButtonID(), uint64(n+1))
			if err != nil {
				t.Fatal(err)
			}
			edge := func(kind devices.EdgeKind) bridge.SessionSnapshot {
				var state bridge.SessionSnapshot
				mygo.RunOnMain(func() {
					s.handleDeviceEvent(devices.InputEvent{State: devices.InputStateConnected, Device: device, Edges: []devices.Edge{{Kind: kind, Press: press}}})
					state = s.coordinator.core.Snapshot().Session
				})
				if state.Press != press || state.Binding.Policy() != bridge.PolicyAudio {
					t.Fatalf("edge %d rejected: %+v", kind, state)
				}
				return state
			}
			active := edge(devices.EdgeDown)
			var history *historyPress
			mygo.RunOnMain(func() { history = s.desktopPress })
			if history == nil || history.token != active.Token || history.text != keepText || history.audio != keepAudio || (history.id != "") != (keepAudio || keepText) || history.clipboardGuard == nil {
				t.Fatal("missing press identity or clipboard guard")
			}
			progress := fmt.Sprintf("用例 %d/%d", n+1, len(cases))
			if len(cases) == 1 {
				progress = "单项"
			}
			if toolID == openAISpeechToolID {
				progress = "批量 · " + progress
			}
			src, pcm := feedMatrixPCM(t, sources, n == 0 && toolID == localASRToolID, progress)
			if tc.name == "offline_dot" {
				var revealed bool
				mygo.RunOnMain(func() {
					revealed = dots.voiceDotView != nil && dots.visible && !dots.awaitingPaint && dots.token == active.Token && dots.draws > 0
				})
				if !revealed {
					t.Fatal("first utterance never painted and revealed")
				}
			}
			if corrections.Load() != 0 || count.Load() != int32(n) || currentSource(t) != initial {
				t.Fatal("request or input switch before release")
			}
			if tc.name == "new_copy" {
				board.Copy(t, "during press")
			}
			released := edge(devices.EdgeUp)
			if released.Token != active.Token || released.Phase != bridge.PhaseDraining {
				t.Fatal("release lost its original session")
			}
			samples := checkMatrixWAV(t, requests, pcm)
			if tc.name == "foreign_press" {
				other := otherDevice(t, device.Generation())
				foreign, err := bridge.NewPressToken(other, s.voiceButtonID(), 1)
				if err != nil {
					t.Fatal(err)
				}
				mygo.RunOnMain(func() {
					for _, kind := range []devices.EdgeKind{devices.EdgeDown, devices.EdgeUp} {
						accepted, err := s.coordinator.accept(devices.InputEvent{State: devices.InputStateConnected, Device: other, Edges: []devices.Edge{{Kind: kind, Press: foreign}}})
						snap := s.coordinator.core.Snapshot()
						if !accepted || err != nil || snap.HasPending || snap.HasDeferredVoice || snap.Session.Token != active.Token || history.revoked.Load() || s.desktopPress != history {
							t.Errorf("foreign edge displaced draining result: %+v err=%v", snap, err)
						}
					}
					_, err := s.coordinator.accept(devices.InputEvent{State: devices.InputStateDisconnected, Device: other})
					if err != nil {
						t.Error(err)
					}
				})
			}
			action := "snapshot"
			bound := tc.end
			if tc.action != "" || tc.inputCounterChange() || tc.name == "capture_live_switch" || tc.name == "window_switch" {
				bound = tc.start
			}
			if tc.start != bound {
				action = "same_range"
				if matrixSecureField(tc.end) {
					action = "focus"
				}
			}
			if currentSource(t) != initial {
				t.Fatal("input source changed before fixture focus")
			}
			if tc.caretGap() {
				action = "move_caret"
			}
			ready := requireFocus(t, action, bound)
			deliverySource := currentSource(t)
			if action == "focus" && matrixSecureField(bound) && deliverySource != initial {
				// macOS may switch to an ASCII input source on secure focus.
				// Verify the app against the source observed on each side of that transition.
				t.Log("system input source changed during secure fixture focus")
				initial = deliverySource
			}
			sourceSame := deliverySource == initial
			fieldSame := ready.Web[bound] == before.Web[bound]
			if ready.Web["keyCount"] != "0" || ready.Web["pasteCount"] != "0" || !fieldSame || !sourceSame {
				t.Fatalf("editor changed before final press=%d field_unchanged=%v source_same=%v %s", n+1, fieldSame, sourceSame, matrixEvents(ready))
			}
			if tc.action == "replace_input" || tc.action == "scroll_replace_input" || tc.name == "scroll_preserve" || tc.name == "copy_before_borrow_editor" {
				defer textoutput.ArmMatrixPasteOnly()()
			}
			beforeBorrowCopy := tc.name == "copy_before_borrow_editor" || tc.name == "copy_before_borrow_opaque"
			if beforeBorrowCopy {
				done := board.CopyBeforeBorrow(history.clipboardGuard)
				defer func() {
					if !done() {
						t.Error("independent copy was not exercised")
					}
				}()
			}
			if tc.name == "destroy_reused_id" {
				matched := textoutput.ArmMatrixReusedID()
				defer func() {
					if !matched() {
						t.Error("did not duplicate the original field ID")
					}
				}()
			}
			if tc.unnamedSlot() {
				defer textoutput.ArmMatrixUnnamedEditor()()
			}
			if tc.replacedAfterBorrow() && !tc.caretGap() {
				defer textoutput.ArmMatrixAdoptRange()()
			}
			var markerReads func() int32
			if strings.HasPrefix(tc.name, "marker_range_") {
				markerReads = textoutput.ArmMatrixMarkerGap(!blocked)
				defer markerReads()
			}
			var gapReads func() int32
			if selectionGap {
				baseline := "2-5"
				if tc.caretGap() {
					baseline = "0-0"
				}
				if ready.Web["inputRange"] != baseline {
					t.Fatalf("unexpected range %q, want %s", ready.Web["inputRange"], baseline)
				}
				if tc.name == "rebuild_gap_caret_persistent" {
					gapReads = textoutput.ArmMatrixBothRangeGaps()
				} else if tc.lockGap() {
					gapReads = textoutput.ArmMatrixCaptureRangeGap(!blocked && !tc.caretGap())
				} else {
					gapReads = textoutput.ArmMatrixSelectionGap(tc.name == "missing_before_post" || tc.name == "adopt_gap_post" || tc.name == "adopt_gap_caret_post", tc.adoptedGap(), tc.adoptedGap() && !blocked && !tc.caretGap())
				}
				defer gapReads()
			}
			var windowReads func() int32
			var fault func() bool
			var transition string
			var atFault chan struct{}
			var resumeFault chan bool
			switch tc.name {
			case "capture_leaf", "capture_parent", "capture_live_switch", "window_once", "window_persistent", "window_switch":
				depth := 1
				if tc.name == "capture_parent" {
					depth = 2
				}
				if tc.name == "capture_live_switch" || tc.name == "window_switch" {
					transition = "same_range"
				} else if tc.name == "capture_leaf" && tc.end == "opaque" {
					transition = "rewrap"
				}
				var pause func() bool
				if transition != "" {
					atFault, resumeFault = make(chan struct{}), make(chan bool, 1)
					pause = func() bool {
						close(atFault)
						select {
						case ok := <-resumeFault:
							return ok
						case <-time.After(time.Second):
							return false
						}
					}
				}
				if strings.HasPrefix(tc.name, "window_") {
					windowReads = textoutput.ArmMatrixWindowRead(tc.name == "window_persistent", pause)
					defer windowReads()
				} else {
					fault = textoutput.ArmMatrixCaptureFault(depth, pause)
					defer fault()
				}
			}
			hold.Store(tc.action != "" || tc.inputCounterChange())
			start := time.Now()
			if tc.slowBoard() {
				delay := 410 * time.Millisecond
				if blocked {
					delay = 650 * time.Millisecond
				}
				stop := textoutput.ArmMatrixSlowBoard(delay)
				defer func() {
					if !stop() {
						t.Error("missing clipboard snapshot injection")
					}
					t.Logf("snapshot_delay=%s host_delay=350ms budget_ms=%d", delay, textoutput.MatrixDirectFinalBudgetMS())
				}()
			}
			if slowAX {
				stop := textoutput.ArmMatrixSlowAX(tc.readDelay(), blocked)
				defer func() {
					calls, total := stop()
					t.Logf("slow_ax_injected_calls=%d delay_total=%s budget_ms=%d", calls, total, textoutput.MatrixDirectFinalBudgetMS())
					if calls < 2 || (blocked && total < 650*time.Millisecond) {
						t.Error("missing AX delay injection")
					}
				}()
			}
			if tc.inputCounterChange() {
				stop := textoutput.ArmMatrixInputCounterChange(func() bool {
					action := tc.inputCounterAction()
					result := make(chan fixtureResult, 1)
					go func() { result <- command(t, action, tc.end) }()
					select {
					case changed := <-result:
						ok := changed.Web["hasFocus"] == "true" && changed.Web["focused"] == tc.end &&
							changed.Web["keyCount"] == "0" && changed.Web["pasteCount"] == "0" && changed.Web["pasteShortcuts"] == "0"
						if tc.name == "input_counter_focus_return" {
							ok = ok && changed.Web["focusReturned"] == "1" && changed.Web["inputRange"] == "2-5"
						}
						if tc.name == "input_counter_same_leaf_same_range" {
							ok = ok && changed.Web["inputRange"] == "2-5"
						}
						if tc.name == "input_counter_selection_drift" {
							ok = ok && changed.Web["inputRange"] == "0-0"
						}
						if ok && os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") != "cocoa" {
							ok = textoutput.MatrixDOMSelection(int32(pid), tc.end, action == "move_caret")
						}
						return ok
					case <-time.After(6 * time.Second):
						return false
					}
				})
				defer func() {
					fired, reads := stop()
					t.Logf("input_counter_injected=%t affected_counter_reads=%d", fired, reads)
					if !fired || reads == 0 {
						t.Error("missing locked-target input-counter change injection")
					}
				}()
			}
			select {
			case finals <- raw:
			case <-time.After(time.Second):
				t.Fatal("request abandoned before final")
			}
			if transition != "" {
				select {
				case <-atFault:
					changed := command(t, transition, tc.end)
					ok := changed.Web["hasFocus"] == "true" && changed.Web["focused"] == tc.end && changed.Web["keyCount"] == "0" && changed.Web["pasteCount"] == "0" && (transition != "rewrap" || changed.Web["rewrapped"] == "true")
					resumeFault <- ok
					if !ok {
						t.Fatal("invalid capture transition")
					}
				case <-time.After(time.Second):
					t.Fatal("missing capture fault")
				}
			}
			var notice *dictationDeliveryNotice
			if tc.action != "" || tc.inputCounterChange() {
				var resume func()
				select {
				case resume = <-queued:
				case <-time.After(3 * time.Second):
					t.Fatal("no queued final")
				}
				// The fixture itself can trigger macOS secure input at either
				// post-capture focus edge. Only accept the system's ASCII
				// layout, observed on that exact edge before delivery resumes.
				secureTransition := matrixSecureField(tc.end) && (tc.action == "focus" || tc.action == "borrow")
				if secureTransition && currentSource(t) != initial {
					t.Fatal("input source changed before secure transition")
				}
				observeSecureFocus := func() bool {
					id, err := inputsource.CurrentID()
					if err != nil || id == "" {
						return false
					}
					if id == initial {
						return true
					}
					layout, err := inputsource.ASCIILayoutID()
					if err != nil || id != layout {
						return false
					}
					t.Log("observed ASCII layout at secure fixture transition")
					initial = id
					return true
				}
				if tc.action == "after_app_batch" {
					stop := textoutput.ArmMatrixAppTransition(func() bool {
						changed := command(t, "same_range", tc.end)
						return changed.Web["focused"] == tc.end && changed.Web["hasFocus"] == "true" &&
							changed.Web["keyCount"] == "0" && changed.Web["pasteCount"] == "0" &&
							textoutput.MatrixDOMSelection(int32(pid), tc.end, false)
					})
					defer func() {
						if !stop() {
							t.Error("missing native focus change between AX batches")
						}
					}()
				} else if tc.action == "borrow" {
					mygo.RunOnMain(func() {
						board.OnBorrow(history.clipboardGuard, func() bool {
							// The page answers independently of the MyGo main loop. Check its
							// own focus receipt before permitting the next AX observation.
							if tc.replacedAfterBorrow() {
								check, release := textoutput.MatrixTrackReplacement(int32(pid), tc.end, tc.caretGap())
								if check == nil {
									return false
								}
								defer release()
								changed := command(t, "replace_input", tc.end)
								ok := changed.Web["hasFocus"] == "true" && changed.Web["focused"] == tc.end && changed.Web["replacedInput"] == "true" && ready.Web["replacedInput"] == "false" && changed.Web[tc.end+"Range"] == ready.Web["inputRange"] && check() && changed.Web["inputs"] == "0" && changed.Web["pasteCount"] == "0" && changed.Web["keyCount"] == "0"
								t.Logf("replaced while leased=%t target=%s", ok, tc.end)
								return ok
							}
							if tc.name == "drift_after_gap" {
								changed := command(t, "move_caret", tc.end)
								return changed.Web["hasFocus"] == "true" && changed.Web["focused"] == tc.end && changed.Web["inputRange"] == "0-0" && changed.Web["keyCount"] == "0" && changed.Web["pasteCount"] == "0"
							}
							changed := command(t, "focus", tc.end)
							ok := changed.Web["hasFocus"] == "true" && changed.Web["focused"] == tc.end && changed.Web["keyCount"] == "0" && changed.Web["pasteCount"] == "0"
							if secureTransition {
								ok = ok && observeSecureFocus()
							}
							t.Logf("borrowed lease password transition=%t", ok)
							return ok
						})
					})
				} else if tc.action != "" {
					var replaced func() bool
					if tc.action == "replace_input" || tc.action == "scroll_replace_input" {
						check, release := textoutput.MatrixTrackReplacement(int32(pid), tc.end, tc.caretGap())
						if check == nil {
							t.Fatal("missing original browser editor")
						}
						defer release()
						replaced = check
					}
					changed := requireFocus(t, tc.action, tc.end)
					if tc.name == "last_click" || tc.name == "click_selection" {
						if os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") != "cocoa" && !textoutput.MatrixDOMSelection(int32(pid), tc.end, tc.name == "last_click") {
							t.Fatal("second field caret did not reach editor")
						}
						defer textoutput.ArmMatrixCompletedClick()()
					}
					if tc.action == "scroll_wheel_live" {
						if changed.Web["scrollTop"] != "64" || changed.Web["scrollSameLeaf"] != "true" ||
							changed.Web["scrollOriginalConnected"] != "true" || changed.Web["scrollFocusSame"] != "true" ||
							changed.Web[tc.end+"Range"] != "2-5" {
							t.Fatal("wheel fixture did not preserve the initial editor state")
						}
						wheelBefore, err := strconv.Atoi(changed.Web["wheelEvents"])
						if err != nil {
							t.Fatalf("invalid wheel event baseline %q: %v", changed.Web["wheelEvents"], err)
						}
						scrollBefore, err := strconv.Atoi(changed.Web["scrollEvents"])
						if err != nil {
							t.Fatalf("invalid scroll event baseline %q: %v", changed.Web["scrollEvents"], err)
						}
						x, err := strconv.ParseFloat(changed.Web["scrollWheelX"], 64)
						if err != nil {
							t.Fatalf("invalid wheel x coordinate %q: %v", changed.Web["scrollWheelX"], err)
						}
						y, err := strconv.ParseFloat(changed.Web["scrollWheelY"], 64)
						if err != nil {
							t.Fatalf("invalid wheel y coordinate %q: %v", changed.Web["scrollWheelY"], err)
						}
						if err := postMatrixScrollWheel(t, int32(pid), x, y, 64, func() bool {
							deadline := time.Now().Add(250 * time.Millisecond)
							for time.Now().Before(deadline) {
								check := command(t, "snapshot", tc.end)
								if check.Web["hasFocus"] != "true" || check.Web["focused"] != tc.end {
									return false
								}
								if check.Web["overScrollScene"] == "true" {
									return true
								}
							}
							return false
						}); err != nil {
							t.Fatalf("post scroll wheel to fixture pid %d: %v", pid, err)
						}
						deadline := time.Now().Add(time.Second)
						for {
							changed = command(t, "snapshot", tc.end)
							wheelAfter, wheelErr := strconv.Atoi(changed.Web["wheelEvents"])
							scrollAfter, scrollErr := strconv.Atoi(changed.Web["scrollEvents"])
							if wheelErr != nil || scrollErr != nil {
								t.Fatalf("invalid wheel/scroll event counts: wheel=%q scroll=%q", changed.Web["wheelEvents"], changed.Web["scrollEvents"])
							}
							top, err := strconv.ParseFloat(changed.Web["scrollTop"], 64)
							if err != nil {
								t.Fatal("missing wheel scroll position", err)
							}
							if wheelAfter > wheelBefore && scrollAfter > scrollBefore && top >= 0 && top < 64 {
								break
							}
							if time.Now().After(deadline) {
								t.Logf("point %v,%v pageWheel %q move %q", x, y, changed.Web["pageWheel"], changed.Web["pageMove"])
								t.Fatalf("targeted CoreGraphics wheel did not scroll the focused fixture: before_top=%s after_top=%s wheel=%d->%d scroll=%d->%d",
									ready.Web["scrollTop"], changed.Web["scrollTop"], wheelBefore, wheelAfter, scrollBefore, scrollAfter)
							}
							time.Sleep(10 * time.Millisecond)
						}
					}
					if secureTransition {
						var ok bool
						mygo.RunOnMain(func() { ok = observeSecureFocus() })
						if !ok {
							t.Fatal("unexpected secure input source")
						}
					}
					if changed.Web["keyCount"] != "0" || changed.Web["pasteCount"] != "0" ||
						tc.action == "replace_input" && (ready.Web["replacedInput"] != "false" || changed.Web["replacedInput"] != "true" ||
							ready.Web["inputRange"] != changed.Web[tc.end+"Range"] || (!tc.caretGap() && ready.Web["inputRange"] != "2-5") || changed.Web["inputs"] != "0") ||
						tc.action == "scroll_live" && (ready.Web["scrollTop"] != "64" || changed.Web["scrollTop"] != "0" ||
							changed.Web["scrollSameLeaf"] != "true" || changed.Web["scrollOriginalConnected"] != "true" || changed.Web["scrollFocusSame"] != "true" ||
							ready.Web["scrollInputRange"] != "2-5" || changed.Web[tc.end+"Range"] != "2-5") ||
						tc.action == "scroll_wheel_live" && (ready.Web["scrollTop"] != "64" || changed.Web["scrollTop"] == "64" ||
							changed.Web["scrollSameLeaf"] != "true" || changed.Web["scrollOriginalConnected"] != "true" || changed.Web["scrollFocusSame"] != "true" ||
							ready.Web["scrollInputRange"] != "2-5" || changed.Web[tc.end+"Range"] != "2-5" ||
							changed.Web["wheelEvents"] == "0" || changed.Web["scrollEvents"] == "0") ||
						tc.action == "scroll_replace_input" && (ready.Web["scrollTop"] != "64" || changed.Web["scrollTop"] != "0" ||
							ready.Web["scrollSameLeaf"] != "true" || changed.Web["scrollSameLeaf"] != "false" || changed.Web["scrollOriginalConnected"] != "false" ||
							changed.Web["scrollFocusSame"] != "false" || changed.Web["replacedInput"] != "true" || ready.Web["scrollInputRange"] != "2-5" ||
							changed.Web[tc.end+"Range"] != "2-5" || changed.Web["inputs"] != "0") ||
						tc.action == "rewrap" && (ready.Web["rewrapped"] != "false" || changed.Web["rewrapped"] != "true") ||
						tc.action == "move_caret" && tc.name != "last_click" && (ready.Web["inputRange"] != "2-5" || changed.Web["inputRange"] != "0-0") {
						t.Fatal("invalid pre-send DOM transition")
					}
					if replaced != nil && !replaced() || (tc.action == "scroll_live" || tc.action == "scroll_wheel_live") &&
						!textoutput.MatrixDOMSelection(int32(pid), tc.end, tc.caretGap()) {
						t.Fatal("input transition did not reach native focus and range")
					}
					if tc.action == "scroll_live" || tc.action == "scroll_wheel_live" || tc.action == "scroll_replace_input" {
						t.Logf("scroll_top=%s same_leaf=%s original_connected=%s focused_same=%s range=%s", changed.Web["scrollTop"],
							changed.Web["scrollSameLeaf"], changed.Web["scrollOriginalConnected"], changed.Web["scrollFocusSame"], changed.Web["scrollInputRange"])
						if tc.action == "scroll_wheel_live" {
							t.Logf("targeted_wheel_events=%s scroll_events=%s", changed.Web["wheelEvents"], changed.Web["scrollEvents"])
						}
					}
					t.Logf("bound=%s action=%s focused=%s final_to_change=%v", bound, tc.action, tc.end, time.Since(start))
				}
				if preempt {
					notice = matrixPreempt(t, s, device, uint64(n+2), history)
				}
				mygo.RunOnMain(resume)
			}
			for {
				var busy bool
				mygo.RunOnMain(func() { busy = s.coordinator.core.Snapshot().HasSession })
				if !busy {
					break
				}
				if time.Since(start) > 5*time.Second {
					t.Fatal("host did not finish")
				}
				time.Sleep(5 * time.Millisecond)
			}
			elapsed := time.Since(start)
			after := requireFocus(t, "snapshot", tc.end)
			// Host idle is not a renderer acknowledgement. Sample a posted
			// Unicode event for a bounded time, never resending it. Stop at
			// any field or event change, including a change in another field.
			if !preempt && !blocked && tc.end != "readonly" && textoutput.DeliveryDiagnostics(deliveryErr).FinalTransport == "unicode_event" &&
				textoutput.DictationDeliveryStatus(deliveryErr) == textoutput.DeliverySentUnverified {
				const observe = 250 * time.Millisecond
				for sample := 1; after.Web[tc.end] == before.Web[tc.end] && after.Web["keyCount"] == "0" && after.Web["inputs"] == "0" &&
					after.Web["pasteCount"] == "0" && after.Web["enterCount"] == "0"; sample++ {
					checkMatrixFields(t, before, after, "", text, false)
					if after.Other != "untouched" || currentSource(t) != initial {
						t.Fatal("unrelated change while awaiting renderer")
					}
					sinceIdle := time.Since(start) - elapsed
					t.Logf("press=%d pending_sample=%d since_idle=%s %s", n+1, sample, sinceIdle, matrixEvents(after))
					if sinceIdle >= observe {
						break
					}
					after = requireFocus(t, "snapshot", tc.end)
					if time.Since(start)-elapsed > observe {
						t.Fatalf("renderer observation exceeded 250 ms: since_idle=%s target_changed=%t %s", time.Since(start)-elapsed, after.Web[tc.end] != before.Web[tc.end], matrixEvents(after))
					}
				}
			}
			t.Logf("press=%d %s", n+1, matrixEvents(after))
			if tc.action == "replace_input" || tc.action == "scroll_replace_input" {
				expected := "L|" + text + "|R"
				if tc.caretGap() {
					expected = text + before.Web[tc.end]
				}
				t.Logf("replaced_editor=%s target_received_exact=%t original_unchanged=%t", tc.end,
					after.Web[tc.end] == expected, before.Web[tc.start] == after.Web[tc.start])
			}
			if tc.name == "dom_rewrap" && after.Web[tc.end] != "L|"+text+"|R" {
				// Preserve the first snapshot as the verdict. A second read only
				// distinguishes a late renderer update from two empty snapshots.
				later := requireFocus(t, "snapshot", tc.end)
				t.Logf("rewrap_follow_up since_idle=%s exact=%t %s", time.Since(start)-elapsed, later.Web[tc.end] == "L|"+text+"|R", matrixEvents(later))
			}
			written := tc.end
			if blocked || preempt || tc.end == "readonly" {
				written = ""
			}
			if windowReads != nil {
				d := textoutput.DeliveryDiagnostics(deliveryErr)
				if deliveryErr == nil {
					d = history.finalDiagnostic
				}
				n := windowReads()
				t.Logf("window_reads=%d step=%s first=%d last=%d refetches=%d sent=%t remaining_ms=%d", n, d.Step, d.FirstAXCode, d.LastAXCode, d.FocusRefetches, d.Sent, d.RemainingMS)
				if n < 2 || d.FocusRefetches != 1 || d.FirstAXCode != -25204 || d.FirstAXStep != "anchor" || d.Sent == blocked ||
					tc.name == "window_persistent" && (n != 2 || d.Step != "anchor" || d.LastAXCode != -25204 || d.RefetchAdopted) {
					t.Errorf("window capture failed: %+v", d)
				}
			}
			checkMatrixFields(t, before, after, written, text, tc.name == "last_click" || tc.caretGap())
			keys, pastes := after.Web["keyCount"], after.Web["pasteCount"]
			if preempt {
				if attempts != priorAttempts || keys != "0" || pastes != "0" || s.dictationDeliveryNotice != notice || notice.message != "newer prompt" || s.uninsertedDictation != "newer menu" || after.Web["inputs"] != "0" {
					t.Fatal("superseded press changed the desktop")
				}
			} else if delivered != active.Token || attempts != priorAttempts+1 || textoutput.DictationDeliveryStatus(deliveryErr) == textoutput.DeliveryClipboardRestoreFailed {
				t.Fatal("missing or repeated delivery")
			}
			sourceUnchanged := currentSource(t) == initial
			if after.Other != "untouched" || after.Web["enterCount"] != "0" ||
				count.Load() != int32(n+1) || !sourceUnchanged || input.currentCalls != 0 || len(input.selectCalls) != 0 ||
				src.closed.Load() != 1 {
				t.Fatalf("unexpected side effect on press %d: other_unchanged=%t enter=%s requests=%d source_unchanged=%t source_calls=%d selects=%d closes=%d", n+1, after.Other == "untouched", after.Web["enterCount"], count.Load(), sourceUnchanged, input.currentCalls, len(input.selectCalls), src.closed.Load())
			}
			if (keys != "0" && keys != "1") || (pastes != "0" && pastes != "1") {
				t.Fatalf("repeat delivery press=%d attempts=%d %s", n+1, attempts, matrixEvents(after))
			}
			if !preempt {
				tc.checkReceipt(t, after, start, deliveryErr)
			}
			if tc.action == "scroll_wheel_live" {
				// Finish the browser's scroll animation after checking delivery.
				// No delay or retry is allowed inside the write transaction.
				deadline := time.Now().Add(time.Second)
				settled := after
				for settled.Web["wheelSettled"] != "1" && time.Now().Before(deadline) {
					settled = command(t, "snapshot", tc.end)
				}
				if settled.Web["wheelSettled"] != "1" || settled.Web["wheelEvents"] != "1" || settled.Web[tc.end] != after.Web[tc.end] || settled.Web["inputs"] != after.Web["inputs"] {
					t.Fatal("wheel did not finish with one stable write")
				}
				t.Logf("wheel_end_top=%s inputs=%s", settled.Web["scrollTop"], settled.Web["inputs"])
			}
			if tc.end == "readonly" || blocked {
				var retained bool
				mygo.RunOnMain(func() { retained = s.uninsertedDictation == text })
				if !retained {
					t.Fatal("lost recoverable transcript")
				}
			}
			disposition := history.clipboardGuard.Disposition()
			if board != nil {
				want := "restored"
				retainClipboard := tc.name == "keep" || tc.name == "rebuild_gap_keep"
				if retainClipboard {
					want = "retained"
				}
				if markerReads != nil || beforeBorrowCopy || tc.name == "last_click" || tc.name == "scroll_default" || tc.name == "scroll_wheel_default" ||
					(blocked || preempt) && tc.action != "borrow" && tc.name != "rebuild_gap_caret_persistent" && !retainClipboard {
					want = "unchanged"
				}
				board.Check(t, want)
				if tc.name == "copy_before_post" {
					if disposition != "changed" {
						t.Fatalf("expected lost lease, got %s", disposition)
					}
				} else if want != "unchanged" && disposition != want || want == "unchanged" && disposition != "none" && disposition != "blocked" {
					t.Fatalf("receipt mismatch: %s", disposition)
				}
			}
			if tc.name == "offline_dot" {
				dots.checkExit(t, s)
			}
			var want dictationhistory.Outcome
			if keepAudio && !keepText {
				want.Reason = dictationhistory.ReasonTextNotRetained
			}
			switch {
			case preempt:
				want.Delivery = dictationhistory.DeliveryAvailable
			case tc.name == "marker_range_persistent" || tc.rebuildGap() && blocked || tc.name == "adopt_gap_persistent" || tc.name == "adopt_gap_persistent_keep" || tc.name == "lock_gap_persistent":
				// A missing range is not evidence of a different selection.
				want.Delivery = dictationhistory.DeliveryBlocked
			case tc.reject == textoutput.ErrSelectionChanged:
				want.Delivery, want.Detail = dictationhistory.DeliveryBlocked, dictationhistory.DetailSelectionChanged
			case textoutput.DictationDeliveryStatus(deliveryErr) == textoutput.DeliverySentUnverified:
				want.Delivery = dictationhistory.DeliveryUnverified
			case blocked || tc.end == "readonly":
				want.Delivery = dictationhistory.DeliveryBlocked
			}
			var expectedMutations int32
			if keepText || keepAudio {
				historySize++
				expectedMutations = int32(1 + boolNumber(want.Delivery != ""))
			}
			checkMatrixHistory(t, s, historySize, text, history, want)
			countMutations := mutations.Load() - priorMutations
			if countMutations != expectedMutations {
				t.Fatalf("history mutation count %d", mutations.Load())
			}
			receipt := string(textoutput.DictationDeliveryStatus(deliveryErr))
			if preempt {
				receipt = "superseded"
			}
			depth, batch, single, pidCalls, timeouts, hits := textoutput.MatrixAXStats()
			t.Logf("ax_depth=%d ax_batch=%d ax_single=%d ax_pid=%d ax_timeout=%d ax_hits=%d", depth, batch, single, pidCalls, timeouts, hits)
			diagnostic := textoutput.DeliveryDiagnostics(deliveryErr)
			if deliveryErr == nil {
				diagnostic = history.finalDiagnostic
			}
			if markerReads != nil {
				n := markerReads()
				t.Logf("marker write numeric selection reads=%d transport=%s blocked=%t", n, diagnostic.FinalTransport, blocked)
				if n != 2 || blocked && diagnostic.RetryReadResult != "still_missing" || !blocked && diagnostic.RetryReadResult != "recovered" || diagnostic.FinalTransport != "ax_text_operation" || blocked && diagnostic.Reason != "missing_selection" || !blocked && after.Web["inputs"] != "1" {
					t.Fatalf("wrong marker delivery: %+v %s", diagnostic, matrixEvents(after))
				}
			}
			if diagnostic.FollowedClick != (tc.name == "last_click") {
				t.Fatalf("unexpected click receipt: followed=%v", diagnostic.FollowedClick)
			}
			if !preempt {
				t.Logf("receipt_depth=%d transport=%s", diagnostic.AXDepth, diagnostic.FinalTransport)
			}
			if selectionGap {
				reads := gapReads()
				t.Logf("missing selection reads=%d step=%s reason=%s", reads, diagnostic.Step, diagnostic.Reason)
				if tc.adoptedGap() || tc.lockGap() {
					want := "recovered"
					if blocked || tc.caretGap() {
						want = "still_missing"
					}
					if tc.adoptedGap() && diagnostic.PasteOnlyReason != "range_adopted" || diagnostic.RetryReadResult != want || diagnostic.SameLeaf != "yes" || diagnostic.RangeSource != "leaf" {
						t.Fatalf("wrong selection retry receipt: %+v", diagnostic)
					}
				}
				step, reason := "before_post", "range_changed"
				if tc.adoptedGap() {
					step, reason = "before_borrow", "missing_selection"
				} else if tc.lockGap() {
					step, reason = "capture_check", "missing_selection"
				}
				wantReads := int32(2)
				if tc.name == "rebuild_gap_caret_persistent" {
					wantReads, step, reason = 2, "before_post", "missing_selection"
				} else if tc.rebuildGap() && !blocked {
					wantReads = 1 // The scheduled pre-post check must observe the restored caret.
				} else if tc.rebuildGap() {
					wantReads, step, reason = 1, "before_borrow", "missing_selection"
					if diagnostic.GapSkip != "identity" || diagnostic.RetryReadResult != "skipped" {
						t.Fatalf("unexpected replacement retry: %+v", diagnostic)
					}
				}
				if reads != wantReads || diagnostic.FinalTransport != "pid_paste" || blocked && (diagnostic.Step != step || diagnostic.Reason != reason) ||
					!blocked && diagnostic.Step != "readback" {
					t.Fatalf("unexpected selection gate: %+v", diagnostic)
				}
			}
			if fault != nil {
				if !fault() || diagnostic.FirstAXCode != -25202 || diagnostic.FocusRefetches != 1 ||
					diagnostic.RefetchAdopted == blocked || diagnostic.Sent == blocked || blocked && diagnostic.Step != "capability" {
					t.Fatalf("unexpected capture retry: %+v", diagnostic)
				}
			}
			if tc.name == "deep_ax_rich" && (depth <= 32 || diagnostic.AXDepth <= 32 || !diagnostic.Sent) {
				t.Fatalf("deep editable path was not observed by final delivery: AXDepth=%d stats=%d/%d/%d/%d/%d", depth, batch, single, pidCalls, timeouts, hits)
			}
			if diagnostic.FinalTransport == "pid_paste" && !blocked && !preempt && !selectionGap && !tc.keep && fault == nil && tc.end != "composite" {
				wantSingle := 0
				if tc.sameSlot() {
					wantSingle = 1
				} // AXRole on the invalidated original editor.
				if single != wantSingle {
					t.Fatalf("pid_paste %s used unbatched AX singleAttribute reads: depth=%d batch=%d single=%d", tc.name, depth, batch, single)
				}
				maxBatch := 4*max(depth, 1) + 14
				if batch > maxBatch {
					t.Fatalf("pid_paste %s exceeded batched AX IPC ceiling: depth=%d batch=%d max=%d", tc.name, depth, batch, maxBatch)
				}
			}
			t.Logf("receipt=%s clipboard_disposition=%s original_record=%s mutations=%d", receipt, disposition, history.id, countMutations)
			t.Logf("press=%d session=%d %s->%s samples=%d keys=%s pastes=%s exact=true history=%d source_unchanged=true final_reply_to_idle=%v", n+1, active.Token.ID(), tc.start, tc.end, samples, keys, pastes, historySize, elapsed)
			if strings.HasPrefix(tc.name, "pipeline_model") {
				wantCalls := int32(1)
				if tc.name == "pipeline_model_off" {
					wantCalls = 0
				}
				if corrections.Load() != wantCalls {
					t.Fatalf("model requests=%d want=%d", corrections.Load(), wantCalls)
				}
				t.Logf("post-stop model requests=%d", wantCalls)
			}
			// Assert the original rejection before touching the recovery command.
			// The adjacent field negative control is never explicitly authorized.
			if tc.unnamedSlot() || tc.name == "rebuild_gap_off" || tc.name == "adopt_gap_persistent" {
				requireFocus(t, "snapshot", tc.end)
				clicked := false
				mygo.RunOnMain(func() {
					for _, item := range s.trayRetrievalItems(s.trayRetrieval()) {
						if item.Label == "插入到当前光标" {
							clicked = true
							item.Click(item, nil)
							item.Click(item, nil) // a delayed duplicate callback must be inert
							break
						}
					}
				})
				if !clicked {
					t.Fatal("blocked final has no explicit insertion command")
				}
				got := requireFocus(t, "snapshot", tc.end)
				checkMatrixFields(t, before, got, tc.end, text, false)
				if got.Other != "untouched" || got.Web["enterCount"] != "0" || currentSource(t) != initial || attempts != priorAttempts+1 || count.Load() != int32(n+1) || mutations.Load()-priorMutations != expectedMutations {
					t.Fatal("manual insertion affected another field, input source, ASR or history")
				}
				if got.Web["pasteShortcuts"] == "1" || tc.replacedAfterBorrow() {
					board.Check(t, "restored")
				} else {
					board.Check(t, "unchanged")
				}
				checkMatrixHistory(t, s, historySize, text, history, want)
				t.Logf("manual insertion exact=true duplicate callback ignored=true %s", matrixEvents(got))
			}
			completed++
		}) {
			return
		}
	}
	if completed != len(cases) || completed == 0 {
		t.Fatalf("incomplete matrix route: verified=%d planned=%d", completed, len(cases))
	}
	t.Logf("matrix route=%s verified=%d planned=%d", toolID, completed, len(cases))
}

func feedMatrixPCM(t *testing.T, sources <-chan *appleRouteTestPCMSource, firstLocal bool, label string) (*appleRouteTestPCMSource, []int16) {
	t.Helper()
	var src *appleRouteTestPCMSource
	select {
	case src = <-sources:
	case <-time.After(3 * time.Second):
		t.Fatal("no source")
	}
	waitHostSignal(t, src.reading)
	// Feed 20 ms blocks on the microphone clock. Include the synthetic
	// source's final short read in the WAV check below.
	seconds := 1
	if firstLocal && os.Getenv("MIMAC_TEXT_MATRIX_SHORT") != "1" {
		seconds = 9
	}
	pcm := slices.Repeat([]int16{47, -19}, 8000*seconds)[:16000*seconds-3]
	next := time.Now()
	progressDir := os.Getenv("MIMAC_TEXT_MATRIX_DIR")
	total := (len(pcm) + 15999) / 16000
	report := func(status string) {
		if os.Getenv("MIMAC_TEXT_MATRIX_FIXTURE") != "cocoa" || progressDir == "" {
			return
		}
		path := filepath.Join(progressDir, "replay.progress")
		testutil.NoError(t, os.WriteFile(path+".tmp", []byte(label+" · "+status), 0600))
		testutil.NoError(t, os.Rename(path+".tmp", path))
	}
	report("准备回放")
	var fed int
	for block := range slices.Chunk(pcm, 320) {
		next = next.Add(20 * time.Millisecond)
		time.Sleep(time.Until(next))
		src.samples <- block
		waitHostSignal(t, src.reading)
		fed += len(block)
		// Report only source handoffs. Recognition and insertion have separate receipts.
		if fed == len(pcm) {
			report("核对结果")
		} else if fed%16000 == 0 {
			report(fmt.Sprintf("回放 %d/%d 秒", fed/16000, total))
		}
	}
	return src, pcm
}

func checkMatrixWAV(t *testing.T, requests <-chan []byte, pcm []int16) int {
	t.Helper()
	var wav []byte
	select {
	case wav = <-requests:
	case <-time.After(4 * time.Second):
		t.Fatal("no recorded recognition request")
	}
	want := append(pcm, 7, -7, 9)
	if len(wav) != 44+2*len(want) || string(wav[:4]) != "RIFF" || binary.LittleEndian.Uint32(wav[24:]) != 16000 {
		t.Fatalf("unexpected WAV length or rate: %d", len(wav))
	}
	for i, v := range want {
		if int16(binary.LittleEndian.Uint16(wav[44+i*2:])) != v {
			t.Fatalf("sample %d changed", i)
		}
	}
	return len(want)
}

// directMatrixServer replaces the external recognizer at its network boundary.
func directMatrixServer(t *testing.T) (requests chan []byte, finals chan string, count *atomic.Int32, url string) {
	t.Helper()
	// The recognizer sees a real multipart WAV. Withhold the synthetic reply
	// until the browser independently confirms its current, unchanged editor.
	requests = make(chan []byte, 1)
	finals = make(chan string)
	count = new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/audio/transcriptions" || r.FormValue("model") != "fixture" {
			t.Error("unexpected recognition request")
			w.WriteHeader(400)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		defer f.Close()
		wav, err := io.ReadAll(f)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		select {
		case requests <- wav:
		case <-r.Context().Done():
			return
		}
		select {
		case text := <-finals:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"text": text})
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	installLocalHTTPFixture(t, server.URL)
	return requests, finals, count, server.URL
}

func checkMatrixHistory(t *testing.T, s *shell, size int, text string, press *historyPress, want dictationhistory.Outcome) {
	t.Helper()
	type listing struct {
		records []dictationhistory.Record
		err     error
	}
	rows := make(chan listing, 1)
	mygo.RunOnMain(func() {
		if !s.queueHistory(func(store *dictationhistory.Store, err error) {
			if err != nil {
				rows <- listing{err: err}
				return
			}
			records, err := store.List()
			rows <- listing{records, err}
		}) {
			rows <- listing{err: fmt.Errorf("history barrier not queued")}
		}
	})
	result := <-rows
	records := result.records
	if result.err != nil || len(records) != size {
		t.Fatalf("history barrier: got %d rows, want %d: %v", len(records), size, result.err)
	}
	if !press.text && !press.audio {
		return
	}
	state, source := dictationhistory.TranscriptAvailable, dictationhistory.TranscriptSourceProvider
	if !press.text {
		text, state, source = "", dictationhistory.TranscriptUnavailable, ""
	}
	if records[0].ID != press.id || records[0].Transcript != text || records[0].ToolID != s.currentVoiceTool ||
		records[0].TranscriptState != state || records[0].TranscriptSource != source || records[0].HasAudio() != press.audio {
		t.Fatalf("press %d history mismatch (%d rows)", size, len(records))
	}
	if records[0].Outcome != want {
		t.Fatalf("press %d outcome %+v, want %+v", size, records[0].Outcome, want)
	}
}

// Run both edges through the product admission path while N is still
// draining. A deferred press must revoke N even when it never promotes.
func matrixPreempt(t *testing.T, s *shell, device bridge.Device, id uint64, prior *historyPress) *dictationDeliveryNotice {
	t.Helper()
	next, err := bridge.NewPressToken(device, s.voiceButtonID(), id)
	if err != nil {
		t.Fatal(err)
	}
	var down, up bridge.Snapshot
	var notice *dictationDeliveryNotice
	var duration time.Duration
	var revokedOnDown bool
	mygo.RunOnMain(func() {
		edge := func(kind devices.EdgeKind) bridge.Snapshot {
			s.handleDeviceEvent(devices.InputEvent{State: devices.InputStateConnected, Device: device, Edges: []devices.Edge{{Kind: kind, Press: next}}})
			return s.coordinator.core.Snapshot()
		}
		start := time.Now()
		down = edge(devices.EdgeDown)
		revokedOnDown = prior.revoked.Load()
		up = edge(devices.EdgeUp)
		duration = time.Since(start)
		// No session token is minted for a quick deferred tap. Plant a
		// distinguishable newer notice so even clearing the prompt is detectable.
		s.showDictationDeliveryNotice(bridge.SessionToken{}, "newer prompt")
		notice = s.dictationDeliveryNotice
		s.uninsertedDictation = "newer menu"
	})
	if !revokedOnDown || !down.HasDeferredVoice || down.DeferredVoice != next || down.Session.Token != prior.token || down.Session.Phase != bridge.PhaseDraining ||
		up.HasDeferredVoice || len(up.PressedButtons) != 0 || up.Session.Token != prior.token || !prior.revoked.Load() {
		t.Fatalf("invalid preemption down=%+v up=%+v", down, up)
	}
	t.Logf("deferred=true quick_release=%v revoked=true", duration)
	return notice
}

// Observe both host Update calls and compositor reads of the native dot HUD.
type matrixDots struct {
	*voiceDotView
	library                            string
	capture, drain, draws, live, opens int
}

func (m *matrixDots) observe(f voiceOverlayFrame) voiceOverlayFrame {
	if f.ShowLiveText {
		m.live++
	}
	switch f.Phase {
	case bridge.PhaseCapturing:
		m.capture++
	case bridge.PhaseDraining:
		m.drain++
	}
	return f
}

func (m *matrixDots) Update(f voiceOverlayFrame) error { return m.voiceDotView.Update(m.observe(f)) }

func (m *matrixDots) open(read func() voiceOverlayFrame, _ func(error)) (voiceOverlayView, error) {
	v, err := openVoiceDotView(func() voiceOverlayFrame { m.draws++; return m.observe(read()) }, m.library)
	if err != nil {
		return nil, err
	}
	m.voiceDotView = v.(*voiceDotView)
	open := m.newCaption
	m.newCaption = func() (voiceCaptionView, error) { m.opens++; return open() }
	return m, nil
}

func (m *matrixDots) checkExit(t *testing.T, s *shell) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var done bool
		mygo.RunOnMain(func() {
			done = m.voiceDotView == nil || !m.visible
			if !done {
				return
			}
			if m.voiceDotView == nil || m.draws == 0 || m.capture == 0 || m.drain == 0 || m.live != 0 || m.opens != 0 || m.caption != nil || s.voiceOverlay.err != nil ||
				s.voiceOverlay.mode != voicePresentationDotBar || !s.preferencesState.value.ShowLiveText || s.voiceOverlay.interim.PartialsEnabled() {
				t.Errorf("dot HUD mismatch: %v", s.voiceOverlay.err)
			}
			s.voiceOverlay.open = nil
			if err := s.releaseVoiceOverlayView(); err != nil {
				t.Error(err)
			}
		})
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dot panel did not exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("capture=%d drain=%d draws=%d ShowLiveText=%d caption_opens=%d exited=true", m.capture, m.drain, m.draws, m.live, m.opens)
}
