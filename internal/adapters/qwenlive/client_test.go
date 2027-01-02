package qwenlive

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/voicetools"
)

func TestProbeOnlyChecksAuthenticatedWebSocketUpgrade(t *testing.T) {
	serverDone := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(serverDone)
		defer ws.Close()
		_ = ws.SetReadDeadline(time.Now().Add(time.Second))
		if got := ws.Request().Header.Get("Authorization"); got != "Bearer probe-key" {
			t.Errorf("Authorization = %q", got)
		}
		var event map[string]any
		if err := websocket.JSON.Receive(ws, &event); err == nil {
			t.Errorf("probe sent application event: %#v", event)
		}
	}))
	defer server.Close()
	client := testClient()
	if err := client.Probe(t.Context(), Config{Endpoint: localEndpoint(server.URL)}, Credentials{APIKey: "probe-key"}); err != nil {
		t.Fatal(err)
	}
	<-serverDone
}

func TestProbeRejectsRedirectWithoutForwardingAuthorization(t *testing.T) {
	var redirectedRequests atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectedRequests.Add(1)
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	defer destination.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer probe-key" {
			t.Errorf("configured-origin Authorization = %q", got)
		}
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	err := testClient().Probe(t.Context(), Config{Endpoint: localEndpoint(redirect.URL)}, Credentials{APIKey: "probe-key"})
	if !errors.Is(err, voicetools.ErrProbeEndpoint) {
		t.Fatalf("Probe() = %v, want endpoint classification", err)
	}
	if got := redirectedRequests.Load(); got != 0 {
		t.Fatalf("redirect destination received %d requests", got)
	}
}

func TestProbeClassifiesLocalConfigurationAndPolicyFailures(t *testing.T) {
	if err := testClient().Probe(t.Context(), Config{Endpoint: "https://example.com"}, Credentials{APIKey: "probe-key"}); !errors.Is(err, voicetools.ErrProbeEndpoint) {
		t.Fatalf("invalid endpoint Probe() = %v", err)
	}
	if err := testClient().Probe(t.Context(), Config{}, Credentials{}); !errors.Is(err, voicetools.ErrProbeAuthentication) {
		t.Fatalf("missing credential Probe() = %v", err)
	}
	blocked := &Client{Policy: func() privacy.EgressPolicy {
		return privacy.EgressPolicy{StrictLocalOnly: true, AllowCatalogProbe: true}
	}}
	if err := blocked.Probe(t.Context(), Config{}, Credentials{APIKey: "probe-key"}); !errors.Is(err, privacy.ErrLocalOnlyBlocked) {
		t.Fatalf("denied Probe() = %v", err)
	}
}

func TestOpenCancellationDuringStartAckIsPromptAndSendsNoAudio(t *testing.T) {
	gotStart := make(chan struct{})
	serverDone := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(serverDone)
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
		var request map[string]any
		if err := websocket.JSON.Receive(ws, &request); err != nil {
			t.Errorf("read run-task: %v", err)
			return
		}
		close(gotStart)
		var unexpected []byte
		if err := websocket.Message.Receive(ws, &unexpected); err == nil {
			t.Errorf("received unexpected post-start frame %q", unexpected)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	client := testClient()
	go func() {
		_, err := client.Open(ctx, Config{Endpoint: localEndpoint(server.URL), Hotwords: []string{"secret phrase"}}, Credentials{APIKey: "fixture-key"})
		result <- err
	}()
	<-gotStart
	started := time.Now()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Open() = %v, want canceled", err)
		}
		if time.Since(started) > 500*time.Millisecond {
			t.Fatalf("Open cancellation took %s", time.Since(started))
		}
	case <-time.After(time.Second):
		t.Fatal("Open did not stop after cancellation")
	}
	<-serverDone
}

func TestRealtimeOpenUsesModelQueryAndSharedSinkLifecycle(t *testing.T) {
	serverDone := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(serverDone)
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
		if ws.Request().URL.Path != "/api-ws/v1/realtime" || ws.Request().URL.Query().Get("model") != RealtimeModel {
			t.Errorf("realtime request URL = %s", ws.Request().URL)
			return
		}
		_ = websocket.JSON.Send(ws, map[string]any{"type": "session.created"})
		var update map[string]any
		if err := websocket.JSON.Receive(ws, &update); err != nil || update["type"] != "session.update" {
			t.Errorf("read session.update: %v (%#v)", err, update)
			return
		}
		if err := websocket.JSON.Send(ws, map[string]any{"type": "session.updated"}); err != nil {
			t.Errorf("send session.updated: %v", err)
			return
		}
		var audio map[string]any
		if err := websocket.JSON.Receive(ws, &audio); err != nil || audio["type"] != "input_audio_buffer.append" {
			t.Errorf("read audio append: %v (%#v)", err, audio)
			return
		}
		encoded, _ := audio["audio"].(string)
		pcm, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(pcm) != audioFrameSamples*2 {
			t.Errorf("decoded realtime PCM length=%d err=%v", len(pcm), err)
			return
		}
		var finish map[string]any
		if err := websocket.JSON.Receive(ws, &finish); err != nil || finish["type"] != "session.finish" {
			t.Errorf("read session.finish: %v (%#v)", err, finish)
			return
		}
		for _, event := range []map[string]any{
			{"type": "conversation.item.input_audio_transcription.completed", "item_id": "item-1", "transcript": "实时转写。"},
			{"type": "session.finished"},
		} {
			if err := websocket.JSON.Send(ws, event); err != nil {
				t.Errorf("send final event: %v", err)
				return
			}
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	sink, err := testClient().Open(ctx, Config{Endpoint: localRealtimeEndpoint(server.URL), Model: RealtimeModel, Language: "zh"}, Credentials{APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := sink.TryWrite(make([]int16, audioFrameSamples)); err != nil {
		t.Fatal(err)
	}
	if err := sink.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, err := sink.FinalText(); err != nil || text != "实时转写。" {
		t.Fatalf("FinalText() = %q, %v", text, err)
	}
	_ = sink.Close()
	<-serverDone
}

func TestAudioLimitCountsFramesAlreadySent(t *testing.T) {
	frameReceived := make(chan struct{})
	serverDone := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(serverDone)
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
		var request map[string]any
		if err := websocket.JSON.Receive(ws, &request); err != nil {
			t.Errorf("read run-task: %v", err)
			return
		}
		taskID := requestMap(t, request, "header")["task_id"].(string)
		if err := websocket.JSON.Send(ws, serverTaskEvent(taskID, "task-started", nil)); err != nil {
			t.Errorf("send task-started: %v", err)
			return
		}
		var frame []byte
		if err := websocket.Message.Receive(ws, &frame); err != nil {
			t.Errorf("read first audio frame: %v", err)
			return
		}
		if len(frame) != audioFrameSamples*2 {
			t.Errorf("audio frame length = %d", len(frame))
		}
		close(frameReceived)
		var ignored []byte
		_ = websocket.Message.Receive(ws, &ignored)
	}))
	defer server.Close()
	sink, err := testClient().Open(t.Context(), Config{Endpoint: localEndpoint(server.URL), MaxAudioBytes: audioFrameSamples * 2}, Credentials{APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.TryWrite(make([]int16, audioFrameSamples)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-frameReceived:
	case <-time.After(time.Second):
		t.Fatal("first frame was not sent")
	}
	if err := sink.TryWrite([]int16{1}); !errors.Is(err, ErrAudioTooLong) {
		t.Fatalf("second write = %v, want total audio limit", err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	<-serverDone
}

func TestConfigProtocolDefaultsAndValidation(t *testing.T) {
	cfg, err := (Config{}).Normalize()
	if err != nil || cfg.Model != DefaultModel || cfg.Endpoint != DefaultEndpoint || cfg.MaxAudioBytes != defaultMaxAudioBytes {
		t.Fatalf("binary defaults = %+v, %v", cfg, err)
	}
	cfg, err = (Config{Model: RealtimeModel}).Normalize()
	if err != nil || cfg.Endpoint != RealtimeEndpoint {
		t.Fatalf("realtime defaults = %+v, %v", cfg, err)
	}
	for _, cfg := range []Config{
		{Endpoint: "wss://user:password@example.com/api-ws/v1/inference"},
		{Endpoint: "wss://example.com/api-ws/v1/inference?token=secret"},
		{Endpoint: "wss://example.com/api-ws/v1/realtime"},
		{Model: RealtimeModel, Hotwords: []string{"unsupported"}},
		{MaxAudioBytes: 3},
		{Hotwords: []string{strings.Repeat("x", maxHotwordBytes+1)}},
	} {
		if _, err := cfg.Normalize(); !errors.Is(err, ErrConfig) {
			t.Fatalf("Normalize(%+v) = %v, want invalid config", cfg, err)
		}
	}
}

func TestOpenHotwordsRequireBothEgressPurposesBeforeDial(t *testing.T) {
	client := &Client{Policy: func() privacy.EgressPolicy { return privacy.EgressPolicy{AllowCloudASR: true} }}
	_, err := client.Open(t.Context(), Config{Endpoint: "wss://example.com/api-ws/v1/inference", Hotwords: []string{"private term"}}, Credentials{APIKey: "fixture-key"})
	if !errors.Is(err, privacy.ErrEgressDenied) || client.Forwarded() != 0 || client.Blocked() != 1 {
		t.Fatalf("Open() = %v blocked=%d forwarded=%d", err, client.Blocked(), client.Forwarded())
	}
}

func localRealtimeEndpoint(serverURL string) string {
	return strings.Replace(serverURL, "http://", "ws://", 1) + "/api-ws/v1/realtime"
}
