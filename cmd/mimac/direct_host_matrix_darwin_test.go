//go:build darwin && mimac_direct_matrix

// Opt in via script/verify_browser_text_output.py --direct-workflow.
// The only editor is the disposable, PID-checked browser fixture.
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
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
		t.Skip("requires browser fixture")
	}
	local := []matrixCase{
		{"opaque", "opaque", "opaque", "", false, nil},
		{"input", "input", "input", "", false, nil},
		{"textarea", "input", "textarea", "", false, nil},
		{"readonly", "opaque", "readonly", "", false, nil},
		{"password", "input", "password", "", false, textoutput.ErrSecureInput},
		{"offline_dot", "opaque", "opaque", "", false, nil},
		{"keep", "opaque", "opaque", "", true, nil},
		{"new_copy", "opaque", "opaque", "", true, nil},
		{"secure_keep", "password", "password", "", true, textoutput.ErrSecureInput},
		{"dom_rewrap", "opaque", "opaque", "rewrap", false, nil},
		{"focus_drift", "input", "textarea", "same_range", false, textoutput.ErrFocusedElementChanged},
		{"selection_drift", "input", "input", "move_caret", false, textoutput.ErrSelectionChanged},
	}

	if !t.Run("local", func(t *testing.T) { runMatrixRoute(t, localASRToolID, local) }) {
		return
	}
	// Of these two routes, only batch recognition admits a new press during drain. Verify it
	// with the real batch sink pointed at the same loopback HTTP protocol.
	t.Run("batch", func(t *testing.T) {
		runMatrixRoute(t, openAISpeechToolID, []matrixCase{{"preempt", "opaque", "textarea", "same_range", true, nil}})
	})
}

type matrixCase struct {
	name, start, end string
	action           string // after the final focus is bound
	keep             bool
	reject           error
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
	s.preferencesState.value = defaultHostPreferences()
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
	s.currentVoiceTool = toolID
	tool := s.selectedVoiceTool()
	tool.active = true
	if toolID == localASRToolID {
		tool.snapshot = tool.discover(t.Context(), voicetools.Locator{})
	} else {
		tool.snapshot = voicetools.Snapshot{State: voicetools.Ready}
	}
	if !s.directTextVoiceSelected() {
		t.Fatalf("fixture unavailable: %v", tool.snapshot.State)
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
		if err := s.audioSession.close(ctx); err != nil {
			t.Error(err)
		}
		mygo.RunOnMain(func() {
			if err := s.plugins.Close(); err != nil {
				t.Error(err)
			}
		})
	})
	attempts := 0
	var delivered bridge.SessionToken

	var deliveryErr error
	var mutations atomic.Int32
	mygo.RunOnMain(func() {
		s.coordinator.voiceAdmitted = s.revokeVoiceDesktop
		s.coordinator.preflightAction = s.preflightToolAction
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
	for n, tc := range cases {
		if !t.Run(tc.name, func(t *testing.T) {
			for deadline := time.Now().Add(3 * time.Second); !s.liveAudio.connection.Ready(); time.Sleep(time.Millisecond) {
				if err := s.liveAudio.connection.Err(); err != nil || time.Now().After(deadline) {
					t.Fatalf("route not ready: %v", err)
				}
			}
			// Chrome can keep secure input enabled when moving directly
			// from a password field to a non-text group.
			if n > 0 && cases[n-1].end == "password" {
				requireFocus(t, "reset", "input")
			}
			var dots matrixDots
			if tc.name == "offline_dot" {
				dots.library = dotfixture.Library(t, ".")
			}
			before := requireFocus(t, "reset", tc.start)
			initial := currentSource(t)
			text := fmt.Sprintf("同句验证 %d MiMac 中文🙂", n+1)
			if tc.name == "preempt" {
				text = "上一句排队 MiMac 中文🙂"
			}
			var board *textoutput.MatrixClipboard
			if tc.keep || tc.action != "" || tc.name == "offline_dot" {
				board = textoutput.SeedMatrixClipboard(t, text)
			}
			mygo.RunOnMain(func() {
				s.preferencesState.value.CopyDictationToClipboard = tc.keep
				s.preferencesState.value.ShowLiveText = tc.name == "offline_dot"
				if tc.name == "offline_dot" {
					s.voiceOverlay.open = dots.open
				}
				s.syncVoiceOverlay()
			})
			priorAttempts := attempts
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
			if history == nil || history.token != active.Token || history.id == "" || history.clipboardGuard == nil {
				t.Fatal("missing press identity or clipboard guard")
			}
			src, pcm := feedMatrixPCM(t, sources, n == 0 && toolID == localASRToolID)
			if count.Load() != int32(n) || currentSource(t) != initial {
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
			action := "snapshot"
			bound := tc.end
			if tc.action != "" {
				bound = tc.start
			}
			if tc.start != bound {
				action = "same_range"
				if tc.end == "password" {
					action = "focus"
				}
			}
			ready := requireFocus(t, action, bound)
			sourceSame := currentSource(t) == initial
			fieldSame := ready.Web[bound] == before.Web[bound]
			if ready.Web["keyCount"] != "0" || ready.Web["pasteCount"] != "0" || !fieldSame || !sourceSame {
				t.Fatalf("editor changed before final press=%d field_unchanged=%v source_same=%v %s", n+1, fieldSame, sourceSame, matrixEvents(ready))
			}
			hold.Store(tc.action != "")
			start := time.Now()
			select {
			case finals <- text:
			case <-time.After(time.Second):
				t.Fatal("request abandoned before final")
			}
			var notice *dictationDeliveryNotice
			if tc.action != "" {
				var resume func()
				select {
				case resume = <-queued:
				case <-time.After(3 * time.Second):
					t.Fatal("no queued final")
				}
				changed := requireFocus(t, tc.action, tc.end)
				if changed.Web["keyCount"] != "0" || changed.Web["pasteCount"] != "0" ||
					tc.action == "rewrap" && (ready.Web["rewrapped"] != "false" || changed.Web["rewrapped"] != "true") ||
					tc.action == "move_caret" && (ready.Web["inputRange"] != "2-5" || changed.Web["inputRange"] != "0-0") {
					t.Fatal("invalid pre-send DOM transition")
				}
				t.Logf("bound=%s action=%s focused=%s final_to_change=%v", bound, tc.action, tc.end, time.Since(start))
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
			t.Logf("press=%d %s", n+1, matrixEvents(after))
			written := tc.end
			if blocked || preempt || tc.end == "readonly" {
				written = ""
			}
			checkMatrixFields(t, before, after, written, text)
			keys, pastes := after.Web["keyCount"], after.Web["pasteCount"]
			if preempt {
				if attempts != priorAttempts || keys != "0" || pastes != "0" || s.dictationDeliveryNotice != notice || notice.message != "newer prompt" || s.uninsertedDictation != "newer menu" || after.Web["inputs"] != "0" {
					t.Fatal("superseded press changed the desktop")
				}
			} else if delivered != active.Token || attempts != priorAttempts+1 || textoutput.DictationDeliveryStatus(deliveryErr) == textoutput.DeliveryClipboardRestoreFailed {
				t.Fatal("missing or repeated delivery")
			}
			if after.Other != "untouched" || after.Web["enterCount"] != "0" ||
				count.Load() != int32(n+1) || currentSource(t) != initial || input.currentCalls != 0 || len(input.selectCalls) != 0 ||
				src.closed.Load() != 1 {
				t.Fatalf("unexpected side effect on press %d", n+1)
			}
			if (keys != "0" && keys != "1") || (pastes != "0" && pastes != "1") {
				t.Fatalf("repeat delivery press=%d attempts=%d %s", n+1, attempts, matrixEvents(after))
			}
			if !preempt {
				tc.checkReceipt(t, after, start, deliveryErr)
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
				if tc.name == "keep" {
					want = "retained"
				}
				if blocked || preempt {
					want = "unchanged"
				}
				board.Check(t, want)
				if want != "unchanged" && disposition != want || want == "unchanged" && disposition != "none" && disposition != "blocked" {
					t.Fatalf("receipt mismatch: %s", disposition)
				}
			}
			if tc.name == "offline_dot" {
				dots.checkExit(t, s)
			}
			checkMatrixHistory(t, s, n+1, text, history.id)
			if mutations.Load() != int32(n+1) {
				t.Fatalf("history mutation count %d", mutations.Load())
			}
			receipt := string(textoutput.DictationDeliveryStatus(deliveryErr))
			if preempt {
				receipt = "superseded"
			}
			t.Logf("receipt=%s clipboard_disposition=%s original_record=%s mutations=1", receipt, disposition, history.id)
			t.Logf("press=%d session=%d %s->%s samples=%d keys=%s pastes=%s exact=true history=%d source_unchanged=true final_reply_to_idle=%v", n+1, active.Token.ID(), tc.start, tc.end, samples, keys, pastes, n+1, elapsed)
		}) {
			return
		}
	}
}

func feedMatrixPCM(t *testing.T, sources <-chan *appleRouteTestPCMSource, firstLocal bool) (*appleRouteTestPCMSource, []int16) {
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
	for block := range slices.Chunk(pcm, 320) {
		next = next.Add(20 * time.Millisecond)
		time.Sleep(time.Until(next))
		src.samples <- block
		waitHostSignal(t, src.reading)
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

func checkMatrixFields(t *testing.T, before, after fixtureResult, written, text string) {
	t.Helper()
	for _, field := range []string{"opaque", "input", "textarea", "readonly", "editable", "composite", "containerChild"} {
		value, exists := before.Web[field]
		if !exists {
			t.Fatalf("no baseline for field %s", field)
		}
		if field == written {
			value = "L|" + text + "|R"
		}
		if after.Web[field] != value {
			t.Fatalf("field=%s failed exact result, keys=%s pastes=%s", field, after.Web["keyCount"], after.Web["pasteCount"])
		}
	}
}

func (tc matrixCase) checkReceipt(t *testing.T, after fixtureResult, start time.Time, deliveryErr error) {
	t.Helper()
	keys, pastes := after.Web["keyCount"], after.Web["pasteCount"]
	status := textoutput.DictationDeliveryStatus(deliveryErr)
	diagnostic := textoutput.DeliveryDiagnostics(deliveryErr)
	switch {
	case tc.reject != nil:
		if !errors.Is(deliveryErr, tc.reject) {
			t.Fatalf("unexpected rejection: %v", deliveryErr)
		}
		if keys != "0" || pastes != "0" || after.Web["inputs"] != "0" || status != textoutput.DeliveryBlockedBeforeSend ||
			diagnostic.Sent || errors.Is(deliveryErr, context.DeadlineExceeded) {
			t.Fatalf("not safely blocked: %v %+v", deliveryErr, diagnostic)
		}
	case tc.end == "opaque":
		if pastes != "1" || keys != "1" {
			t.Fatal("expected one paste")
		}
		stamp, err := strconv.ParseInt(after.Web["pasteAtMs"], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("final_reply_to_DOM_paste_ms=%d", stamp-start.UnixMilli())
		if status != textoutput.DeliverySentUnverified || !diagnostic.Sent || diagnostic.FinalTransport != "pid_paste" || diagnostic.HasRejection {
			t.Fatalf("invalid paste receipt: %s %+v", status, diagnostic)
		}
	case tc.end == "readonly":
		// A renderer can omit the AX read-only denial. A single
		// unverified event must leave both the DOM and recovery intact.
		if status != textoutput.DeliverySentUnverified && (status != textoutput.DeliveryBlockedBeforeSend || keys != "0" || pastes != "0") {
			t.Fatalf("invalid read-only receipt: %s", status)
		}
	}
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

func checkMatrixHistory(t *testing.T, s *shell, size int, text, id string) {
	t.Helper()
	rows := make(chan []dictationhistory.Record, 1)
	mygo.RunOnMain(func() {
		if !s.queueHistory(func(store *dictationhistory.Store, err error) {
			if err != nil {
				rows <- nil
				return
			}
			records, _ := store.List()
			rows <- records
		}) {
			rows <- nil
		}
	})
	records := <-rows
	if len(records) != size || records[0].ID != id || records[0].Transcript != text || records[0].ToolID != s.currentVoiceTool ||
		records[0].TranscriptSource != dictationhistory.TranscriptSourceProvider || !records[0].HasAudio() {
		t.Fatalf("press %d history mismatch (%d rows)", size, len(records))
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
