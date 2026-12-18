//go:build darwin && mimac_direct_matrix

// Opt in via script/verify_browser_text_output.py --direct-workflow.
// The only editor is the disposable, PID-checked browser fixture.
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
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/inputsource"
	"mimac.local/mimac/internal/platform/runningapp"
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
	pid, command := nativeFixtureCommands(t)
	requireFocus := func(action, field string) fixtureResult {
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
	currentSource := func() string {
		t.Helper()
		var id string
		var err error
		mygo.RunOnMain(func() { id, err = inputsource.CurrentID() })
		if err != nil || id == "" {
			t.Fatalf("cannot observe input source: %v", err)
		}
		return id
	}

	requests, finals, count := directMatrixServer(t)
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
	s.audioPost = nil
	s.remoteState.postMain = mygo.RunOnMain
	s.liveAudio.backend = ""
	s.tools = builtInVoiceTools()
	s.currentVoiceTool = localASRToolID
	tool := s.selectedVoiceTool()
	tool.active = true
	tool.snapshot = tool.discover(t.Context(), voicetools.Locator{})
	if !s.directTextVoiceSelected() {
		t.Fatalf("fixture unavailable: %v", tool.snapshot.State)
	}
	sources := make(chan *appleRouteTestPCMSource, 1)
	tool.audioRouteFactory = func(ctx context.Context, cfg audioRouteConfig) (liveAudioRoute, error) {
		return newLocalASRRoute(ctx, cfg, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
			src := &appleRouteTestPCMSource{hostPCMSource: newHostPCMSource()}
			select {
			case sources <- src:
				return src, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}, func() error { return nil }, beginDirectTranscript, mygo.Power.KeepRunning)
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
	var status textoutput.DeliveryStatus
	mygo.RunOnMain(func() {
		s.coordinator.preflightAction = s.preflightToolAction
		s.syncVoiceBinding()
		s.refreshLiveAudio()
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
				status = textoutput.DictationDeliveryStatus(err)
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
	for n, tc := range []struct{ start, end string }{{"opaque", "opaque"}, {"input", "input"}, {"input", "textarea"}, {"opaque", "readonly"}, {"input", "password"}} {
		for deadline := time.Now().Add(3 * time.Second); !s.liveAudio.connection.Ready(); time.Sleep(time.Millisecond) {
			if err := s.liveAudio.connection.Err(); err != nil || time.Now().After(deadline) {
				t.Fatalf("route not ready: %v", err)
			}
		}
		before := requireFocus("reset", tc.start)
		initial := currentSource()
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
		if n == 0 && os.Getenv("MIMAC_TEXT_MATRIX_SHORT") != "1" {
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
		if count.Load() != int32(n) || currentSource() != initial {
			t.Fatal("request or input switch before release")
		}
		released := edge(devices.EdgeUp)
		if released.Token != active.Token || released.Phase != bridge.PhaseDraining {
			t.Fatal("release lost its original session")
		}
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
		action := "snapshot"
		if tc.start != tc.end {
			action = "same_range"
			if tc.end == "password" {
				action = "focus"
			}
		}
		ready := requireFocus(action, tc.end)
		sourceSame := currentSource() == initial
		fieldSame := ready.Web[tc.end] == before.Web[tc.end]
		if ready.Web["keyCount"] != "0" || ready.Web["pasteCount"] != "0" || !fieldSame || !sourceSame {
			t.Fatalf("editor changed before final press=%d field_unchanged=%v source_same=%v %s", n+1, fieldSame, sourceSame, matrixEvents(ready))
		}
		text := fmt.Sprintf("同句验证 %d MiMac 中文🙂", n+1)
		start := time.Now()
		select {
		case finals <- text:
		case <-time.After(time.Second):
			t.Fatal("request abandoned before final")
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
		after := requireFocus("snapshot", tc.end)
		t.Logf("press=%d %s", n+1, matrixEvents(after))
		for _, field := range []string{"opaque", "input", "textarea", "readonly", "editable", "composite", "containerChild"} {
			value, exists := before.Web[field]
			if !exists {
				t.Fatalf("no baseline for field %s", field)
			}
			if field == tc.end && field != "readonly" {
				value = "L|" + text + "|R"
			}
			if after.Web[field] != value {
				t.Fatalf("press %d field=%s failed exact result, keys=%s pastes=%s", n+1, field, after.Web["keyCount"], after.Web["pasteCount"])
			}
		}
		keys, pastes := after.Web["keyCount"], after.Web["pasteCount"]
		if delivered != active.Token || attempts != n+1 || after.Other != "untouched" || after.Web["enterCount"] != "0" ||
			count.Load() != int32(n+1) || currentSource() != initial || input.currentCalls != 0 || len(input.selectCalls) != 0 ||
			src.closed.Load() != 1 || status == textoutput.DeliveryClipboardRestoreFailed {
			t.Fatalf("unexpected side effect on press %d", n+1)
		}
		if (keys != "0" && keys != "1") || (pastes != "0" && pastes != "1") {
			t.Fatalf("repeat delivery press=%d attempts=%d %s", n+1, attempts, matrixEvents(after))
		}
		switch tc.end {
		case "opaque":
			if pastes != "1" || keys != "1" {
				t.Fatal("expected one paste")
			}
			stamp, err := strconv.ParseInt(after.Web["pasteAtMs"], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("final_reply_to_DOM_paste_ms=%d", stamp-start.UnixMilli())
		case "password":
			if keys != "0" || pastes != "0" || status != textoutput.DeliveryBlockedBeforeSend {
				t.Fatal("password was not blocked")
			}
		case "readonly":
			// A renderer can omit the AX read-only denial. A single
			// unverified event must leave both the DOM and recovery intact.
			if status != textoutput.DeliverySentUnverified && (status != textoutput.DeliveryBlockedBeforeSend || keys != "0" || pastes != "0") {
				t.Fatalf("invalid read-only receipt: %s", status)
			}
		}
		if tc.end == "readonly" || tc.end == "password" {
			var retained bool
			mygo.RunOnMain(func() { retained = s.uninsertedDictation == text })
			if !retained {
				t.Fatal("lost recoverable transcript")
			}
		}
		checkMatrixHistory(t, s, n+1, text)
		t.Logf("press=%d session=%d %s->%s samples=%d keys=%s pastes=%s exact=true history=%d source_unchanged=true final_reply_to_idle=%v", n+1, active.Token.ID(), tc.start, tc.end, len(want), keys, pastes, n+1, elapsed)
	}
}

// directMatrixServer replaces the external recognizer at its network boundary.
func directMatrixServer(t *testing.T) (requests chan []byte, finals chan string, count *atomic.Int32) {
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
	return requests, finals, count
}

func checkMatrixHistory(t *testing.T, s *shell, size int, text string) {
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
	if len(records) != size || records[0].Transcript != text || records[0].ToolID != localASRToolID ||
		records[0].TranscriptSource != dictationhistory.TranscriptSourceProvider || !records[0].HasAudio() {
		t.Fatalf("press %d history mismatch (%d rows)", size, len(records))
	}
}
