// [INPUT] Synthetic microphone callbacks and loopback speech endpoints.
// [OUTPUT] Source ownership, edge receipts, redaction and final delivery regressions.
// [POS] Direct session integration tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestSystemMicOfflineWorkerSurvivesRemoteClose(t *testing.T) {
	ctx := t.Context()
	cfg := audioRouteConfig{Generation: 1, AppPath: t.TempDir()}
	remote, err := newLocalASRRoute(ctx, cfg, func(context.Context, atvv.StreamKey) (audiosession.Source, error) { panic("unexpected ATVV") }, func() error { return nil }, func() (transcriptTarget, error) { return &transcriptTargetTestStub{}, nil }, nil)
	testutil.NoError(t, err)
	worker := remote.runtime
	defer hostOffline.retire(worker)
	testutil.NoError(t, remote.Close(ctx))
	lease, err := hostOffline.acquire(ctx, offlineLive)
	testutil.NoError(t, err)
	defer lease.release()
	if lease.runtime != worker {
		t.Fatal("remote disconnect retired the configured recognizer")
	}
}

type micFixture struct {
	*shell
	tasks    chan func()
	press    bridge.PressToken
	editor   *transcriptTargetTestStub
	route    *systemMicRoute
	prepared chan struct{}
	capture  *sysmic.Capture
	feed     func([]int16)
}

func newMicFixture(t *testing.T, tool *voiceTool) *micFixture {
	t.Helper()
	f := &micFixture{shell: &shell{}, tasks: make(chan func(), 16), editor: &transcriptTargetTestStub{}, prepared: make(chan struct{})}
	f.audioPost = func(fn func()) { f.tasks <- fn }
	testutil.NoError(t, f.setupPluginsWith(func(func(xiaomi.MonitorEvent)) (hidMonitor, error) { panic("unexpected HID") }))
	f.remoteState.postMain = f.audioPost
	prefs := defaultHostPreferences()
	prefs.ShowLiveText = true
	prefs.KeepDictationText, prefs.KeepDictationAudio, prefs.CopyDictationToClipboard = true, false, false
	f.preferencesState.value = prefs
	f.historyJobs = newHistoryJobQueue()
	f.currentVoiceTool = tool.id
	tool.active, tool.directText, tool.sequence, tool.snapshot.State = true, true, 7, voicetools.Ready
	f.tools = []*voiceTool{tool}
	f.syncVoiceOverlay()
	device, err := bridge.NewDevice("synthetic-input", 11)
	testutil.NoError(t, err)
	f.press = voiceAudioTestPress(t, device, 1)
	f.route = &systemMicRoute{device: device, source: "pinned", identity: recognitionFor(tool, 9),
		prepare: func(ctx context.Context, uid string, fence *sysmic.Fence) (*sysmic.Capture, error) {
			if uid != microphoneUID(f.route.source) {
				t.Error("microphone UID changed")
			}
			f.capture, f.feed = sysmic.NewReplay(fence)
			close(f.prepared)
			return f.capture, nil
		}}
	t.Cleanup(func() {
		if h := f.audioSession; h != nil {
			h.cancel()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			testutil.NoError(t, h.close(ctx))
		}
		testutil.NoError(t, f.plugins.Close())
	})
	return f
}

func (f *micFixture) target() (transcriptTarget, error) { return f.editor, nil }
func (f *micFixture) install(t *testing.T, r *directRecognitionRoute) {
	f.route.destination = r
	f.route.deliver = f.finalTranscriptDelivery(r.deliverFinalTranscript)
	testutil.NoError(t, f.installSystemMic(f.route))
	f.coordinator.voiceButton = "voice"
	testutil.NoError(t, f.coordinator.step(bridge.DeviceConnected(f.press.Device())))
}

func (f *micFixture) edge(t *testing.T, k devices.EdgeKind) {
	acceptVoiceAudioEdge(t, f.coordinator, f.press.Device(), f.press, k)
}

func waitMic(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !fn() {
		if time.Now().After(deadline) {
			t.Fatal("microphone checkpoint timed out")
		}
		runtime.Gosched()
	}
}

func (f *micFixture) begin(t *testing.T) bridge.SessionToken {
	if f.press.Device().ID() == keyboard.ProfileID {
		f.keyboardEdge(t, keyboard.Down, 0)
		f.keyboardEdge(t, keyboard.Confirm, 100)
	} else {
		f.edge(t, devices.EdgeDown)
	}
	waitHostSignal(t, f.prepared)
	waitMic(t, func() bool { return !f.capture.Stats().Started.IsZero() })
	session := f.coordinator.core.Snapshot().Session
	plan, ok := f.audioSession.planFor(session.Token)
	if !ok || plan.micSource != f.route.source || plan.identity != f.route.identity || session.Phase != bridge.PhasePreparing {
		t.Fatal("admission painted capture or changed plan")
	}
	return session.Token
}

func markedPCM(n int) []int16 {
	p := make([]int16, n)
	for i := range p {
		p[i] = int16(i*71 + 1)
	}
	return p
}

func (f *micFixture) settle(t *testing.T, final string) {
	t.Helper()
	runHostTask(t, f.tasks)
	if f.coordinator.core.Snapshot().HasSession || !slices.Equal(f.editor.inserted(), []string{final}) {
		t.Fatalf("delivery failed: %s, %v", f.report.AudioError, f.editor.inserted())
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	runHistoryJobForTest(t, f.historyJobs, store)
	rows, err := store.List()
	testutil.NoError(t, err)
	if len(rows) != 1 || rows[0].Transcript != final {
		t.Fatal("history did not settle once")
	}
	waitMic(t, func() bool { return f.capture.Stats().Closed })
}

func TestSystemMicLocalDirect(t *testing.T) { runLocalMic(t, false, false) }
func TestKeyboardLocalDirect(t *testing.T)  { runLocalMic(t, true, false) }
func TestKeyboardDualOnline(t *testing.T) {
	t.Run("local", func(t *testing.T) { runLocalMic(t, true, true) })
	t.Run("stream", func(t *testing.T) { runStreamingMic(t, "online", true) })
}
func runLocalMic(t *testing.T, fromKeyboard, online bool) {
	want := markedPCM(16003)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		body, err := io.ReadAll(file)
		if err != nil || len(body) != len(want)*2+44 || !slices.Equal(decodeSamples(body[44:]), want) {
			t.Error("marked WAV changed")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"text":"local final"}`)
	}))
	defer server.Close()
	installLocalHTTPFixture(t, server.URL)
	tool := &voiceTool{id: localASRToolID}
	tool.snapshot = discoverLocalSelection(t.Context(), &tool.recognitionConfig)
	tool.snapshot.ModelID = "qwen3-asr-0.6b"
	f := newMicFixture(t, tool)
	cfg := audioRouteConfig{recognitionConfig: tool.recognitionConfig, Generation: 12, AppPath: tool.snapshot.AppPath}
	r, worker, err := localRecognition(cfg, f.target, nil, func() {})
	testutil.NoError(t, err)
	t.Cleanup(func() {
		if f.audioSession != nil {
			f.audioSession.cancel()
			testutil.NoError(t, f.audioSession.close(context.Background()))
		}
		hostOffline.retire(worker)
	})
	if fromKeyboard {
		f.bindKeyboard(t)
		if online {
			f.route.source, f.keyboardInput.source, f.keyboardInput.uid = "auto", "auto", ""
		}
	}
	f.install(t, r)
	if fromKeyboard {
		f.audioSession.tracePath = filepath.Join(t.TempDir(), "audio-session.log")
	}
	remote, err := newLocalASRRoute(t.Context(), cfg, func(context.Context, atvv.StreamKey) (audiosession.Source, error) {
		return &appleRouteTestPCMSource{hostPCMSource: newHostPCMSource()}, nil
	}, func() error { return nil }, f.target, nil)
	testutil.NoError(t, err)
	if remote.runtime != worker {
		t.Fatal("duplicate worker")
	}
	var discarded atomic.Int32
	remote.discardUnclaimed = func() { discarded.Add(1) }
	conn := newLiveAudioConnection(func(context.Context) (liveAudioRoute, error) { return remote, nil })
	waitHostSignal(t, conn.Done())
	waitXiaomiRoute(t, conn.Ready)
	device, err := bridge.NewDevice("synthetic-remote", 12)
	testutil.NoError(t, err)
	f.liveAudio.connection, f.liveAudio.owner, f.liveAudio.generation = conn, device, 12
	f.audioSession.connection, f.audioSession.owner = conn, device
	f.remoteState.deviceID = device.ID()
	testutil.NoError(t, f.coordinator.step(bridge.DeviceConnected(device)))
	token := f.begin(t)
	f.feed(want[:1001])
	runHostTask(t, f.tasks)
	waitMic(t, func() bool {
		hostOffline.mu.Lock()
		defer hostOffline.mu.Unlock()
		return hostOffline.active != nil && hostOffline.active.kind == offlineLive
	})
	if _, err := hostOffline.acquire(t.Context(), offlineLive); !errors.Is(err, errOfflineBusy) {
		t.Fatal("second live lease")
	}
	other := voiceAudioTestPress(t, device, 1)
	acceptVoiceAudioEdge(t, f.coordinator, device, other, devices.EdgeDown)
	acceptVoiceAudioEdge(t, f.coordinator, device, other, devices.EdgeUp)
	if !online {
		testutil.NoError(t, f.coordinator.step(bridge.DeviceDisconnected(device)))
		f.beginRemoteDisconnectCleanup(12)
		runHostTask(t, f.tasks)
		if discarded.Load() != 1 || f.liveAudio.connection != nil || f.coordinator.core.Snapshot().Session.Token != token || requests.Load() != 0 {
			t.Fatalf("remote isolation failed: discard=%d cleanup=%v", discarded.Load(), f.remoteState.err)
		}
	} else {
		defer conn.Close(context.Background())
	}
	f.feed(want[1001:])
	if fromKeyboard {
		f.keyboardEdge(t, keyboard.Up, 299)
		if state := f.coordinator.core.Snapshot(); len(state.PressedButtons) != 0 || state.Session.Token != token || state.Session.Phase != bridge.PhaseCapturing {
			t.Fatal("lock lost session")
		}
		f.keyboardEdge(t, keyboard.Typing, 310)
		f.keyboardEdge(t, keyboard.Down, 340)
		f.keyboardEdge(t, keyboard.Up, 355)
	} else {
		f.edge(t, devices.EdgeUp)
	}
	f.feed([]int16{12345})
	f.settle(t, "local final")
	if fromKeyboard {
		data, err := os.ReadFile(f.audioSession.tracePath)
		testutil.NoError(t, err)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		policy := "fixed"
		if online {
			policy = "auto"
		}
		want := []string{
			" generation=11 press=1 session=1 event=press stage= result=ok input_device=keyboard end_policy=audio_only",
			" generation=11 press=0 session=1 event=prepared stage= result=ok input_device=keyboard mic_policy=" + policy + " mic_transport=unknown",
			" generation=11 press=1 session=1 event=release stage= result=ok input_device=keyboard end_policy=audio_only",
		}
		if len(lines) != len(want) {
			t.Fatalf("unexpected edges %q", lines)
		}
		for i, line := range lines {
			if !strings.HasSuffix(line, want[i]) {
				t.Errorf("receipt %q want suffix %q", line, want[i])
			}
		}
	}
	if requests.Load() != 1 {
		t.Fatal("duplicate local request")
	}
}

func decodeSamples(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[i*2:]))
	}
	return out
}

func TestSystemMicSeed(t *testing.T) {
	for _, mode := range []string{"late_ack", "overflow", "cancel", "up_before_start", "cancel_before_start"} {
		t.Run(mode, func(t *testing.T) { runMicSeed(t, mode) })
	}
}

func TestKeyboardStreamingDirect(t *testing.T) {
	for _, mode := range []string{"late_ack", "cancel"} {
		t.Run(mode, func(t *testing.T) { runStreamingMic(t, mode, true) })
	}
}
func runMicSeed(t *testing.T, mode string) { runStreamingMic(t, mode, false) }
func runStreamingMic(t *testing.T, mode string, fromKeyboard bool) {
	var upgrades atomic.Int32
	init, ack, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	received := make(chan []int16, 1)
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(closed)
		upgrades.Add(1)
		ws.SetDeadline(time.Now().Add(6 * time.Second))
		var data []byte
		if err := websocket.Message.Receive(ws, &data); err != nil || len(data) < 12 || data[1] != 0x11 {
			t.Error("missing init")
			return
		}
		close(init)
		select {
		case <-ack:
		case <-t.Context().Done():
			return
		}
		reply := func(flag byte, seq uint32, body string) error {
			frame := binary.BigEndian.AppendUint32([]byte{0x11, flag, 0x10, 0}, seq)
			frame = binary.BigEndian.AppendUint32(frame, uint32(len(body)))
			return websocket.Message.Send(ws, append(frame, body...))
		}
		if err := reply(0x91, 1, "{}"); err != nil {
			return
		}
		var all []int16
		for {
			if err := websocket.Message.Receive(ws, &data); err != nil {
				return
			}
			if len(data) < 12 {
				t.Error("short packet")
				return
			}
			z, err := gzip.NewReader(bytes.NewReader(data[12:]))
			if err != nil {
				t.Error(err)
				return
			}
			b, err := io.ReadAll(z)
			z.Close()
			if err != nil {
				t.Error(err)
				return
			}
			all = append(all, decodeSamples(b)...)
			seq := binary.BigEndian.Uint32(data[4:])
			if data[1] == 0x23 {
				received <- all
				reply(0x93, seq, `{"result":{"text":"cloud final"}}`)
				return
			}
			if data[1] != 0x21 || len(b) != 6400 {
				t.Error("incorrect frame")
			}
			if seq == 2 {
				reply(0x91, seq, `{"result":{"text":"draft"}}`)
			}
		}
	}))
	defer server.Close()
	sel := cloudSpeechSelection{provider: seedProvider, seed: volcasr.Config{Endpoint: "ws" + strings.TrimPrefix(server.URL, "http"), ResourceID: "volc.seedasr.sauc.concurrent", AuthMode: volcasr.AuthAPIKey}}
	tool := &voiceTool{id: openAISpeechToolID, recognitionConfig: recognitionConfig{cloud: sel}}
	tool.setCloudSpeechProvider(seedProvider)
	f := newMicFixture(t, tool)
	keys := speechTestSecrets{}
	testutil.NoError(t, writeVolcASRCredentials(keys, sel.seed, volcasr.Credentials{APIKey: "test-only"}))
	drafts := make(chan struct{}, 1)
	r, err := seedRecognition(func(ctx context.Context) (localRecognizer, error) { return sel.open(ctx, keys) }, f.target, directRecognitionPartials{enabled: func() bool { return true }, onPartial: func(token bridge.SessionToken, stable, draft string) bool {
		ok := f.voiceOverlay.interim.publishProvider(token, stable, draft)
		if ok {
			select {
			case drafts <- struct{}{}:
			default:
			}
		}
		return ok
	}})
	testutil.NoError(t, err)
	if r.drainTimeout != 10*time.Second || r.openTimeout != 5*time.Second {
		t.Fatal("wrong streaming budgets")
	}
	entered, unblock := make(chan struct{}), make(chan struct{})
	if strings.HasSuffix(mode, "before_start") {
		prepare := f.route.prepare
		f.route.prepare = func(ctx context.Context, uid string, fence *sysmic.Fence) (*sysmic.Capture, error) {
			close(entered)
			<-unblock
			return prepare(ctx, uid, fence)
		}
	}
	if fromKeyboard {
		f.bindKeyboard(t)
	}
	f.install(t, r)
	if mode == "online" {
		f.connectRemote(t, 12)
		mode = "late_ack"
	}
	if upgrades.Load() != 0 {
		t.Fatal("dial before confirmation")
	}
	if strings.HasSuffix(mode, "before_start") {
		f.edge(t, devices.EdgeDown)
		waitHostSignal(t, entered)
		if mode == "up_before_start" {
			f.edge(t, devices.EdgeUp)
		} else {
			f.edge(t, devices.EdgeCancel)
		}
		close(unblock)
		waitHostSignal(t, f.prepared)
		waitMic(t, func() bool { return f.capture.Stats().Closed })
		if mode == "up_before_start" {
			runHostTask(t, f.tasks)
		}
		if !f.capture.Stats().Started.IsZero() || upgrades.Load() != 0 || f.coordinator.core.Snapshot().HasSession {
			t.Fatal("late Start")
		}
		return
	}
	token := f.begin(t)
	waitHostSignal(t, init)
	want := markedPCM(35537)
	f.feed(want[:32000])
	runHostTask(t, f.tasks)
	if state := f.coordinator.core.Snapshot().Session; state.Token != token || state.Phase != bridge.PhaseCapturing {
		t.Fatal("capture waited for ACK")
	}
	waitMic(t, func() bool { return f.capture.Stats().Read == 32000 })
	f.feed(want[32000:])
	if f.capture.Stats().Read != 32000 {
		t.Fatal("FIFO did not backpressure")
	}
	switch mode {
	case "overflow":
		f.feed(make([]int16, 48000))
		if !errors.Is(f.capture.Err(), sysmic.ErrOverflow) {
			t.Fatal("silent overflow")
		}
		runHostTask(t, f.tasks)
		close(ack)
		if !strings.Contains(f.report.AudioError, "overflow") {
			t.Fatalf("failure=%s", f.report.AudioError)
		}
	case "cancel":
		close(ack)
		waitHostSignal(t, drafts)
		if fromKeyboard {
			f.keyboardEdge(t, keyboard.Other, 120)
			f.keyboardEdge(t, keyboard.Up, 130)
		} else {
			f.edge(t, devices.EdgeCancel)
		}
	case "late_ack":
		tool.cloud = cloudSpeechSelection{provider: openAIProvider}
		tool.sequence++
		f.route.source = "changed"
		if fromKeyboard {
			f.keyboardEdge(t, keyboard.Up, 300)
		} else {
			f.edge(t, devices.EdgeUp)
		}
		f.feed([]int16{321, 322})
		held := time.Now()
		<-time.After(2200 * time.Millisecond)
		if f.capture.Stats().Samples != len(want) || f.capture.Stats().Read != 32000 {
			t.Fatal("release lost tail or retained post-release PCM")
		}
		close(ack)
		f.settle(t, "cloud final")
		select {
		case got := <-received:
			if !slices.Equal(want, got) {
				t.Fatalf("wire samples=%d", len(got))
			}
			t.Logf("WS held %v, FIFO 32000, tail %d, wire %d", time.Since(held), len(want)-32000, len(got))
		case <-time.After(time.Second):
			t.Fatal("missing final packet")
		}
	}
	waitHostSignal(t, closed)
	waitMic(t, func() bool { return f.capture.Stats().Closed })
	if upgrades.Load() != 1 || mode != "late_ack" && len(f.editor.inserted()) != 0 {
		t.Fatalf("unexpected delivery in %s", mode)
	}
}

type failOnceRecognizer struct {
	*appleRecognizerTestStub
	attempts atomic.Int32
}

func (r *failOnceRecognizer) Close() error {
	if r.attempts.Add(1) == 1 {
		return errors.New("retry cleanup")
	}
	return r.appleRecognizerTestStub.Close()
}

func TestSystemMicCancelPinsFailedWorker(t *testing.T) {
	tool := &voiceTool{id: localASRToolID}
	f := newMicFixture(t, tool)
	var execution offlineExecution
	rec := &failOnceRecognizer{appleRecognizerTestStub: &appleRecognizerTestStub{hostPCMSink: newHostPCMSink()}}
	dest, err := newDirectRecognitionRoute(tool.id, func(ctx context.Context) (localRecognizer, error) {
		lease, err := execution.acquire(ctx, offlineLive)
		if err != nil {
			return nil, err
		}
		return &leasedRecognizer{rec, lease}, nil
	}, f.target)
	testutil.NoError(t, err)
	f.install(t, dest)
	token := f.begin(t)
	f.feed([]int16{1, 2})
	runHostTask(t, f.tasks)
	waitMic(t, func() bool { return len(rec.writes) > 0 })
	f.edge(t, devices.EdgeCancel)
	runHostTask(t, f.tasks)
	if !f.audioSession.runtime.Owns(token) || !f.report.AudioCleanupFailed || len(f.editor.inserted()) != 0 {
		t.Fatal("lost cleanup owner")
	}
	if second, err := execution.acquire(t.Context(), offlineLive); !errors.Is(err, errOfflineBusy) {
		if second != nil {
			second.release()
		}
		t.Fatal("failed close released worker")
	}
	testutil.NoError(t, f.audioSession.close(t.Context()))
	if rec.attempts.Load() != 2 {
		t.Fatal("missing retry")
	}
}

func TestSystemMicCloudSelection(t *testing.T) {
	for _, p := range speechProviders {
		tool := &voiceTool{id: openAISpeechToolID, recognitionConfig: recognitionConfig{cloud: cloudSpeechSelection{provider: p}}, sequence: 14}
		frozen := recognitionFor(tool, 8)
		route, err := cloudRecognition(audioRouteConfig{recognitionConfig: tool.recognitionConfig}, func() (transcriptTarget, error) { panic("early target") })
		testutil.NoError(t, err)
		if (route.openTimeout != 0) != (p == seedProvider || p.qwenStream()) {
			t.Fatal("wrong protocol")
		}
		tool.cloud.batch.Model = "changed"
		if !frozen.changed(tool) {
			t.Fatal("changed config accepted")
		}
		tool.cloud = frozen.cloud
		tool.sequence++
		if !frozen.changed(tool) {
			t.Fatal("stale revision")
		}
	}
}

// Use the production route and key handler. Replace only the physical input,
// editor and external recognition dependencies before the first key edge.
func (f *micFixture) configureKeyboard(t *testing.T) systemMicDestination {
	t.Helper()
	f.bindKeyboard(t)
	prepare := f.route.prepare
	testutil.NoError(t, f.configureSystemMic(f.route.device, f.route.source, t.TempDir()))
	f.route = f.liveAudio.system
	f.route.prepare = prepare
	r := f.route.destination
	r.handoff().capture = f.target
	f.coordinator.voiceButton = "voice"
	testutil.NoError(t, f.coordinator.step(bridge.DeviceConnected(f.press.Device())))
	return r
}

func (f *micFixture) connectRemote(t *testing.T, generation uint64) bridge.Device {
	t.Helper()
	d, err := bridge.NewDevice("xiaomi-rc003", generation)
	testutil.NoError(t, err)
	conn := &liveAudioConnection{}
	f.liveAudio.connection, f.liveAudio.owner, f.liveAudio.generation = conn, d, generation
	f.audioSession.connection, f.audioSession.owner = conn, d
	f.remoteState.deviceID = d.ID()
	testutil.NoError(t, f.coordinator.step(bridge.DeviceConnected(d)))
	return d
}

type keyboardCaptionView struct {
	fakeVoiceOverlay
	final string
}

func (v *keyboardCaptionView) presentFinal(_ bridge.SessionToken, text string) bool {
	v.final = text
	return true
}

func TestKeyboardSysMicApple(t *testing.T) {
	for _, mode := range []string{"same_generation", "different_generation", "reconnect", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			prepareAppleSpeechSettingsTest(t, "en-US")
			tool := &voiceTool{id: appleSpeechToolID, liveText: voiceToolLiveTextSupported}
			f := newMicFixture(t, tool)
			f.preferencesState.value.VoicePresentation = voicePresentationDotBar
			view := &keyboardCaptionView{}
			f.voiceOverlay.open = func(func() voiceOverlayFrame, func(error)) (voiceOverlayView, error) { return view, nil }
			f.applyVoicePresentationSelection()
			r := f.configureKeyboard(t).(*directRecognitionRoute)
			if r.openWithPartials == nil || r.onPartial == nil || !r.partialsEnabled() {
				t.Fatal("missing caption subscription")
			}
			rec := &applePartialRecognizerTestStub{appleRecognizerTestStub: &appleRecognizerTestStub{hostPCMSink: newHostPCMSink(), text: "final"}}
			r.openWithPartials = func(_ context.Context, enabled bool) (localRecognizer, error) {
				if !enabled {
					t.Error("partials off")
				}
				return rec, nil
			}
			generation := uint64(12)
			if mode == "same_generation" {
				generation = f.route.device.Generation()
			}
			remote := f.connectRemote(t, generation)
			token := f.begin(t)
			want := markedPCM(320)
			f.feed(want)
			runHostTask(t, f.tasks)
			select {
			case got := <-rec.writes:
				if !slices.Equal(got, want) {
					t.Fatal("PCM changed")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing PCM")
			}
			f.syncVoiceOverlay()
			rec.emit("stable", "draft")
			check := func() {
				t.Helper()
				frame := f.voiceOverlayFrameAt(time.Now())
				if frame.Token != token || frame.InterimStable != "stable" || frame.InterimTentative != "draft" || len(f.editor.inserted()) != 0 {
					t.Fatalf("caption lost or posted early: %+v", frame)
				}
			}
			check()
			if mode == "reconnect" {
				testutil.NoError(t, f.coordinator.step(bridge.DeviceDisconnected(remote)))
				f.remoteState.stopPending = true
				check()
				testutil.NoError(t, f.releaseRemoteAudio(f.audioSession))
				f.remoteState.stopPending = false
				check()
				f.connectRemote(t, generation+1)
				check()
			}
			stale := voicePromptTestToken(t, remote.ID(), token.Device().Generation())
			if _, err := f.route.deliver(stale, "stale"); !errors.Is(err, context.Canceled) {
				t.Fatal("foreign token delivered")
			}
			if mode == "cancel" {
				f.keyboardEdge(t, keyboard.Other, 120)
			}
			f.keyboardEdge(t, keyboard.Up, 300)
			if mode != "cancel" {
				f.settle(t, "final")
				if view.final != "final" {
					t.Fatal("final caption not shown")
				}
			} else {
				waitHostSignal(t, rec.closed)
				if len(f.editor.inserted()) != 0 || view.final != "" || rec.drains.Load() != 0 || f.coordinator.core.Snapshot().HasSession {
					t.Fatal("cancel committed")
				}
			}
			waitMic(t, func() bool { return f.capture.Stats().Closed && rec.closeCalls.Load() == 1 })
			rec.emit("late", "draft")
			if f.voiceOverlay.interim.WantsPartials(token) {
				t.Fatal("retired draft still active")
			}
		})
	}
}

func TestKeyboardSysMicHTTP(t *testing.T) {
	for _, p := range speechProviders {
		if p == seedProvider || p.qwenStream() {
			continue
		}
		t.Run(p.key, func(t *testing.T) { runKeyboardHTTP(t, p, "final") })
	}
	for _, mode := range []string{"failure", "timeout", "cancel"} {
		t.Run(mode, func(t *testing.T) { runKeyboardHTTP(t, openAIProvider, mode) })
	}
}

func runKeyboardHTTP(t *testing.T, p speechProvider, mode string) {
	want := markedPCM(1600)
	var calls atomic.Int32
	var released atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(req.Body)
		if err != nil || !released.Load() || req.Method != "POST" {
			t.Error("unexpected upload")
		}
		auth := "Bearer test-only"
		reply := `{"text":"final"}`
		switch p {
		case deepgramProvider:
			auth = "Token test-only"
			reply = `{"results":{"channels":[{"alternatives":[{"transcript":"final"}]}]}}`
		case elevenLabsProvider:
			auth = ""
			if req.Header.Get("xi-api-key") != "test-only" {
				t.Error("missing API key")
			}
		case qwenProvider:
			reply = `{"choices":[{"finish_reason":"stop","message":{"content":"final"}}]}`
		case funASRProvider:
			reply = `{"output":{"text":"final","sentence":{"text":"final","sentence_end":true}}}`
		}
		if req.Header.Get("Authorization") != auth {
			t.Error("wrong credential")
		}
		if p.dashScope() {
			const marker = "data:audio/wav;base64,"
			_, tail, ok := strings.Cut(string(body), marker)
			raw, _, _ := strings.Cut(tail, "\"")
			body, err = base64.StdEncoding.DecodeString(raw)
			if !ok || err != nil {
				t.Error("invalid inline WAV")
			}
		}
		i := bytes.Index(body, []byte("RIFF"))
		if i < 0 || len(body) < i+44+2*len(want) || binary.LittleEndian.Uint32(body[i+24:]) != 16000 || !slices.Equal(decodeSamples(body[i+44:i+44+2*len(want)]), want) {
			t.Error("wrong PCM")
		}
		switch mode {
		case "failure":
			http.Error(w, "failed", http.StatusUnauthorized)
		case "timeout":
			select {
			case <-req.Context().Done():
			case <-time.After(3 * time.Second):
				t.Error("timeout did not cancel request")
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, reply)
		}
	}))
	defer server.Close()
	timeout := 2 * time.Second
	if mode == "timeout" {
		timeout = 250 * time.Millisecond
	}
	cfg, err := (openaispeech.Config{BaseURL: server.URL + "/v1", Model: p.model, Protocol: p.protocol, Timeout: timeout}).Normalize()
	testutil.NoError(t, err)
	keys := speechTestSecrets{}
	testutil.NoError(t, writeOpenAISpeechCredential(keys, cfg, "test-only"))
	tool := &voiceTool{id: openAISpeechToolID, recognitionConfig: recognitionConfig{cloud: cloudSpeechSelection{provider: p, batch: cfg}}}
	tool.setCloudSpeechProvider(p)
	f := newMicFixture(t, tool)
	r := f.configureKeyboard(t).(*directRecognitionRoute)
	frozen := f.route.identity.cloud
	if frozen != tool.cloud || r.drainTimeout != timeout+2*time.Second || r.openWithPartials != nil {
		t.Fatal("batch selection changed")
	}
	r.open = func(ctx context.Context) (localRecognizer, error) { return frozen.open(ctx, keys) }
	f.connectRemote(t, 12)
	f.begin(t)
	f.feed(want)
	runHostTask(t, f.tasks)
	waitMic(t, func() bool { return f.capture.Stats().Read == len(want) })
	if calls.Load() != 0 {
		t.Fatal("uploaded before release")
	}
	tool.cloud = cloudSpeechSelection{provider: seedProvider}
	tool.sequence++
	if mode == "cancel" {
		f.keyboardEdge(t, keyboard.Other, 120)
	}
	released.Store(true)
	f.keyboardEdge(t, keyboard.Up, 300)
	if mode == "final" {
		f.settle(t, "final")
	} else {
		if mode != "cancel" {
			runHostTask(t, f.tasks)
			if f.report.AudioError == "" {
				t.Fatal("missing failure")
			}
		}
		waitMic(t, func() bool { return f.capture.Stats().Closed })
		if len(f.editor.inserted()) != 0 || f.coordinator.core.Snapshot().HasSession {
			t.Fatal("unexpected commit")
		}
	}
	if mode == "cancel" && calls.Load() != 0 || mode != "cancel" && calls.Load() != 1 {
		t.Fatalf("requests=%d", calls.Load())
	}
}

func TestSystemMicTraceAllowlist(t *testing.T) {
	p := sessionPlan{micSource: "/private/device", micDevice: &atomic.Pointer[sysmic.Device]{}}
	for raw, code := range map[string]string{"built-in": "builtin", "usb": "usb", "wired": "wired", "bluetooth": "bluetooth", "private name": "unknown", "virtual": "unknown"} {
		p.micDevice.Store(&sysmic.Device{UID: "secret", Name: "personal", Transport: raw})
		if got := p.micTraceFields(); got != " input_device=keyboard mic_policy=fixed mic_transport="+code {
			t.Errorf("unexpected mic fields %q", got)
		}
	}
}
