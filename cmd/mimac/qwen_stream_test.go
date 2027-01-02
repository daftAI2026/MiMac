package main

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/qwenlive"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/testutil"
)

func TestQwenLiveCatalogRoundTripAndRoute(t *testing.T) {
	for _, p := range []speechProvider{qwenLiveProvider, qwenRealtimeProvider} {
		for _, model := range p.models() {
			t.Run(model.id, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, cloudSpeechSettingsFilename)
				batch := qwenProvider.batchConfig(openaispeech.Config{})
				batch.BaseURL = "https://fixture.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1"
				batch.UseForDictationFallback = true
				settings := cloudSpeechSettings{Provider: qwenProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: batch}}
				selected, err := settings.selection(dir, qwenProvider)
				testutil.NoError(t, err)
				draft := &openAISpeechSettingsDraft{path: path, settings: settings, original: selected, editing: selected, key: "batch-credential"}
				host := &shell{openAISpeechDraft: draft}
				host.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", size: accessoryIconSize}: nil}
				tool := &voiceTool{id: openAISpeechToolID, active: true}
				view := ui.NewTester(func(c *ui.Context) { host.openAISpeechSettings(c, appAppearance(false, 0), tool) }, 460, 780)
				testutil.NoError(t, view.Click("选择识别模型"))
				testutil.NoError(t, view.ChooseMenuItem(model.label))
				cfg := draft.editing.batch
				if draft.editing.provider != p || cfg.Model != model.id || cfg.Protocol != p.protocol || draft.key != "" || cfg.UseForDictationFallback ||
					cfg.BaseURL != strings.Replace(p.endpoint, "dashscope.aliyuncs.com", "fixture.ap-southeast-1.maas.aliyuncs.com", 1) || !view.HasText("边说边出字") || view.HasText("松键后转写") {
					t.Fatalf("wrong live selection or credential scope: %s %s %v", cfg.Model, cfg.BaseURL, view.Texts())
				}
				draft.key = "unique-live-fixture-key"
				next, sel, account, value, err := draft.prepareSave()
				testutil.NoError(t, err)
				if account == openAISpeechAccount(selected.batch) {
					t.Fatal("batch account reused")
				}
				keys := speechTestSecrets{}
				testutil.NoError(t, saveCloudSpeechConfiguration(path, next, keys, account, value))
				raw, err := os.ReadFile(path)
				testutil.NoError(t, err)
				if strings.Contains(string(raw), value) {
					t.Fatal("saved credential in cleartext settings")
				}
				saved, err := loadCloudSpeechSettings(path)
				testutil.NoError(t, err)
				opened, err := saved.selection(dir, saved.provider())
				testutil.NoError(t, err)
				if opened != sel || opened.modelLabels().full != model.label || opened.provider.vendor() != qwenProvider {
					t.Fatal("reopen lost protocol or model")
				}
				if fb, ok := saved.fallbackSelection(dir); !ok || fb.provider != qwenProvider {
					t.Fatal("existing recorded destination changed")
				}
				inv := cloudInventory(dir, saved, keys, nil)
				if !slices.Equal(inv.configured, []speechProvider{p}) || len(inv.recorded) != 0 {
					t.Fatal("live stream is missing or advertised for saved recordings")
				}
				if _, err := setCloudSpeechFallbackProvider(path, p.key); err == nil {
					t.Fatal("live stream accepted as automatic recording fallback")
				}
				if _, err := openaispeech.NewClient(opened.batch); !errors.Is(err, openaispeech.ErrInvalidConfig) {
					t.Fatal("stream accepted by HTTP transport")
				}
				tool.setCloudSpeechProvider(p)
				if ok, _ := voiceToolLiveTextSetting(tool); !ok {
					t.Fatal("streaming captions disabled")
				}
				route, err := cloudRecognition(audioRouteConfig{recognitionConfig: recognitionConfig{cloud: opened}, PartialsEnabled: func() bool { return true }}, func() (transcriptTarget, error) { return nil, nil })
				testutil.NoError(t, err)
				if !route.readyOnPCM || route.openTimeout != qwenlive.OpenTimeout || route.partialsEnabled == nil || !route.partialsEnabled() || route.openWithVocabulary == nil || route.batchPieces || route.earlyPieces {
					t.Fatal("wrong live route")
				}
				tool.setCloudSpeechProvider(qwenProvider)
				if ok, _ := voiceToolLiveTextSetting(tool); ok {
					t.Fatal("batch inherited realtime support")
				}
			})
		}
	}
}

func TestQwenLiveHotwordsRequirePerTermConsentAndRevokeDuringOpen(t *testing.T) {
	s, a := vocabularySettingsTestShell("qwen3-asr-0-6b")
	s.vocabulary = p0Vocabulary(t, true)
	h := s.vocabulary
	doc, err := h.snapshot()
	testutil.NoError(t, err)
	testutil.NoError(t, addPersonalHotword(&doc, "MiMac"))
	testutil.NoError(t, h.save(doc))
	original := h.current.Load()
	posts := installVocabularyTestDispatcher(s)
	view := ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 720, 860)
	s.openSettingsModal(vocabularyModalID)
	waitVocabularyTestPost(t, posts)
	view.Frame()
	if !view.HasText("允许发至百炼北京") || !view.HasText("启用") {
		t.Fatal("hotword permissions missing column names")
	}
	for _, label := range []string{"启用热词：MiMac", "允许百炼北京实时识别使用：MiMac"} {
		if _, ok := view.AccessByRole(ui.RoleCheckBox, label); !ok {
			t.Errorf("expected a checkable permission: %s", label)
		}
	}
	testutil.NoError(t, view.Click("允许百炼北京实时识别使用：MiMac"))
	if len(original.words(qwenLiveProvider.key)) != 0 {
		t.Fatal("unsaved term was disclosed")
	}
	testutil.NoError(t, view.Click("保存"))
	waitVocabularyTestPost(t, posts)
	current := h.current.Load()
	ctx, words := current.beginSend(t.Context(), qwenLiveProvider.key)
	if !slices.Equal(words, []string{"MiMac"}) || len(original.words(qwenLiveProvider.key)) != 0 {
		t.Fatal("press isolation or provider authorization failed")
	}
	cfg := qwenLiveProvider.batchConfig(openaispeech.Config{})
	if !qwenHotwordTarget(cfg) || qwenHotwordTarget(qwenRealtimeProvider.batchConfig(openaispeech.Config{})) {
		t.Fatal("wrong preset policy")
	}
	cfg.BaseURL = qwenLiveProvider.dashScopeEndpoint(dashScopeSingapore)
	if qwenHotwordTarget(cfg) {
		t.Fatal("authorization migrated to a different region")
	}
	cfg.BaseURL = "wss://unrelated.invalid/api-ws/v1/inference"
	if qwenHotwordTarget(cfg) {
		t.Fatal("authorization migrated to a custom gateway")
	}
	doc, err = h.snapshot()
	testutil.NoError(t, err)
	doc.Entries[len(doc.Entries)-1].Cloud = nil
	testutil.NoError(t, h.save(doc))
	if !errors.Is(ctx.Err(), context.Canceled) || len(current.words(qwenLiveProvider.key)) > 0 {
		t.Fatal("revocation did not cancel pending send")
	}
}

// A single connection must be receiving while the writer is still open.
// The server cannot return the last sentence until it sees finish-task.
func TestQwenLiveDuplexPartialBeforeReleaseAndOneDelivery(t *testing.T) {
	for _, p := range []speechProvider{qwenLiveProvider, qwenRealtimeProvider} {
		for _, model := range p.models() {
			t.Run(model.id, func(t *testing.T) { runQwenLiveKeyboard(t, p, model.id) })
		}
	}
}

func runQwenLiveKeyboard(t *testing.T, p speechProvider, model string) {
	want := markedPCM(3553)
	gotPCM := make(chan []int16, 1)
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(6 * time.Second))
		var taskID string
		realtime := p == qwenRealtimeProvider
		send := func(body any) {
			if err := websocket.JSON.Send(ws, body); err != nil {
				t.Error(err)
			}
		}
		recv := func(v any) bool {
			if err := websocket.JSON.Receive(ws, v); err != nil {
				t.Error(err)
				return false
			}
			return true
		}
		event := func(name string, number int, text string, end bool) {
			msg := map[string]any{"header": map[string]any{"task_id": taskID, "event": name}}
			if number > 0 {
				msg["payload"] = map[string]any{"output": map[string]any{"sentence": map[string]any{"sentence_id": number, "text": text, "sentence_end": end}}}
			}
			send(msg)
		}
		if realtime {
			if ws.Request().URL.Query().Get("model") != model {
				t.Error("missing realtime model")
				return
			}
			send(map[string]string{"type": "session.created"})
			var init struct{ Type string }
			if !recv(&init) || init.Type != "session.update" {
				t.Error("missing session update")
				return
			}
			send(map[string]string{"type": "session.updated"})
		} else {
			var start struct {
				Header struct {
					Task   string `json:"task_id"`
					Action string
				}
				Payload struct {
					Model      string
					Parameters map[string]any
				}
			}
			if !recv(&start) || start.Header.Action != "run-task" || start.Header.Task == "" || start.Payload.Model != model || start.Payload.Parameters["vocabulary"] != nil {
				t.Error("invalid start or unauthorized vocabulary")
				return
			}
			taskID = start.Header.Task
			event("task-started", 0, "", false)
		}
		var samples []int16
		for {
			var frame []byte
			if realtime {
				var msg struct {
					Type  string
					Audio []byte
				}
				if !recv(&msg) {
					return
				}
				if msg.Type == "session.finish" {
					break
				}
				if msg.Type != "input_audio_buffer.append" {
					t.Error("unexpected manual commit")
					return
				}
				frame = msg.Audio
			} else {
				if err := websocket.Message.Receive(ws, &frame); err != nil {
					t.Error(err)
					return
				}
				if bytes.Contains(frame, []byte("finish-task")) {
					break
				}
			}
			if len(samples) == 0 {
				if realtime {
					send(map[string]string{"type": "conversation.item.input_audio_transcription.text", "item_id": "a", "text": "第", "stash": "一"})
					send(map[string]string{"type": "conversation.item.input_audio_transcription.completed", "item_id": "a", "transcript": "第一句。"})
					send(map[string]string{"type": "conversation.item.input_audio_transcription.text", "item_id": "b", "text": "", "stash": "尾"})
				} else {
					event("result-generated", 1, "第一", false)
					event("result-generated", 1, "第一句。", true)
					event("result-generated", 2, "尾", false)
				}
			}
			samples = append(samples, decodeSamples(frame)...)
		}
		gotPCM <- samples
		if realtime {
			send(map[string]string{"type": "conversation.item.input_audio_transcription.completed", "item_id": "b", "transcript": "尾字。"})
			send(map[string]string{"type": "session.finished"})
		} else {
			event("result-generated", 2, "尾字。", true)
			event("task-finished", 0, "", false)
		}
	}))
	defer srv.Close()
	cfg := p.batchConfig(openaispeech.Config{})
	endpoint, _ := url.Parse(cfg.BaseURL)
	cfg.BaseURL = "ws" + strings.TrimPrefix(srv.URL, "http") + endpoint.Path
	cfg.Model = model
	sel := cloudSpeechSelection{provider: p, batch: cfg}
	keys := speechTestSecrets{openAISpeechAccount(cfg): "fixture-api-key"}
	tool := &voiceTool{id: openAISpeechToolID, recognitionConfig: recognitionConfig{cloud: sel}}
	tool.setCloudSpeechProvider(p)
	f := newMicFixture(t, tool)
	route := f.configureKeyboard(t).(*directRecognitionRoute)
	frozen := f.route.identity.cloud
	route.open = func(ctx context.Context) (localRecognizer, error) { return frozen.open(ctx, keys) }
	got := make(chan string, 12)
	route.partialsEnabled = func() bool { return true }
	route.onPartial = func(id bridge.SessionToken, stable, tentative string) bool {
		if !f.voiceOverlay.interim.publishProvider(id, stable, tentative) {
			return false
		}
		got <- stable + tentative
		return true
	}
	f.connectRemote(t, 12)
	f.begin(t)
	f.feed(want[:3200])
	runHostTask(t, f.tasks)
	wait := time.NewTimer(3 * time.Second)
	defer wait.Stop()
	var previews []string
	for !slices.Contains(previews, "第一句。尾") {
		select {
		case s := <-got:
			previews = append(previews, s)
		case <-wait.C:
			t.Fatalf("no cross-sentence caption during press: %q", previews)
		}
	}
	if !slices.Contains(previews, "第一") || len(f.editor.inserted()) != 0 {
		t.Fatalf("partial delivery: %q", previews)
	}
	f.feed(want[3200:])
	f.keyboardEdge(t, keyboard.Up, 300)
	f.settle(t, "第一句。尾字。")
	select {
	case pcm := <-gotPCM:
		if !slices.Equal(pcm, want) {
			t.Fatalf("incomplete PCM: %d/%d", len(pcm), len(want))
		}
	case <-time.After(time.Second):
		t.Fatal("missing audio receipt")
	}
}

func TestQwenLiveCannotUseWrongProtocolOrProbeARecording(t *testing.T) {
	for _, p := range []speechProvider{qwenLiveProvider, qwenRealtimeProvider} {
		cfg := p.batchConfig(openaispeech.Config{})
		invalid := cfg
		invalid.Model = qwenlive.RealtimeModel
		if p == qwenRealtimeProvider {
			invalid.Model = qwenlive.DefaultModel
		}
		if _, err := invalid.Normalize(); !errors.Is(err, openaispeech.ErrInvalidConfig) {
			t.Fatalf("mismatched model %v", err)
		}
		for _, address := range []string{"https://dashscope.aliyuncs.com", "ws://dashscope.aliyuncs.com/api-ws/v1/inference", "wss://secret@api.example.com", "wss://api.example.com/?model=a"} {
			invalid = cfg
			invalid.BaseURL = address
			if _, err := invalid.Normalize(); !errors.Is(err, openaispeech.ErrInvalidConfig) {
				t.Fatalf("bad live endpoint accepted: %v", err)
			}
		}
		cfg.UseForDictationFallback = true
		if _, err := cfg.Normalize(); !errors.Is(err, openaispeech.ErrInvalidConfig) {
			t.Fatal("saved audio upload allowed")
		}
	}
	var requestCount atomic.Int32
	probeDone := make(chan struct{}, 1)
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer ws.Close()
		requestCount.Add(1)
		defer func() { probeDone <- struct{}{} }()
		if ws.Request().URL.Query().Get("model") != qwenlive.RealtimeModel || ws.Request().Header.Get("Authorization") != "Bearer probe-secret" {
			t.Error("probe lost current draft")
		}
		_ = ws.SetReadDeadline(time.Now().Add(time.Second))
		var raw []byte
		if err := websocket.Message.Receive(ws, &raw); err == nil {
			t.Error("connection probe sent application data")
		}
	}))
	defer server.Close()
	cfg := qwenRealtimeProvider.batchConfig(openaispeech.Config{})
	cfg.BaseURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/api-ws/v1/realtime"
	sel := cloudSpeechSelection{provider: qwenRealtimeProvider, batch: cfg}
	testutil.NoError(t, runCloudSpeechProbe(t.Context(), sel, "probe-secret"))
	select {
	case <-probeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("probe socket was not closed")
	}
	privacy.SetDefaultPolicy(func() privacy.EgressPolicy { return privacy.EgressPolicy{StrictLocalOnly: true} })
	defer privacy.SetDefaultPolicy(nil)
	if err := runCloudSpeechProbe(t.Context(), sel, "probe-secret"); !errors.Is(err, privacy.ErrLocalOnlyBlocked) {
		t.Fatalf("probe in local mode: %v", err)
	}
	if _, err := sel.open(t.Context(), nil); !errors.Is(err, privacy.ErrLocalOnlyBlocked) {
		t.Fatalf("stream in local mode: %v", err)
	}
	if requestCount.Load() != 1 {
		t.Fatalf("unexpected probe or upload count %d", requestCount.Load())
	}
}
