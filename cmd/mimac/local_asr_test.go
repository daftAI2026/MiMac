package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

func TestLocalASRRouteStreamsToWorkflowAndDeliversOneFinal(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the external worker fixture")
	}
	script, err := filepath.Abs("../../internal/adapters/localasr/testdata/worker.py")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	dir := filepath.Join(root, "fixture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(root, "pid")
	data, err := json.Marshal(localasr.Manifest{
		ID: "fixture", DisplayName: "离线模型夹具", Transport: "stdio_jsonl", Streaming: true,
		Command: python, Args: []string{script, "clean", pidFile}, SampleRate: 16000,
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
	if !s.directTextVoiceSelected() || !tool.snapshot.Streaming {
		t.Fatalf("streaming local tool not ready: %+v", tool.snapshot)
	}

	s.preferencesState.value.KeepDictationText = true
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(fn func()) { fn() }
	s.voiceOverlay.interim.SetEnabled(true)
	const generation = 1
	token := xiaomiRouteSessionToken(t, generation)
	history := s.beginHistoryPress(token)
	target := &transcriptTargetTestStub{}
	draft := make(chan string, 1)
	route, err := newLocalASRRoute(audioRouteConfig{
		Generation: generation, AppPath: tool.snapshot.AppPath,
		PartialsEnabled: s.voiceOverlay.interim.PartialsEnabled,
		OnPartial: func(token bridge.SessionToken, stable, tentative string) bool {
			accepted := s.voiceOverlay.interim.publishProvider(token, stable, tentative)
			if accepted {
				draft <- tentative
			}
			return accepted
		},
	}, func(context.Context, atvv.StreamKey) (audiosession.Source, error) {
		return &appleRouteTestPCMSource{hostPCMSource: newHostPCMSource()}, nil
	}, func() error { return nil }, func() (transcriptTarget, error) { return target, nil })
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
	waitAppleRouteReady(t, route)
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
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worker started while idle: %v", err)
	}
	if err := resources.Sink.(audiosession.SessionSink).StartSession(ctx); err != nil {
		t.Fatal(err)
	}
	pcm := make([]int16, 16000)
	for i := range pcm {
		pcm[i] = int16(i - 8000)
	}
	if err := resources.Sink.TryWrite(pcm[:8000]); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-draft:
		if got != "离线草稿" || history.middleSession().Projection().Draft != got || len(target.inserted()) != 0 {
			t.Fatalf("draft %q did not stay in the middle layer", got)
		}
	case <-ctx.Done():
		t.Fatal("missing live draft")
	}
	if err := resources.Sink.TryWrite(pcm[8000:]); err != nil {
		t.Fatal(err)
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
	if second != dictationNoDelivery || err != nil || !slices.Equal(target.inserted(), []string{final}) {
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
