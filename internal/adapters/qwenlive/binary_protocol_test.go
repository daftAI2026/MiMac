package qwenlive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/privacy"
)

func TestBinaryLiveSessionSendsPCMAndCommitsMultipleSentences(t *testing.T) {
	serverDone := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer close(serverDone)
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
		if got := ws.Request().Header.Get("Authorization"); got != "Bearer fixture-key" {
			t.Errorf("Authorization = %q", got)
		}
		var request map[string]any
		if err := websocket.JSON.Receive(ws, &request); err != nil {
			t.Errorf("read run-task: %v", err)
			return
		}
		header := requestMap(t, request, "header")
		payload := requestMap(t, request, "payload")
		parameters := requestMap(t, payload, "parameters")
		vocabulary := requestMap(t, parameters, "vocabulary")
		if header["action"] != "run-task" || header["streaming"] != "duplex" ||
			payload["model"] != DefaultModel || parameters["format"] != "pcm" ||
			parameters["sample_rate"] != float64(SampleRate) || parameters["intermediate_result_enabled"] != true ||
			parameters["language_hints"].([]any)[0] != "en" || vocabulary["miMac"] != float64(5) {
			t.Errorf("unexpected run-task payload: %#v", request)
		}
		taskID, _ := header["task_id"].(string)
		if taskID == "" {
			t.Error("run-task omitted task id")
			return
		}
		if err := websocket.JSON.Send(ws, serverTaskEvent(taskID, "task-started", nil)); err != nil {
			t.Errorf("send task-started: %v", err)
			return
		}
		var pcm []byte
		for i := 0; i < 2; i++ {
			var frame []byte
			if err := websocket.Message.Receive(ws, &frame); err != nil {
				t.Errorf("read PCM frame %d: %v", i, err)
				return
			}
			pcm = append(pcm, frame...)
		}
		if len(pcm) != (audioFrameSamples+2)*2 || pcm[0] != 0x34 || pcm[1] != 0x12 || pcm[len(pcm)-2] != 0x78 || pcm[len(pcm)-1] != 0x56 {
			t.Errorf("unexpected PCM byte stream length=%d head=%x tail=%x", len(pcm), pcm[:min(2, len(pcm))], pcm[max(0, len(pcm)-2):])
			return
		}
		var finish map[string]any
		if err := websocket.JSON.Receive(ws, &finish); err != nil {
			t.Errorf("read finish-task: %v", err)
			return
		}
		finishHeader := requestMap(t, finish, "header")
		if finishHeader["action"] != "finish-task" || finishHeader["task_id"] != taskID {
			t.Errorf("unexpected finish-task: %#v", finish)
			return
		}
		for _, raw := range []string{
			binaryResultJSON(taskID, 1, "draft", false, "", false),
			binaryResultJSON(taskID, 1, "draft", false, "", false), // duplicate partial
			`{"header":{"task_id":"` + taskID + `","event":"result-generated"},"payload":{"output":{"sentence":{"sentence_id":0,"heartbeat":true,"text":""}}}}`,
			binaryResultJSON(taskID, 1, "Hello.", true, "Next", true),
			binaryResultJSON(taskID, 1, "Hello.", true, "Next", true), // duplicate final
			binaryResultJSON(taskID, 1, "late draft", false, "", false),
			binaryResultJSON(taskID, 1, "late final", true, "", true),
			binaryResultJSON(taskID, 2, "Next", false, "", false),
			binaryResultJSON(taskID, 2, " Next.", true, "", true),
		} {
			var event map[string]any
			if err := json.Unmarshal([]byte(raw), &event); err != nil {
				t.Errorf("bad fixture: %v", err)
				return
			}
			if err := websocket.JSON.Send(ws, event); err != nil {
				t.Errorf("send result event: %v", err)
				return
			}
		}
		if err := websocket.JSON.Send(ws, serverTaskEvent(taskID, "task-finished", nil)); err != nil {
			t.Errorf("send task-finished: %v", err)
		}
	}))
	defer server.Close()

	client := testClient()
	cfg := Config{Endpoint: localEndpoint(server.URL), Language: "en", Hotwords: []string{"miMac"}}
	openCtx, cancelOpen := context.WithCancel(t.Context())
	sink, err := client.Open(openCtx, cfg, Credentials{APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	cancelOpen()
	var mu sync.Mutex
	var partials [][2]string
	if err := sink.SetPartialHandler(func(stable, tentative string) {
		mu.Lock()
		defer mu.Unlock()
		partials = append(partials, [2]string{stable, tentative})
	}); err != nil {
		t.Fatal(err)
	}
	samples := make([]int16, audioFrameSamples+2)
	samples[0], samples[len(samples)-1] = 0x1234, 0x5678
	if err := sink.TryWrite(samples); err != nil {
		t.Fatal(err)
	}
	if err := sink.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	text, err := sink.FinalText()
	if err != nil || text != "Hello. Next." {
		t.Fatalf("FinalText() = %q, %v", text, err)
	}
	mu.Lock()
	gotPartials := append([][2]string(nil), partials...)
	mu.Unlock()
	wantPartials := [][2]string{{"", "draft"}, {"Hello.", "Next"}, {"Hello.", "Next"}, {"Hello. Next.", ""}}
	if fmt.Sprint(gotPartials) != fmt.Sprint(wantPartials) {
		t.Fatalf("partials = %#v, want %#v", gotPartials, wantPartials)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	<-serverDone
}

func TestBinaryRejectsUnfinishedSentenceBeforeNextOrTaskEnd(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second string
	}{
		{name: "next sentence skips final"},
		{name: "task finished while sentence is provisional", second: "task-finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverDone := make(chan struct{})
			server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
				defer close(serverDone)
				defer ws.Close()
				_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
				var request map[string]any
				if err := websocket.JSON.Receive(ws, &request); err != nil {
					t.Errorf("read run-task: %v", err)
					return
				}
				header := requestMap(t, request, "header")
				taskID := header["task_id"].(string)
				_ = websocket.JSON.Send(ws, serverTaskEvent(taskID, "task-started", nil))
				var finish map[string]any
				if err := websocket.JSON.Receive(ws, &finish); err != nil {
					t.Errorf("read finish-task: %v", err)
					return
				}
				first := binaryResultJSON(taskID, 1, "first draft", false, "", false)
				var event map[string]any
				_ = json.Unmarshal([]byte(first), &event)
				_ = websocket.JSON.Send(ws, event)
				if tc.second == "task-finished" {
					_ = websocket.JSON.Send(ws, serverTaskEvent(taskID, tc.second, nil))
					return
				}
				second := binaryResultJSON(taskID, 2, "next sentence", true, "", true)
				_ = json.Unmarshal([]byte(second), &event)
				_ = websocket.JSON.Send(ws, event)
				var ignored []byte
				_ = websocket.Message.Receive(ws, &ignored)
			}))
			defer server.Close()
			cfg := Config{Endpoint: localEndpoint(server.URL)}
			sink, err := testClient().Open(t.Context(), cfg, Credentials{APIKey: "fixture-key"})
			if err != nil {
				t.Fatal(err)
			}
			if err := sink.Drain(t.Context()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("Drain() = %v, want protocol error", err)
			}
			if text, err := sink.FinalText(); err == nil || text != "" {
				t.Fatalf("FinalText() = %q, %v, want no final transcript", text, err)
			}
			_ = sink.Close()
			<-serverDone
		})
	}
}

func TestBinaryReturnedTranscriptHasCumulativeLimit(t *testing.T) {
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
		var request map[string]any
		if err := websocket.JSON.Receive(ws, &request); err != nil {
			return
		}
		taskID := requestMap(t, request, "header")["task_id"].(string)
		_ = websocket.JSON.Send(ws, serverTaskEvent(taskID, "task-started", nil))
		var finish map[string]any
		_ = websocket.JSON.Receive(ws, &finish)
		large := strings.Repeat("x", maxResponseBytes/2+1)
		for i := int64(1); i <= 2; i++ {
			raw := binaryResultJSON(taskID, i, large, true, "", true)
			var event map[string]any
			_ = json.Unmarshal([]byte(raw), &event)
			_ = websocket.JSON.Send(ws, event)
		}
		var ignored []byte
		_ = websocket.Message.Receive(ws, &ignored)
	}))
	defer server.Close()
	sink, err := testClient().Open(t.Context(), Config{Endpoint: localEndpoint(server.URL)}, Credentials{APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Drain(t.Context()); !errors.Is(err, ErrProtocol) {
		t.Fatalf("Drain() = %v, want cumulative response limit error", err)
	}
	_ = sink.Close()
}

func testClient() *Client {
	return &Client{Policy: func() privacy.EgressPolicy {
		return privacy.EgressPolicy{AllowCloudASR: true, AllowCloudGlossaryHint: true, AllowCatalogProbe: true}
	}}
}

func localEndpoint(serverURL string) string {
	return strings.Replace(serverURL, "http://", "ws://", 1) + "/api-ws/v1/inference"
}

func requestMap(t *testing.T, value map[string]any, key string) map[string]any {
	t.Helper()
	result, ok := value[key].(map[string]any)
	if !ok {
		t.Fatalf("%s is not an object: %#v", key, value[key])
	}
	return result
}

func serverTaskEvent(taskID, event string, payload map[string]any) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	return map[string]any{"header": map[string]any{"task_id": taskID, "event": event}, "payload": payload}
}

func binaryResultJSON(taskID string, sentenceID int64, text string, sentenceEnd bool, stash string, includeStash bool) string {
	sentence := map[string]any{"sentence_id": sentenceID, "text": text, "sentence_end": sentenceEnd}
	if includeStash {
		sentence["stash"] = map[string]any{"text": stash}
	}
	event := serverTaskEvent(taskID, "result-generated", map[string]any{"output": map[string]any{"sentence": sentence}})
	raw, err := json.Marshal(event)
	if err != nil {
		panic(err)
	}
	return string(raw)
}
