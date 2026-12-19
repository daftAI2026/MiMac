// [INPUT] Mock Seed-ASR transport, persisted configuration and secret store.
// [OUTPUT] Streaming route behavior and legacy authentication regressions.
// [POS] Host Seed-ASR tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/adapters/xiaomi"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func TestVolcASRPluginAndCredentials(t *testing.T) {
	host := &shell{voiceToolsState: voiceToolsState{tools: builtInVoiceTools()}}
	var enabled []string
	host.restoreVoiceTools(toolPreferences{Version: 1, Current: appleSpeechToolID, Enabled: []string{appleSpeechToolID}},
		func(id string) error { enabled = append(enabled, id); return nil })
	if !slices.Equal(enabled, []string{appleSpeechToolID}) || host.currentVoiceTool != appleSpeechToolID {
		t.Fatal("restoring prior preferences enabled the cloud recognizer")
	}
	i := slices.IndexFunc(host.tools, func(tool *voiceTool) bool { return tool.id == openAISpeechToolID })
	if i < 0 {
		t.Fatal("cloud plugin not registered")
	}
	tool := host.tools[i]
	if tool.active || !host.voicePluginVisible(tool) || !voiceToolUsesDirectText(tool) ||
		tool.liveText != voiceToolLiveTextUnsupported || tool.discover == nil ||
		tool.audioRouteFactory == nil || tool.requiredInputSource != nil || tool.voicePromptSuppressor != nil {
		t.Fatal("unexpected streaming plugin registration")
	}
	path := filepath.Join(t.TempDir(), volcASRSettingsFilename)
	cfg := volcasr.Config{Endpoint: "wss://example.test/recognize", ResourceID: "test-resource"}
	testutil.NoError(t, saveVolcASRConfig(path, cfg))
	if saved, err := readVolcASRConfig(path); err != nil || saved != cfg {
		t.Fatal("settings did not round-trip")
	}
	secrets := speechTestSecrets{}
	creds := volcasr.Credentials{AppID: "test-app", AccessToken: "test-access"}
	if err := writeVolcASRCredentials(secrets, cfg, creds); err != nil || len(secrets) != 1 {
		t.Fatal("credential pair was not stored atomically")
	}
	if saved, err := readVolcASRCredentials(secrets, cfg); err != nil || saved != creds {
		t.Fatal("credential pair did not round-trip")
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte(creds.AppID)) || bytes.Contains(raw, []byte(creds.AccessToken)) {
		t.Fatal("settings leaked credentials")
	}
	other := cfg
	other.Endpoint += "/different"
	if _, err := readVolcASRCredentials(secrets, other); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatal("different endpoint inherited credentials")
	}
	modern := cfg
	modern.AuthMode = volcasr.AuthAPIKey
	if _, err := readVolcASRCredentials(secrets, modern); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatal("the new authentication mode inherited legacy credentials")
	}
	apiKey := volcasr.Credentials{APIKey: "synthetic-volc-key"}
	if err := writeVolcASRCredentials(secrets, modern, apiKey); err != nil || len(secrets) != 2 {
		t.Fatal("API key did not get its own entry")
	}
	if saved, err := readVolcASRCredentials(secrets, cfg); err != nil || saved != creds {
		t.Fatal("saving an API key replaced the legacy pair")
	}
	if err := writeVolcASRCredentials(secrets, cfg, volcasr.Credentials{}); err != nil || len(secrets) != 1 {
		t.Fatal("credential pair was not deleted")
	}
	if saved, err := readVolcASRCredentials(secrets, modern); err != nil || saved != apiKey {
		t.Fatal("removing the legacy pair removed the API key")
	}
	testutil.NoError(t, os.WriteFile(path, []byte(`{"access_token":"unexpected"}`), 0600))
	if _, err := readVolcASRConfig(path); !errors.Is(err, volcasr.ErrConfig) {
		t.Fatal("settings accepted a secret field")
	}
}

func TestSeedAuthenticationDefaultsAndLegacyFile(t *testing.T) {
	dir := t.TempDir()
	emptyStore := func() (secretstore.Store, error) { return speechTestSecrets{}, nil }
	settings := cloudSpeechSettings{}
	cfg, err := settings.seedConfigWithStore(dir, emptyStore)
	if err != nil || cfg.AuthMode != volcasr.AuthAPIKey {
		t.Fatalf("new Seed mode = %q, error = %v", cfg.AuthMode, err)
	}

	legacy, err := (volcasr.Config{}).Normalize()
	testutil.NoError(t, err)
	credentials := volcasr.Credentials{AppID: "fixture-app", AccessToken: "fixture-token"}
	secrets := speechTestSecrets{}
	testutil.NoError(t, writeVolcASRCredentials(secrets, legacy, credentials))
	legacyStore := func() (secretstore.Store, error) { return secrets, nil }
	cfg, err = settings.seedConfigWithStore(dir, legacyStore)
	if err != nil || cfg.AuthMode != volcasr.AuthLegacy {
		t.Fatalf("keychain-only Seed mode = %q, error = %v", cfg.AuthMode, err)
	}
	path := filepath.Join(dir, volcASRSettingsFilename)
	testutil.NoError(t, os.WriteFile(path, []byte(`{"resource_id":"legacy-resource"}`), 0600))
	cfg, err = settings.seedConfigWithStore(dir, emptyStore)
	if err != nil || cfg.AuthMode != volcasr.AuthLegacy || cfg.ResourceID != "legacy-resource" {
		t.Fatalf("existing Seed settings = %+v, error = %v", cfg, err)
	}
	if got, err := readVolcASRCredentials(secrets, cfg); err != nil || got != credentials {
		t.Fatal("historical mode lost its original credential account")
	}
	settings.Seed = &volcasr.Config{ResourceID: "combined-resource"}
	cfg, err = settings.seedConfigWithStore(dir, emptyStore)
	if err != nil || cfg.AuthMode != volcasr.AuthLegacy || cfg.ResourceID != "combined-resource" {
		t.Fatalf("existing combined Seed settings = %+v, error = %v", cfg, err)
	}
}

type volcASRTestSource struct{ *hostPCMSource }

func (volcASRTestSource) Ready(context.Context) (int, error) { return 16000, nil }

func TestVolcASRRouteStreamsDraftsAndSettlesHistory(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { testVolcASRRoute(t, volcasr.AuthLegacy, false, false) })
	t.Run("api_key", func(t *testing.T) { testVolcASRRoute(t, volcasr.AuthAPIKey, false, false) })
	t.Run("release_before_ack", func(t *testing.T) { testVolcASRRoute(t, volcasr.AuthAPIKey, true, false) })
	t.Run("empty_after_drafts", func(t *testing.T) { testVolcASRRoute(t, volcasr.AuthAPIKey, false, true) })
}

func testVolcASRRoute(t *testing.T, mode volcasr.AuthMode, quick, empty bool) {
	startReceived, allowAck := make(chan struct{}), make(chan struct{})
	final := " 完整定稿。 "
	if empty {
		final = ""
	}
	const resource = "volc.seedasr.sauc.concurrent"
	var upgrades atomic.Int32
	serverDone := make(chan struct{})
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(serverDone)
		upgrades.Add(1)
		_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
		headers := ws.Request().Header
		if headers.Get("X-Api-Resource-Id") != resource || headers.Get("X-Api-Request-Id") == "" ||
			headers.Get("X-Api-Connect-Id") != headers.Get("X-Api-Request-Id") {
			t.Error("stream setup omitted the selected resource or tracking IDs")
		}
		if mode == volcasr.AuthAPIKey {
			if headers.Get("X-Api-Key") != "test-asr-key" || headers.Get("X-Api-App-Key") != "" ||
				headers.Get("X-Api-Access-Key") != "" || headers.Get("X-Api-Sequence") != "-1" {
				t.Error("stream setup used incorrect API Key authentication")
			}
		} else if headers.Get("X-Api-App-Key") != "test-app" || headers.Get("X-Api-Access-Key") != "test-token" ||
			headers.Get("X-Api-Key") != "" || headers.Get("X-Api-Sequence") != "" {
			t.Error("stream setup used incorrect legacy authentication")
		}
		frames := []byte{0x11, 0x21, 0x21, 0x23}
		if quick {
			frames = []byte{0x11, 0x23}
		}
		for _, want := range frames {
			var wire []byte
			if err := websocket.Message.Receive(ws, &wire); err != nil || len(wire) < 12 || wire[1] != want {
				t.Errorf("unexpected frame type or network error: want %02x, error %v", want, err)
				return
			}
			seq := int32(binary.BigEndian.Uint32(wire[4:8]))
			if want == 0x11 {
				if quick {
					close(startReceived)
					select {
					case <-allowAck:
					case <-t.Context().Done():
						return
					case <-time.After(3 * time.Second):
						t.Error("release blocked on network")
						return
					}
				}
				ack := []byte{0x11, 0x91, 0x10, 0, 0, 0, 0, 1, 0, 0, 0, 2, '{', '}'}
				if err := websocket.Message.Send(ws, ack); err != nil {
					t.Error(err)
					return
				}
				continue
			}
			if quick && seq != -2 {
				t.Error("short press lost the negative final sequence")
			}
			draft := "第一条草稿"
			if seq == 3 {
				draft = "第二条草稿"
			}
			flag := byte(0x91)
			if want == 0x23 {
				flag = 0x93
				draft = final
			}
			payload := fmt.Appendf(nil, `{"result":{"text":%q}}`, draft)
			frame := []byte{0x11, flag, 0x10, 0}
			frame = binary.BigEndian.AppendUint32(frame, uint32(seq))
			frame = binary.BigEndian.AppendUint32(frame, uint32(len(payload)))
			if err := websocket.Message.Send(ws, append(frame, payload...)); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	t.Cleanup(srv.Close)

	source := newHostPCMSource()
	editor := &transcriptTargetTestStub{}
	host := &shell{}
	tasks := make(chan func(), 8)
	host.audioPost = func(fn func()) { tasks <- fn }
	testutil.NoError(t, host.setupPluginsWith(func(func(xiaomi.MonitorEvent)) (hidMonitor, error) {
		t.Fatal("synthetic test opened HID")
		return nil, nil
	}))
	prefs := defaultHostPreferences()
	prefs.ShowLiveText = true
	prefs.KeepDictationText, prefs.KeepDictationAudio, prefs.CopyDictationToClipboard = true, false, false
	host.preferencesState.value = prefs
	host.historyJobs = newHistoryJobQueue()
	tool := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", active: true, directText: true}
	tool.setCloudSpeechProvider(seedProvider)
	host.tools = []*voiceTool{tool}
	host.currentVoiceTool = tool.id
	host.liveAudio.toolID, host.liveAudio.generation = tool.id, 1
	host.syncVoiceOverlay()
	interim := &host.voiceOverlay.interim
	if !interim.PartialsEnabled() {
		t.Fatal("default direct recognition dots did not enable captions")
	}
	drafts := make(chan string, 2)
	selection := cloudSpeechSelection{provider: seedProvider, seed: volcasr.Config{
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"), ResourceID: resource, AuthMode: mode,
	}}
	keys := speechTestSecrets{}
	creds := volcasr.Credentials{AppID: "test-app", AccessToken: "test-token"}
	if mode == volcasr.AuthAPIKey {
		creds = volcasr.Credentials{APIKey: "test-asr-key"}
	}
	testutil.NoError(t, writeVolcASRCredentials(keys, selection.seed, creds))
	route, err := newVolcASRRoute(1,
		func(context.Context, atvv.StreamKey) (audiosession.Source, error) {
			return volcASRTestSource{source}, nil
		},
		func() error { return nil },
		func(ctx context.Context) (localRecognizer, error) { return selection.open(ctx, keys) }, func() (transcriptTarget, error) { return editor, nil },
		directRecognitionPartials{enabled: interim.PartialsEnabled, onPartial: func(token bridge.SessionToken, stable, tentative string) bool {
			accepted := interim.publishProvider(token, stable, tentative)
			if accepted {
				drafts <- interim.Snapshot(token).Tentative
			}
			return accepted
		}})
	testutil.NoError(t, err)
	t.Cleanup(func() {
		if err := route.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	testutil.NoError(t, route.Start())
	waitXiaomiRoute(t, route.Ready)
	host.audioResources = route.Prepare
	host.audioResourcesBeforeStart = route.BeforeStart
	host.audioResourcesDeliver = host.finalTranscriptDelivery(route.deliverFinalTranscript)
	testutil.NoError(t, host.plugins.Enable(audioSessionPlugin))
	t.Cleanup(func() {
		if err := host.plugins.Close(); err != nil {
			t.Error(err)
		}
	})
	testutil.NoError(t, route.BeforeStart(t.Context()))
	if upgrades.Load() != 0 {
		t.Fatal("prearming opened a cloud connection")
	}
	press, token := beginTranscriptAudioSession(t, host)
	if quick {
		waitHostSignal(t, startReceived)
		// The acknowledgement and final belong to the original plan even if
		// the host is configured with another delivery callback in the meantime.
		host.audioSession.deliver = func(bridge.SessionToken, string) (bool, error) {
			t.Error("late ACK used a replacement destination")
			return false, nil
		}
		waitHostSignal(t, source.reading)
		source.samples <- []int16{1, 2, 3}
		waitHostSignal(t, source.reading)
		runHostTask(t, tasks)
		if host.coordinator.core.Snapshot().Session.Phase != bridge.PhaseCapturing {
			t.Fatal("first PCM still waiting for ACK")
		}
		began := time.Now()
		testutil.NoError(t, host.coordinator.step(bridge.VoiceEnded(press)))
		t.Logf("release with ACK held %.3f ms", float64(time.Since(began))/float64(time.Millisecond))
		waitHostSignal(t, source.stopped)
		close(allowAck)
	} else {
		source.samples <- make([]int16, 320)
		runHostTask(t, tasks)
	}
	record, ok := host.audioSession.historyPresses.Load(token)
	if !ok {
		t.Fatal("session did not open a history workflow")
	}
	history := record.(*historyPress)
	wants := []string{"第一条草稿", "第二条草稿"}
	if quick {
		wants = nil
	}
	for _, want := range wants {
		// The Runtime's source-read buffer is 320 samples at this sample rate.
		blocks := 10

		for range blocks {
			select {
			case source.samples <- make([]int16, 320):
			case <-time.After(time.Second):
				t.Fatal("PCM was not consumed")
			}
		}
		select {
		case got := <-drafts:
			if got != want || history.middleSession().Projection().Draft != want {
				t.Fatal("draft did not reach the token-bound subtitle feed")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("subtitle did not arrive while the button was held")
		}
		if len(editor.inserted()) != 0 {
			t.Fatal("interim recognition wrote into the input target")
		}
	}
	if !quick {
		testutil.NoError(t, host.coordinator.step(bridge.VoiceEnded(press)))
	}
	runHostTask(t, tasks)
	waitHostSignal(t, serverDone)
	waitXiaomiRoute(t, route.Ready)
	partials := 2
	if quick {
		partials = 0
	}
	kind := "text"
	if empty {
		kind = "blank"
	}
	want := fmt.Sprintf("seed_subscribed=1 seed_partials=%d seed_partials_accepted=%d seed_final_kind=%s seed_final_bytes=%d", partials, partials, kind, len(final))
	if fields := history.recognitionTrace.fields(); !strings.Contains(fields, want) || strings.ContainsAny(fields, "草稿完整定") || strings.Contains(fields, "test-asr-key") {
		t.Fatal("missing or unsafe Seed metrics")
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	runHistoryJobForTest(t, host.historyJobs, store)
	row, err := store.Get(history.id)
	if empty {
		if upgrades.Load() != 1 || len(editor.inserted()) != 0 || err != nil || row.Transcript != "" || row.TranscriptState != dictationhistory.TranscriptUnavailable {
			t.Fatal("an empty final promoted a draft or retried")
		}
		return
	}
	if upgrades.Load() != 1 || !slices.Equal(editor.inserted(), []string{final}) {
		t.Fatalf("final delivery did not occur exactly once, audio error: %s", host.report.AudioError)
	}
	if err != nil || row.Transcript != final || row.TranscriptSource != dictationhistory.TranscriptSourceProvider ||
		row.ToolID != openAISpeechToolID {
		t.Fatal("history lost the exact provider transcript or provenance")
	}
}

func TestVolcASRSettingsProtectBothFields(t *testing.T) {
	cfg, _ := (volcasr.Config{}).Normalize()
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				a := appAppearance(dark, size)
				selection := cloudSpeechSelection{provider: seedProvider, seed: cfg}
				host := &shell{openAISpeechDraft: &openAISpeechSettingsDraft{original: selection, editing: selection}}
				tool := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", systemArtwork: "waveform",
					active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
				host.navigationSymbols = map[symbolKey]*ui.Bitmap{
					{name: "chevron.up.chevron.down", dark: dark, size: accessoryIconSize}: nil,
					{name: "waveform", dark: dark, size: settingsIconSize}:                 nil,
					{name: "app", dark: dark, size: settingsIconSize}:                      nil,
				}
				view := ui.NewTesterWith(func(c *ui.Context) {
					c.SetTheme(&a.theme)
					ui.Column(c).FillWidth().Padding(spaceSM).Gap(spaceSM).Children(func() { host.openAISpeechSettings(c, a, tool) })
				}, 300, 540, ui.TesterOptions{Dark: dark})
				for _, label := range []string{"Endpoint", "App ID", "Access Token"} {
					field, ok := view.AccessByRole(ui.RoleTextField, label)
					if !ok || field.Offscreen || field.Bounds.W <= 0 || field.Bounds.W > 300 {
						t.Fatalf("field %q is clipped or inaccessible: %+v", label, field)
					}
				}
				for _, label := range []string{"App ID", "Access Token"} {
					field, _ := view.AccessByRole(ui.RoleTextField, label)
					view.ClickAt(field.Bounds.X+field.Bounds.W/2, field.Bounds.Y+field.Bounds.H/2)
					view.Type("test-value")
					field, _ = view.AccessByRole(ui.RoleTextField, label)
					if strings.Contains(fmt.Sprint(field), "test-value") {
						t.Fatalf("credential appeared in accessibility snapshot for %s", label)
					}
				}
				if host.openAISpeechDraft.credentials != (volcasr.Credentials{AppID: "test-value", AccessToken: "test-value"}) {
					t.Fatal("both protected inputs must accept editing")
				}
				saveSettingsEvidence(t, fmt.Sprintf("volc-asr-dark-%t-size-%d", dark, size), view)
			})
		}
	}
}

func TestCloudSeedFailureMessages(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, ""},
		{errors.Join(context.Canceled, volcasr.ErrTransport), ""},
		{volcasr.ErrServer, "流式转写服务返回错误，请稍后重试"},
		{context.DeadlineExceeded, "转写超时，请稍后重试"},
	} {
		if got := openAISpeechFailureText(tc.err); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestCloudSeedFailureStages(t *testing.T) {
	for _, tc := range []struct {
		name, phase, message, result string
		status                       int
	}{
		{"blocked upgrade", "upgrade", "连接流式转写服务超时", "deadline", 0},
		{"authentication", "upgrade", "流式转写未授权", "seed_connect", 401},
		{"provider", "upgrade", "流式转写服务返回错误", "seed_connect", 503},
		{"blocked ACK", "init_ack", "流式转写初始化超时", "deadline", 101},
		{"blocked final", "final", "等待转写定稿超时", "deadline", 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				if tc.status == 0 {
					<-r.Context().Done()
					return
				}
				http.Error(w, "private response", tc.status)
			})
			if tc.status == 101 {
				handler = websocket.Handler(func(ws *websocket.Conn) {
					defer close(done)
					_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
					var frame []byte
					if err := websocket.Message.Receive(ws, &frame); err != nil {
						t.Error(err)
						return
					}
					if tc.phase == "final" {
						_ = websocket.Message.Send(ws, []byte{0x11, 0x91, 0x10, 0, 0, 0, 0, 1, 0, 0, 0, 0})
						if err := websocket.Message.Receive(ws, &frame); err != nil || len(frame) < 12 || frame[1] != 0x23 {
							t.Error("missing final audio")
							return
						}
					}
					if websocket.Message.Receive(ws, &frame) == nil {
						t.Error("unexpected audio")
					}
				})
			}
			srv := httptest.NewServer(handler)
			defer srv.Close()
			cfg := volcasr.Config{Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http") + "/private-path", AuthMode: volcasr.AuthAPIKey}
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			sink, err := volcasr.Open(ctx, cfg, volcasr.Credentials{APIKey: "private-token"})
			if sink != nil {
				defer sink.Close()
				if err = sink.TryWrite([]int16{1}); err == nil {
					err = sink.Drain(ctx)
				}
			}
			waitHostSignal(t, done)
			if err == nil {
				t.Fatal("expected failure")
			}
			wrapped := fmt.Errorf("private wrapper: %w", err)
			fields := seedTraceFields(wrapped)
			t.Log(fields)
			if !strings.Contains(fields, " seed_phase="+tc.phase+" ") ||
				!strings.Contains(fields, fmt.Sprintf(" seed_http_status=%d ", tc.status)) ||
				audioTraceResult(wrapped) != tc.result || strings.Contains(fields+err.Error(), "private") ||
				!strings.Contains(openAISpeechFailureText(wrapped), tc.message) {
				t.Fatalf("wrong failure classification: %v %s %s", err, audioTraceResult(wrapped), openAISpeechFailureText(wrapped))
			}
		})
	}
}
