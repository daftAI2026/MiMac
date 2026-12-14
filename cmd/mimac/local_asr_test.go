package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/pluginrt"
	"mimac.local/mimac/internal/voicetools"
)

func TestLocalASRRouteUsesStandardHTTPAndDeliversOneFinal(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" || r.FormValue("model") != "fixture" {
			t.Errorf("unexpected transcription request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		wav, err := io.ReadAll(file)
		if err != nil || len(wav) != 32044 {
			t.Errorf("received %d WAV bytes: %v", len(wav), err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"离线定稿"}`)
	}))
	defer server.Close()
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	dir := filepath.Join(root, "fixture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(localasr.Manifest{
		ID: "fixture", DisplayName: "离线模型夹具", Transport: "local_http",
		Endpoint: server.URL + "/v1/audio/transcriptions", SampleRate: 16000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s := &shell{}
	registered := slices.ContainsFunc(s.voiceToolManifests(), func(manifest pluginrt.Manifest) bool { return manifest.ID == localASRToolID })
	s.currentVoiceTool = localASRToolID
	tool := s.selectedVoiceTool()
	if !registered || tool == nil || tool.active || !tool.directText {
		t.Fatalf("local tool must be registered and opt-in: %+v", tool)
	}
	tool.active = true
	tool.snapshot = tool.discover(ctx, voicetools.Locator{})
	if !s.directTextVoiceSelected() {
		t.Fatalf("local tool not ready: %+v", tool.snapshot)
	}

	s.preferencesState.value.KeepDictationText = true
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(fn func()) { fn() }
	s.voiceOverlay.interim.SetEnabled(true)
	const generation = 1
	token := xiaomiRouteSessionToken(t, generation)
	history := s.beginHistoryPress(token)
	target := &transcriptTargetTestStub{}
	route, err := newLocalASRRoute(ctx, audioRouteConfig{
		Generation: generation, AppPath: tool.snapshot.AppPath,
	}, func(context.Context, atvv.StreamKey) (audiosession.Source, error) {
		return &appleRouteTestPCMSource{hostPCMSource: newHostPCMSource()}, nil
	}, func() error { return nil }, func() (transcriptTarget, error) { return target, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if err := route.Close(closeCtx); err != nil {
			t.Error(err)
		}
	}()
	if err := route.Start(); err != nil {
		t.Fatal(err)
	}
	readyDeadline := time.NewTimer(3 * time.Second)
	defer readyDeadline.Stop()
	for !route.Ready() {
		select {
		case <-route.Changes():
		case <-readyDeadline.C:
			t.Fatal("timed out waiting for local ASR route readiness")
		}
	}
	if err := route.BeforeStart(ctx); err != nil {
		t.Fatal(err)
	}
	resources, err := route.Prepare(ctx, token)
	if resources.Source != nil {
		defer resources.Source.Close()
	}
	if resources.Sink != nil {
		defer resources.Sink.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := resources.Sink.(audiosession.SessionSink).StartSession(ctx); err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, 16000)
	for i := range pcm {
		pcm[i] = int16(i - 8000)
	}
	if err := resources.Sink.TryWrite(pcm); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || len(target.inserted()) != 0 {
		t.Fatal("local service or editor used during capture")
	}
	if err := resources.Sink.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	final, present, err := resources.Sink.(audiosession.TranscriptSink).Transcript()
	if !present || err != nil || final != "离线定稿" {
		t.Fatalf("final = %q, present=%v, err=%v", final, present, err)
	}
	completion := audiosession.Completion{Event: bridge.SourceDrained(token), Transcript: &audiosession.Transcript{Token: token, Text: final}}
	first, err := s.finishDictationOutput(token, history, completion, route.DeliverTranscript)
	if first != dictationInserted || err != nil {
		t.Fatalf("Layer 4 receipt = %v, %v", first, err)
	}
	second, err := s.finishDictationOutput(token, history, completion, route.DeliverTranscript)
	if second != dictationNoDelivery || requests.Load() != 1 || err != nil || !slices.Equal(target.inserted(), []string{final}) {
		t.Fatalf("duplicate Layer 4 delivery: %v, %v, %v", second, err, target.inserted())
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	rows, err := store.List()
	if err != nil || len(rows) != 1 || rows[0].Transcript != final ||
		rows[0].TranscriptPluginID != "localasr/fixture" || rows[0].TranscriptRecognizer != tool.snapshot.Source {
		t.Fatalf("history = %+v, %v", rows, err)
	}
}

func TestLocalASRIdleReclaimFencesQueuedWarmup(t *testing.T) {
	warmContext, cancelWarmup := context.WithCancel(t.Context())
	defer cancelWarmup()
	runtime := localasr.NewRuntime(t.TempDir(), nil)
	defer runtime.Close()
	route := &localASRDirectRoute{runtime: runtime, warmContext: warmContext, cancelWarmup: cancelWarmup}
	route.ReclaimIdle()
	if warmContext.Err() != context.Canceled {
		t.Fatal("idle reclaim left a queued warmup eligible to start")
	}
}
