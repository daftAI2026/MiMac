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
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

func TestDictationEndToEnd(t *testing.T) {
	const sentence = "整句定稿"
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("receiver_stopped=%t", stopped), func(t *testing.T) {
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
				// The second block arrived after the receiver stopped. The last
				// block comes from the source's physical-release EOF boundary.
				want := "\x02\x00\xfe\xff\x0b\x00\x07\x00\xf9\xff\x09\x00"
				if err != nil || len(wav) != 44+len(want) || string(wav[44:]) != want ||
					r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" ||
					r.FormValue("model") != "configured-model" {
					t.Errorf("unexpected recovery upload: %s %s, %d WAV bytes, %v", r.Method, r.URL.Path, len(wav), err)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"text":%q}`, sentence)
			}))
			t.Cleanup(server.Close)
			config := filepath.Join(t.TempDir(), openAISpeechSettingsFilename)
			if err := saveOpenAISpeechConfig(config, openaispeech.Config{
				BaseURL: server.URL + "/v1", Model: "configured-model", UseForDictationFallback: true,
			}); err != nil {
				t.Fatal(err)
			}

			s := &shell{}
			s.preferencesState.value = defaultHostPreferences()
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
			if err := s.setupPluginsWith(func(func(xiaomi.MonitorEvent)) (hidMonitor, error) {
				t.Error("synthetic regression started a hardware monitor")
				return nil, errors.New("hardware access in regression")
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.plugins.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := s.plugins.Enable(audioSessionPlugin); err != nil {
				t.Fatal(err)
			}
			if err := s.plugins.Enable(voicePresentationPlugin); err != nil {
				t.Fatal(err)
			}
			s.currentVoiceTool, s.liveAudio.toolID, s.liveAudio.generation = wetypeVoiceToolID, wetypeVoiceToolID, 1
			var recognitions atomic.Int32
			s.relayTranscriber = func(ctx context.Context, rate int, pcm []int16) (string, string, error) {
				recognitions.Add(1)
				cfg, err := readOpenAISpeechConfig(config)
				if err != nil {
					return "", "", err
				}
				if !cfg.UseForDictationFallback || rate != 16000 {
					return "", "", fmt.Errorf("unexpected fallback config or sample rate: %d", rate)
				}
				text, err := transcribeWithOpenAISpeech(ctx, speechTestSecrets{}, cfg, pcm)
				return text, openAIFallbackRecognizerName, err
			}
			editor := &readyDictationRelay{done: make(chan struct{}), target: true, clipboardHandled: stopped}
			var history *historyPress
			s.audioSession.historyPolicy = func(token bridge.SessionToken) *historyPress {
				history = s.beginHistoryPress(token)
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
				source.samples <- []int16{11}
				for len(source.samples) != 0 {
					waitHostSignal(t, source.reading)
				}
			}
			if err := s.coordinator.step(bridge.VoiceEnded(press)); err != nil {
				t.Fatal(err)
			}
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
			if err != nil {
				t.Fatal(err)
			}
			for jobs := historyJobCountForTest(s.historyJobs); jobs > 0; jobs-- {
				runHistoryJobForTest(t, s.historyJobs, store)
				runHostTask(t, tasks)
			}
			rows, err := store.List()
			if err != nil || len(rows) != 1 || rows[0].ToolID != wetypeVoiceToolID || !rows[0].HasAudio {
				t.Fatalf("history = %+v, %v", rows, err)
			}
			row := rows[0]
			if stopped {
				if recognitions.Load() != 1 || requests.Load() != 1 || !slices.Equal(editor.writes, []string{sentence}) ||
					row.Transcript != sentence || row.TranscriptSource != dictationhistory.TranscriptSourceFallback ||
					row.TranscriptRecognizer != openAIFallbackRecognizerName || len(sink.writes) != 0 {
					t.Fatalf("fallback: calls %d, requests %d, editor %+v, row %+v",
						recognitions.Load(), requests.Load(), editor, row)
				}
			} else if recognitions.Load() != 0 || requests.Load() != 0 || len(editor.writes) != 0 ||
				row.Transcript != "" || row.TranscriptState != dictationhistory.TranscriptUnobservedInputMethod {
				t.Fatalf("healthy opaque field replayed: calls %d, editor %+v, row %+v", recognitions.Load(), editor, row)
			}
			if sidebarEntries[0].page != pageHistory || editor.calls != 1 || !editor.closed ||
				s.coordinator.core.Snapshot().HasSession || s.uninsertedDictation != "" {
				t.Fatalf("incomplete settlement: editor %+v, core %+v", editor, s.coordinator.core.Snapshot())
			}
			panel := voiceHUDPanel("dictation", voiceOverlaySlot, voiceOverlayHeight, ui.View(func(*ui.Context) {}))
			if !panel.Hidden || !panel.PanelPointerOnly || !panel.IgnoreMouseEvents {
				t.Fatal("dictation HUD opened an interactive surface")
			}
			if stopped {
				assertDictationWorkspace(t, s, row)
			}
		})
	}
}

func assertDictationWorkspace(t *testing.T, s *shell, row dictationhistory.Record) {
	t.Helper()
	profile, err := xiaomi.DeviceProfile()
	if err != nil {
		t.Fatal(err)
	}
	s.deviceProfiles = []devicePlugin{{
		Profile: profile, VoiceButtonID: xiaomi.VoiceButtonID, Artwork: xiaomi.Artwork,
		ReadBattery: func(context.Context) (int, bool) { return 0, false },
	}}
	s.historyRows = []historyPanelEntry{historyRow(row)}
	s.navigationSymbols = headlessSettingsSymbols(false, appAppearance(false, 0).theme.TextMuted)
	workspace := ui.NewTester(s.settings, windowMinWidth, windowMinHeight)
	if !workspace.HasText(row.Transcript) || !workspace.HasText("文字来源：兜底转写（"+row.TranscriptRecognizer+"）") {
		t.Fatal("initial workspace did not render the saved final and actual recognizer")
	}

	s.preferencesHistory.page = pageGeneral
	settings := ui.NewTester(s.preferencesView, windowMinWidth, windowMinHeight)
	about, ok := settings.AccessByRole(ui.RoleTab, string(pageAbout))
	if !ok || about.Bounds.Y < settingsCardTop || about.Bounds.X+about.Bounds.W > sidebarWidth {
		t.Fatalf("Settings About row did not stay in the sidebar: %+v", about.Bounds)
	}
	settings.ClickAt(about.Bounds.X+about.Bounds.W/2, about.Bounds.Y+about.Bounds.H/2)
	if s.preferencesHistory.page != pageAbout || s.page != pageHistory || len(s.backPages) != 0 {
		t.Fatal("settings navigation changed the workspace")
	}

	for _, page := range []settingsPage{pageMappings, pageDevice} {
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
