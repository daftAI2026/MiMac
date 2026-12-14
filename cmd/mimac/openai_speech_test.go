// [INPUT] Batch provider configuration, fake requests and transcript targets.
// [OUTPUT] Batch transcription and owned-delivery regressions.
// [POS] Host batch cloud speech tests.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/devices"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

type speechTestSecrets map[string]string

func (s speechTestSecrets) Get(account string) (string, error) {
	if key, ok := s[account]; ok {
		return key, nil
	}
	return "", secretstore.ErrNotFound
}

func (s speechTestSecrets) Set(account, key string) error { s[account] = key; return nil }
func (s speechTestSecrets) Delete(account string) error   { delete(s, account); return nil }

func TestOpenAISpeechPluginIsOptIn(t *testing.T) {
	s := &shell{voiceToolsState: voiceToolsState{tools: builtInVoiceTools()}}
	var enabled []string
	s.restoreVoiceTools(toolPreferences{Version: 1, Current: appleSpeechToolID, Enabled: []string{appleSpeechToolID}},
		func(id string) error { enabled = append(enabled, id); return nil })
	if len(enabled) != 1 || s.currentVoiceTool != appleSpeechToolID {
		t.Fatal("restoring existing preferences enabled or selected a new voice tool")
	}
	for _, tool := range s.tools {
		if tool.id == openAISpeechToolID {
			if tool.kind != voiceRecognition || !s.voicePluginVisible(tool) || !voiceToolUsesDirectText(tool) ||
				tool.audioRouteFactory == nil || tool.discover == nil || tool.active || tool.voicePromptSuppressor != nil {
				t.Fatalf("unexpected plugin registration: %s", tool.id)
			}
			return
		}
	}
	t.Fatal("OpenAI-compatible plugin missing")
}

func TestOpenAISpeechConfigurationAndCredentialAreSeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openai-speech.json")
	secrets := speechTestSecrets{}
	c := openaispeech.Config{BaseURL: "http://127.0.0.1:8000/v1/", Model: "local-model", Language: "zh", Prompt: "合成词表", APIKey: "test-secret"}
	if err := saveOpenAISpeechConfig(path, c); err != nil {
		t.Fatal(err)
	}
	saved, err := readOpenAISpeechConfig(path)
	if err != nil || saved.APIKey != "" || saved.BaseURL != strings.TrimRight(c.BaseURL, "/") || saved.Model != c.Model || saved.Language != c.Language || saved.Prompt != c.Prompt {
		t.Fatalf("configuration failed to round-trip: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "test-secret") || strings.Contains(string(raw), "api_key") {
		t.Fatal("configuration leaked the credential")
	}
	if err := writeOpenAISpeechCredential(secrets, saved, c.APIKey); err != nil {
		t.Fatal(err)
	}
	if got, err := withProviderCredential(secrets, saved, customProvider); err != nil || got.APIKey != c.APIKey {
		t.Fatal("matching endpoint did not receive the credential")
	}
	saved.BaseURL += "/different"
	if got, err := withProviderCredential(secrets, saved, customProvider); err != nil || got.APIKey != "" {
		t.Fatal("different endpoint inherited the credential")
	}
	if err := writeOpenAISpeechCredential(secrets, c, ""); err != nil || len(secrets) != 0 {
		t.Fatal("credential was not cleared")
	}
	if err := os.WriteFile(path, []byte(`{"api_key":"unexpected"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOpenAISpeechConfig(path); err == nil || strings.Contains(err.Error(), "api_key") {
		t.Fatal("unexpected credential field was accepted or included in error")
	}
	defaultConfig, _ := (openaispeech.Config{}).Normalize()
	if _, err := withProviderCredential(secrets, defaultConfig, openAIProvider); !errors.Is(err, errOpenAISpeechKeyMissing) {
		t.Fatal("default remote endpoint was advertised ready with no credential")
	}
}

func TestOpenAISpeechRouteDeliversFinalAndSettlesHistory(t *testing.T) {
	for _, tc := range []struct {
		name            string
		provider        speechProvider
		noField, denied bool
	}{
		{name: "switched field", provider: openAIProvider},
		{name: "no writable field", provider: openAIProvider, noField: true},
		{name: "Scribe switched field", provider: elevenLabsProvider},
		{name: "Scribe rejected credentials", provider: elevenLabsProvider, denied: true},
		{name: "Qwen final and history", provider: qwenProvider},
		{name: "Fun-ASR final and history", provider: funASRProvider},
		{name: "Fun-ASR rejected credentials", provider: funASRProvider, denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const generation = 165
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				requests.Add(1)
				if tc.provider == elevenLabsProvider && (r.URL.Path != "/v1/speech-to-text" || r.Header.Get("xi-api-key") != "test-native-key") {
					t.Error("route did not use the configured Scribe protocol and credential")
				}
				if tc.provider.dashScope() && r.Header.Get("Authorization") != "Bearer test-native-key" {
					t.Error("route did not use the DashScope credential")
				}
				if tc.denied {
					http.Error(w, "test-native-key", http.StatusForbidden)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch tc.provider {
				case qwenProvider:
					fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"合成整句"}}]}`)
				case funASRProvider:
					fmt.Fprint(w, `{"output":{"text":"合成整句","sentence":{"sentence_end":true}}}`)
				default:
					fmt.Fprint(w, `{"text":"合成整句"}`)
				}
			}))
			defer srv.Close()
			cfg := tc.provider.batchConfig(openaispeech.Config{})
			cfg.BaseURL = srv.URL + "/v1"
			keys := speechTestSecrets{}
			compatible := openaispeech.Config{BaseURL: cfg.BaseURL}
			if err := writeOpenAISpeechCredential(keys, compatible, "test-compatible-key"); err != nil {
				t.Fatal(err)
			}
			selection := cloudSpeechSelection{provider: tc.provider, batch: cfg}
			if tc.provider.protocol != "" {
				if _, err := selection.open(t.Context(), keys); !errors.Is(err, errOpenAISpeechKeyMissing) {
					t.Fatal("native protocol reused a compatible credential at the same endpoint")
				}
				if err := writeOpenAISpeechCredential(keys, cfg, "test-native-key"); err != nil {
					t.Fatal(err)
				}
			}

			initial, final := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
			var focus transcriptTarget = initial
			route, err := newOpenAISpeechRoute(generation,
				func(context.Context, atvv.StreamKey) (audiosession.Source, error) { return newHostPCMSource(), nil },
				func() error { return nil },
				func(ctx context.Context) (localRecognizer, error) {
					return selection.open(ctx, keys)
				}, func() (transcriptTarget, error) {
					return &directTranscript{capture: func() (transcriptTarget, error) {
						if focus == nil {
							return nil, textoutput.ErrNoInsertionTarget
						}
						return focus, nil
					}}, nil
				}, openaispeech.DefaultTimeout)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = route.Close(context.Background()) })
			if err := route.Start(); err != nil {
				t.Fatal(err)
			}
			waitXiaomiRoute(t, route.Ready)
			if err := route.BeforeStart(t.Context()); err != nil {
				t.Fatal(err)
			}
			token := xiaomiRouteSessionToken(t, generation)
			r, err := route.Prepare(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Source.Close()
			defer r.Sink.Close()
			if err := r.Sink.(audiosession.SessionSink).StartSession(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := r.Sink.TryWrite([]int16{42}); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 0 || r.DrainTimeout <= openaispeech.DefaultTimeout {
				t.Fatal("route uploaded before release or failed to reserve the request budget")
			}
			focus = final
			if tc.noField {
				focus = nil
			}
			err = r.Sink.Drain(t.Context())
			if tc.denied {
				value, _, transcriptErr := r.Sink.(audiosession.TranscriptSink).Transcript()
				if !errors.Is(err, openaispeech.ErrUnauthorized) || !errors.Is(transcriptErr, openaispeech.ErrUnauthorized) ||
					value != "" || requests.Load() != 1 || len(final.inserted()) != 0 {
					t.Fatal("authorization failure produced a transcript, leaked a response, or retried")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			value, ok, err := r.Sink.(audiosession.TranscriptSink).Transcript()
			if err != nil || !ok || value != "合成整句" || requests.Load() != 1 {
				t.Fatalf("transcription = %q, %v, %v", value, ok, err)
			}
			s := &shell{}
			s.preferencesState.value = defaultHostPreferences()
			s.historyJobs = newHistoryJobQueue()
			s.audioPost = func(f func()) { f() }
			p := s.beginHistoryPress(token)
			receipt := audiosession.Completion{Event: bridge.SourceDrained(token), SourceFinished: true,
				Transcript: &audiosession.Transcript{Token: token, Text: value}}
			delivery, err := s.finishDictationOutput(token, p, receipt, func(token bridge.SessionToken, text string) (bool, error) {
				return false, route.DeliverTranscript(token, text)
			})
			if err != nil || len(initial.inserted()) != 0 {
				t.Fatalf("delivery=%v, err=%v, initial=%v", delivery, err, initial.inserted())
			}
			if focus == nil {
				if delivery != dictationAvailableToCopy || s.uninsertedDictation != value {
					t.Fatal("missing menu copy fallback")
				}
			} else if delivery != dictationInserted || len(final.inserted()) != 1 || final.inserted()[0] != value {
				t.Fatal("the final field did not receive exactly one transcript")
			}
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			runHistoryJobForTest(t, s.historyJobs, store)
			row, err := store.Get(p.id)
			if err != nil || row.Transcript != value {
				t.Fatalf("history = %+v, %v", row, err)
			}
		})
	}
}

type voiceOverlayOutcomeSpy struct {
	fakeVoiceOverlay
	outcomes int
}

func (v *voiceOverlayOutcomeSpy) finish(bridge.SessionToken, bool, time.Time) {
	v.outcomes++
}

func TestOpenAISpeechNextHeldPressCancelsUploadAndPromotes(t *testing.T) {
	requested, disconnected := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(requested)
		<-r.Context().Done()
		close(disconnected)
	}))
	defer srv.Close()
	client, err := openaispeech.NewClient(openaispeech.Config{BaseURL: srv.URL, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int32
	host, tasks, source, _, delivered := newTranscriptAudioHost(t, nil, func(r *audiosession.Resources) {
		if opens.Add(1) == 1 {
			r.Sink = client.NewSink()
		} else {
			r.Source, r.Sink = newHostPCMSource(), client.NewSink()
		}
	})
	host.currentVoiceTool, host.audioSession.toolID = openAISpeechToolID, openAISpeechToolID
	overlay := &voiceOverlayOutcomeSpy{}
	host.voiceOverlay.view = overlay
	d := host.coordinator
	d.voiceButton = "voice"
	ready := true
	d.resolveLocalVoice = func() (bridge.Binding, bool, error) {
		if !ready {
			return bridge.Binding{}, true, errAudioSessionResourcesNotReady
		}
		return bridge.NewAudioBinding(), true, nil
	}
	first, initial := beginTranscriptAudioSession(t, host)
	d.voiceDeferralIdentity = func() (deferredAudioRouteIdentity, bool) {
		return deferredAudioRouteIdentity{generation: first.Device().Generation(), toolID: openAISpeechToolID}, true
	}
	d.cancelDrainingVoice = host.cancelDrainingCloudSpeech
	runHostTask(t, tasks)
	waitHostSignal(t, source.reading)
	if err := d.step(bridge.VoiceEnded(first)); err != nil {
		t.Fatal(err)
	}
	waitHostSignal(t, requested)
	second, err := bridge.NewPressToken(first.Device(), first.PhysicalButtonID(), 2)
	if err != nil {
		t.Fatal(err)
	}
	ready = false
	acceptVoiceAudioEdge(t, d, first.Device(), second, devices.EdgeDown)
	if snapshot := d.core.Snapshot(); !snapshot.HasDeferredVoice || snapshot.DeferredVoice != second || snapshot.DeferredVoiceReady {
		t.Fatalf("next press was not reserved: %+v", snapshot)
	}
	waitHostSignal(t, disconnected)
	runHostTask(t, tasks)
	if overlay.outcomes != 0 {
		t.Fatal("replaced transcription produced a terminal HUD outcome")
	}
	if snapshot := d.core.Snapshot(); snapshot.HasSession || !snapshot.HasDeferredVoice || opens.Load() != 1 {
		t.Fatalf("the held press started before the replacement route was ready: %+v", snapshot)
	}
	ready = true
	if !d.resumeDeferredVoice() {
		t.Fatal("route readiness did not promote the next held press")
	}
	runHostTask(t, tasks)
	snapshot := d.core.Snapshot()
	if !snapshot.HasSession || snapshot.HasDeferredVoice || snapshot.Session.Press != second || snapshot.Session.Token == initial ||
		host.report.AudioError != "" || len(delivered.entries()) != 0 || opens.Load() != 2 {
		t.Fatalf("new press did not replace the canceled transcriber: %+v, report=%s", snapshot, host.report.AudioError)
	}
}

func TestOpenAISpeechSettingsUsesProtectedCredentialFieldAtEachTextSize(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark %t, size %d", dark, size), func(t *testing.T) {
				cfg, _ := (openaispeech.Config{}).Normalize()
				selection := cloudSpeechSelection{provider: openAIProvider, batch: cfg}
				s := &shell{openAISpeechDraft: &openAISpeechSettingsDraft{original: selection, editing: selection}}
				tool := &voiceTool{id: openAISpeechToolID, active: true, snapshot: voicetools.Snapshot{Source: openAISpeechKeySaved}}
				a := appAppearance(dark, size)
				s.navigationSymbols = map[symbolKey]*ui.Bitmap{{name: "chevron.up.chevron.down", dark: dark, size: accessoryIconSize}: nil}
				view := ui.NewTester(func(c *ui.Context) {
					ui.Column(c).FillWidth().Padding(spaceSM).Gap(spaceSM).Children(func() {
						s.openAISpeechSettings(c, a, tool)
					})
				}, 320, 560)
				if err := view.Click("选择识别模型"); err != nil {
					t.Fatal(err)
				}
				if err := view.ChooseMenuItem("自定义"); err != nil {
					t.Fatal(err)
				}
				for _, label := range []string{"接口地址", "模型", "语言", "API 密钥"} {
					field, ok := view.AccessByRole(ui.RoleTextField, label)
					if !ok || field.Offscreen || field.Bounds.W <= 0 || field.Bounds.W > 320 {
						t.Fatalf("field %q is clipped or inaccessible: %+v", label, field)
					}
				}
				field, _ := view.AccessByRole(ui.RoleTextField, "API 密钥")
				view.ClickAt(field.Bounds.X+field.Bounds.W/2, field.Bounds.Y+field.Bounds.H/2)
				view.Type("synthetic-ui-key")
				key, ok := view.AccessByRole(ui.RoleTextField, "API 密钥")
				if !ok || !key.Password || key.Value != "" || view.HasText("synthetic-ui-key") || s.openAISpeechDraft.key != "synthetic-ui-key" {
					t.Fatal("API key field failed to edit or exposed its contents")
				}
				s.clearOpenAISpeechDraft()
				if s.openAISpeechDraft != nil {
					t.Fatal("closed form retained the credential draft")
				}
			})
		}
	}
}

func TestOpenAISpeechFallbackUsesExistingProviderProtocol(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer f.Close()
		wav, err := io.ReadAll(f)
		if err != nil || len(wav) != 48 || string(wav[44:]) != "\x02\x00\xfe\xff" || r.FormValue("model") != "configured-model" {
			t.Errorf("expected complete PCM and configured model, bytes=%d err=%v", len(wav), err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"text":"允许的故障恢复"}`)
	}))
	defer server.Close()
	cfg := openaispeech.Config{BaseURL: server.URL + "/v1", Model: "configured-model", UseForDictationFallback: true}
	path := filepath.Join(t.TempDir(), openAISpeechSettingsFilename)
	if err := saveOpenAISpeechConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	cfg, err := readOpenAISpeechConfig(path)
	if err != nil || !cfg.UseForDictationFallback {
		t.Fatalf("saved fallback preference = %t, err=%v", cfg.UseForDictationFallback, err)
	}
	final, err := transcribeWithOpenAISpeech(context.Background(), speechTestSecrets{}, cloudSpeechSelection{provider: customProvider, batch: cfg}, []int16{2, -2})
	if err != nil || final.text != "允许的故障恢复" || requests.Load() != 1 {
		t.Fatalf("fallback text=%q err=%v requests=%d", final.text, err, requests.Load())
	}
}
