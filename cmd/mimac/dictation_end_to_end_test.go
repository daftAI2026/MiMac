// [INPUT] Synthetic voice sessions, injected editor observers and isolated clipboard actions.
// [OUTPUT] End-to-end presentation, recovery and delivery checks.
// [POS] Host dictation workflow tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/imecapture"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

func TestDictationEndToEnd(t *testing.T) {
	const sentence = "整句定稿"
	for _, tc := range []struct {
		name       string
		stopped    bool
		provider   speechProvider
		disabled   bool
		authorized bool
	}{
		{"healthy receiver", false, customProvider, false, true},
		{"stopped receiver with compatible fallback", true, customProvider, false, true},
		{"stopped receiver with ElevenLabs fallback", true, elevenLabsProvider, false, true},
		{"disabled with cloud authorization", true, elevenLabsProvider, true, true},
		{"disabled with only Apple available", true, customProvider, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := tc.stopped
			middleSamples := 1
			if tc.provider == elevenLabsProvider {
				// Exactly 100 ms including two initial samples and the three-sample EOF.
				middleSamples = 1600 - 2 - 3
			}
			model, field, route := "configured-model", "model", "/v1/audio/transcriptions"
			if tc.provider == elevenLabsProvider {
				model, field, route = openaispeech.ElevenLabsDefaultModel, "model_id", "/v1/speech-to-text"
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				file, _, err := r.FormFile("file")
				if err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				defer file.Close()
				wav, err := io.ReadAll(file)
				// The middle samples arrived after the receiver stopped. The last
				// block comes from the source's physical-release EOF boundary.
				want := "\x02\x00\xfe\xff" + strings.Repeat("\x0b\x00", middleSamples) + "\x07\x00\xf9\xff\x09\x00"
				if err != nil || len(wav) != 44+len(want) || string(wav[44:]) != want ||
					r.Method != http.MethodPost || r.URL.Path != route || r.FormValue(field) != model {
					t.Errorf("unexpected recovery upload: %s %s, %d WAV bytes, %v", r.Method, r.URL.Path, len(wav), err)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"text":%q}`, sentence)
			}))
			t.Cleanup(server.Close)
			dir := t.TempDir()
			mygo.App.SetPath(mygo.PathUserData, dir)
			t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
			config := filepath.Join(dir, cloudSpeechSettingsFilename)
			batch := openaispeech.Config{BaseURL: server.URL + "/v1", Model: model, Protocol: tc.provider.protocol, UseForDictationFallback: tc.authorized}
			testutil.NoError(t, (cloudSpeechSettings{Provider: seedProvider.key, Batch: map[string]openaispeech.Config{tc.provider.key: batch}}).save(config))
			keys := speechTestSecrets{}
			if tc.provider == elevenLabsProvider {
				testutil.NoError(t, writeOpenAISpeechCredential(keys, batch, "synthetic-scribe-key"))
			}

			s := &shell{}
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.DisableDictationFallback = tc.disabled
			t.Cleanup(s.stopAutomaticDictationFallback)
			s.preferencesState.value.KeepDictationText = true
			s.preferencesState.value.KeepDictationAudio = true
			s.preferencesState.value.VoicePresentation = voicePresentationDotBar
			s.voiceOverlay.mode = voicePresentationDotBar
			s.historyJobs = newHistoryJobQueue()
			tasks := make(chan func(), 8)
			s.audioPost = func(fn func()) { tasks <- fn }
			source, sink := newHostPCMSource(), newHostPCMSink()
			fault := make(chan struct{})
			s.audioResources = func(context.Context, bridge.SessionToken) (audiosession.Resources, error) {
				return audiosession.Resources{
					Source: source, Sink: sink, SampleRate: 16000,
					WaitReceiver: func(context.Context) error { return nil },
					WatchReceiver: func(ctx context.Context) error {
						select {
						case <-fault:
							return errCompatReceiverStopped
						case <-ctx.Done():
							return ctx.Err()
						}
					},
					RecoverableReceiverStop: func(err error) bool { return errors.Is(err, errCompatReceiverStopped) },
				}, nil
			}
			testutil.NoError(t, s.setupPluginsWith(func(func(xiaomi.MonitorEvent)) (hidMonitor, error) {
				t.Error("synthetic regression started a hardware monitor")
				return nil, errors.New("hardware access in regression")
			}))
			t.Cleanup(func() {
				if err := s.plugins.Close(); err != nil {
					t.Error(err)
				}
			})
			testutil.NoError(t, s.plugins.Enable(audioSessionPlugin))
			testutil.NoError(t, s.plugins.Enable(voicePresentationPlugin))
			s.liveAudio.owner = voicePromptTestToken(t, "synthetic-source", 1).Device()
			s.audioSession.owner = s.liveAudio.owner
			s.currentVoiceTool, s.liveAudio.toolID, s.liveAudio.generation = wetypeVoiceToolID, wetypeVoiceToolID, 1
			var recognitions, appleCalls atomic.Int32
			s.relayTranscriber = func(ctx context.Context, rate int, pcm []int16) (dictationFinal, error) {
				recognitions.Add(1)
				return transcribeDictationFallbackUsing(ctx, rate, pcm,
					func(context.Context, int, []int16) (dictationFinal, error) {
						appleCalls.Add(1)
						return dictationFinal{}, errors.New("unexpected Apple fallback")
					}, func(ctx context.Context, selection cloudSpeechSelection, pcm []int16) (dictationFinal, error) {
						return transcribeWithOpenAISpeech(ctx, keys, selection, pcm)
					})
			}
			editor := &readyDictationRelay{done: make(chan struct{}), target: true, clipboardHandled: stopped}
			var history *historyPress
			s.audioSession.historyPolicy = func(token bridge.SessionToken) *historyPress {
				// Inject before starting observation. Replacing a live relay here
				// would leave its worker polling the foreground editor after the test.
				history = s.beginHistoryPressWithObserver(token, func(context.Context, func() bool, func(string), func(string), func(bool)) {})
				if history == nil || history.observed == nil || history.relay != nil {
					history.retireRelay()
					t.Fatal("expected an isolated history observation without a native relay")
				}
				history.relay = editor
				history.toolID, history.toolName = wetypeVoiceToolID, "微信输入法"
				s.relayPress = history
				return history
			}

			press := beginHostVoice(t, s)
			runHostTask(t, tasks)
			token := history.token
			if frame := s.voiceOverlayFrameAt(time.Now()); !frame.Visible || frame.Token != token || frame.Phase != bridge.PhaseCapturing {
				t.Fatalf("capturing HUD = %+v", frame)
			}
			source.samples <- []int16{2, -2}
			select {
			case pcm := <-sink.writes:
				if !slices.Equal(pcm, []int16{2, -2}) {
					t.Fatalf("first PCM = %v", pcm)
				}
			case <-time.After(time.Second):
				t.Fatal("initial PCM did not reach the receiver")
			}
			if stopped {
				close(fault)
				runHostTask(t, tasks)
				if state := s.coordinator.core.Snapshot(); !state.HasSession || state.Session.Token != token || state.Session.Phase != bridge.PhaseCapturing {
					t.Fatalf("receiver failure retired the physical press: %+v", state)
				}
			}
			// A recognizer invocation before release would use an incomplete recording.
			if recognitions.Load() != 0 {
				t.Fatal("recognized before physical release")
			}
			if stopped {
				for block := range slices.Chunk(slices.Repeat([]int16{11}, middleSamples), 320) {
					source.samples <- block
				}
				for len(source.samples) != 0 {
					waitHostSignal(t, source.reading)
				}
			}
			testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
			if frame := s.voiceOverlayFrameAt(time.Now()); !frame.Visible || frame.Token != token ||
				frame.Phase != bridge.PhaseDraining || !frame.DismissDot {
				t.Fatalf("released IME HUD did not start retiring: %+v", frame)
			}
			runHostTask(t, tasks)
			if frame := s.voiceOverlayFrameAt(time.Now()); frame.Visible || !history.awaitingCommit.Load() {
				t.Fatalf("editor settlement still holds the HUD: %+v", frame)
			}
			close(editor.done)
			runHostTask(t, tasks)
			if frame := s.voiceOverlayFrameAt(time.Now()); frame.Visible {
				t.Fatalf("settled HUD requested a frame: %+v", frame)
			}

			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			for jobs := historyJobCountForTest(s.historyJobs); jobs > 0; jobs-- {
				runHistoryJobForTest(t, s.historyJobs, store)
				runHostTask(t, tasks)
			}
			rows, err := store.List()
			if err != nil || len(rows) != 1 || rows[0].ToolID != wetypeVoiceToolID || !rows[0].HasAudio() {
				t.Fatalf("history = %+v, %v", rows, err)
			}
			row := rows[0]
			if stopped && !tc.disabled {
				wantRecognizer := "自定义 · configured-model"
				if tc.provider == elevenLabsProvider {
					wantRecognizer = "Scribe v2 · ElevenLabs"
				}
				if recognitions.Load() != 1 || requests.Load() != 1 || !slices.Equal(editor.writes, []string{sentence}) ||
					row.Transcript != sentence || row.TranscriptSource != dictationhistory.TranscriptSourceFallback ||
					row.TranscriptRecognizer != wantRecognizer || row.TranscriptPluginID != openAISpeechToolID || len(sink.writes) != 0 {
					t.Fatalf("fallback: calls %d, requests %d, editor %+v, row %+v",
						recognitions.Load(), requests.Load(), editor, row)
				}
			} else if tc.disabled {
				if recognitions.Load() != 0 || requests.Load() != 0 || appleCalls.Load() != 0 || len(editor.writes) != 0 ||
					row.Transcript != "" || row.TranscriptState != dictationhistory.TranscriptUnavailable {
					t.Fatalf("disabled fallback used recognition or delivery: calls=%d cloud=%d Apple=%d, editor=%+v row=%+v",
						recognitions.Load(), requests.Load(), appleCalls.Load(), editor, row)
				}
			} else if recognitions.Load() != 0 || requests.Load() != 0 || appleCalls.Load() != 0 || len(editor.writes) != 0 ||
				row.Transcript != "" || row.TranscriptState != dictationhistory.TranscriptUnavailable || row.Outcome.Delivery != dictationhistory.DeliveryIMEUnobserved {
				t.Fatalf("healthy opaque field replayed: calls %d, editor %+v, row %+v", recognitions.Load(), editor, row)
			} else if got := historyRow(row).status(false).tip; !strings.Contains(got, "输入法可能已写入，请核对原窗口") {
				t.Fatalf("unobserved input method result shown as %q", got)
			}
			if sidebarEntries[0].page != pageHistory || editor.calls != 1 || !editor.closed ||
				s.coordinator.core.Snapshot().HasSession || s.uninsertedDictation != "" {
				t.Fatalf("incomplete settlement: editor %+v, core %+v", editor, s.coordinator.core.Snapshot())
			}
			panel := voiceHUDPanel("dictation", voiceOverlaySlot, voiceOverlayHeight, ui.View(func(*ui.Context) {}))
			if !panel.Hidden || !panel.PanelPointerOnly || !panel.IgnoreMouseEvents {
				t.Fatal("dictation HUD opened an interactive surface")
			}
			if stopped && !tc.disabled {
				assertDictationWorkspace(t, s, row)
			}
		})
	}
}

func TestDictationEndToEndCaptureSlot(t *testing.T) {
	t.Run("long press confirms one write", func(t *testing.T) {
		runDictationCaptureSlot(t, 6*time.Second, nil, false)
	})
	t.Run("sent without readback is never offered for copy", func(t *testing.T) {
		runDictationCaptureSlot(t, 0, textoutput.ErrSentUnverified, false)
	})
	t.Run("unproved clipboard generation prevents the write", func(t *testing.T) {
		runDictationCaptureSlot(t, 0, nil, true)
	})
}

func runDictationCaptureSlot(t *testing.T, hold time.Duration, insertErr error, unprovedClipboard bool) {
	s, tasks, source, sink := newSessionHostTest(t)
	// The target accepts direct insertion. Never sample the user's pasteboard
	// during this synthetic hold. The native matrix covers real generations.
	s.clipboardWrite = func(string) error {
		t.Error("unexpected clipboard write from capture slot")
		return errors.New("fixture clipboard unavailable")
	}
	s.preferencesState.value = defaultHostPreferences()
	if s.preferencesState.value.ExperimentalIMECapture {
		t.Fatal("the capture slot must be opt-in")
	}
	s.preferencesState.value.ExperimentalIMECapture = true
	s.preferencesState.value.VoicePresentation = voicePresentationDotBar
	s.preferencesState.value.ShowLiveText = true
	s.voiceOverlay.mode = voicePresentationDotBar
	testutil.NoError(t, s.plugins.Enable(voicePresentationPlugin))
	tool := &voiceTool{id: wetypeVoiceToolID, liveText: voiceToolLiveTextMarkedRange}
	s.tools = []*voiceTool{tool}
	s.liveAudio.owner = voicePromptTestToken(t, "synthetic-source", 1).Device()
	s.audioSession.owner = s.liveAudio.owner
	s.currentVoiceTool, s.liveAudio.toolID, s.liveAudio.generation = tool.id, tool.id, 1
	s.configureVoiceInterim()

	open := false
	target := &captureTestTarget{open: &open, insertErr: insertErr}
	s.coordinator.stageIMECapture = func(token bridge.SessionToken) (func(), error) {
		r, _, err := s.tryIMECapture(token, func() bool { return true }, func() bool { return true }, func() (imeCaptureTarget, error) {
			return target, nil
		}, func(slot *imecapture.Sink, _ func() bool, _ func()) func() {
			slot.Arm()
			open = true
			return func() { open = false }
		}, func(fn func()) { fn() })
		if r == nil || err != nil {
			t.Fatalf("synthetic slot failed to open: %v", err)
		}
		s.stagedIMECapture = r
		return func() {
			if s.stagedIMECapture == r {
				t.Error("audio host never adopted the staged slot")
				s.stagedIMECapture = nil
				r.Stop()
				r.Close()
			}
		}, nil
	}
	press := beginHostVoice(t, s)
	runHostTask(t, tasks)
	history := s.relayPress
	if history == nil || history.capture == nil || !open {
		t.Fatal("the audio host did not adopt the staged slot")
	}
	if history.clipboardGuard != nil {
		t.Fatal("synthetic long press captured the live system clipboard generation")
	}
	if unprovedClipboard {
		history.clipboardGuard = &textoutput.ClipboardGuard{}
	}
	slot := history.capture.sink
	assertDraft := func(text string) {
		t.Helper()
		slot.SetMarkedText(nil, text, ui.TextInputRange{})
		if frame := s.voiceOverlayFrameAt(time.Now()); frame.InterimTentative != text {
			t.Fatalf("caption = %q, want %q", frame.InterimTentative, text)
		}
	}
	assertDraft("接收槽草稿")
	s.preferencesState.value.ShowLiveText = false
	s.configureVoiceInterim()
	if !open || history.observed.Err() != nil {
		t.Fatal("turning off captions retired the delivery slot")
	}
	s.preferencesState.value.ShowLiveText = true
	s.configureVoiceInterim()
	s.voiceOverlayFrameAt(time.Now())
	assertDraft("重开后的草稿")

	source.samples <- []int16{2, -2}
	select {
	case <-sink.writes:
	case <-time.After(time.Second):
		t.Fatal("audio never reached the receiver")
	}
	if hold > 0 {
		time.Sleep(hold)
	}
	testutil.NoError(t, s.coordinator.step(bridge.VoiceEnded(press)))
	if frame := s.voiceOverlayFrameAt(time.Now()); frame.DismissDot || frame.Phase != bridge.PhaseDraining {
		t.Fatalf("capture-slot HUD did not wait for settlement: %+v", frame)
	}
	runHostTask(t, tasks)
	if !open || !history.awaitingCommit.Load() || history.capture.finishState != imeFinishSubmitted {
		t.Fatal("confirmed drain did not retain the slot for the final commit")
	}
	slot.ReplaceText(nil, "接收槽定稿")
	history.capture.Stop()
	runHostTask(t, tasks)
	wantWrites, wantManual := []string{"接收槽定稿"}, ""
	if unprovedClipboard {
		wantWrites, wantManual = nil, "接收槽定稿"
	}
	if open || !slices.Equal(target.writes, wantWrites) ||
		s.relayPress != nil || s.voiceOverlayFrameAt(time.Now()).Visible || s.uninsertedDictation != wantManual {
		t.Fatalf("settlement: slot open=%t, writes=%v, live relay=%t", open, target.writes, s.relayPress != nil)
	}
}

func assertDictationWorkspace(t *testing.T, s *shell, row dictationhistory.Record) {
	t.Helper()
	profile, err := xiaomi.DeviceProfile()
	testutil.NoError(t, err)
	s.deviceProfiles = []devicePlugin{{
		Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID, Artwork: xiaomi.Artwork,
		ReadBattery: func(context.Context) (int, bool) { return 0, false },
	}}
	s.historyRows = []historyPanelEntry{historyRow(row)}
	s.page = pageHistory
	s.releaseVersion = "1.0"
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	workspace := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	if !workspace.HasText(row.Transcript) || !workspace.HasText("已转写") || !strings.Contains(s.historyRows[0].transcriptionTip(), historyDisplayLabel(row.TranscriptRecognizer)) {
		t.Fatal("initial workspace did not render the saved final and actual recognizer")
	}

	s.navigate(pageGeneral)
	workspace.Frame()
	s.navigate(pageAbout)
	workspace = ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	if _, ok := workspace.AccessByRole(ui.RoleButton, "关于 MiMac"); !ok || s.page != pageAbout || !workspace.HasText("版本 1.0") {
		t.Fatalf("About did not use the main workspace navigation: page=%q found=%t", s.page, ok)
	}
	s.navigateHistory(-1)
	workspace.Frame()
	if s.page != pageGeneral {
		t.Fatal("Back did not return from About to General")
	}

	for _, page := range []settingsPage{pageMappings} {
		s.battery.available = false
		s.navigate(page)
		workspace.Frame()
		placeholder, ok := workspace.Access("遥控器电量 --%")
		if !ok {
			t.Fatalf("%s does not reserve a battery slot", page)
		}
		s.battery.percent, s.battery.available = 91, true
		workspace.Frame()
		ready, ok := workspace.Access("遥控器电量 91%")
		if !ok || placeholder.Bounds != ready.Bounds {
			t.Fatalf("%s battery moved from %v to %v", page, placeholder.Bounds, ready.Bounds)
		}
	}
}
