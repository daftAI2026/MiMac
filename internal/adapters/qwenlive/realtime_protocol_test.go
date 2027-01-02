package qwenlive

import (
	"encoding/base64"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestRealtimeVADFlushRevisionsAndDuplicateItem(t *testing.T) {
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		defer ws.Close()
		_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
		send := func(raw string) {
			if err := websocket.Message.Send(ws, raw); err != nil {
				t.Error(err)
			}
		}
		read := func(kind string) map[string]any {
			var got map[string]any
			if err := websocket.JSON.Receive(ws, &got); err != nil || got["type"] != kind || got["event_id"] == nil {
				t.Errorf("expected %s: %v", kind, err)
			}
			return got
		}
		send(`{"type":"session.created"}`)
		cfg, _ := read("session.update")["session"].(map[string]any)
		lang, _ := cfg["input_audio_transcription"].(map[string]any)
		vad, _ := cfg["turn_detection"].(map[string]any)
		if lang["language"] != "zh" || cfg["input_audio_format"] != "pcm" || cfg["sample_rate"] != float64(16000) || vad["type"] != "server_vad" {
			t.Error("bad server VAD settings")
		}
		send(`{"type":"session.updated"}`)
		if data := read("input_audio_buffer.append")["audio"]; data != base64.StdEncoding.EncodeToString([]byte{2, 0, 3, 0}) {
			t.Error("incorrect PCM encoding")
		}
		send(`{"type":"input_audio_buffer.speech_started","item_id":"1"}`)
		send(`{"type":"conversation.item.input_audio_transcription.text","item_id":"1","text":"","stash":"早上"}`)
		send(`{"type":"conversation.item.input_audio_transcription.text","item_id":"1","text":"早","stash":"安"}`)
		send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"1","transcript":"早安。"}`)
		send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"1","transcript":"早安。"}`)
		send(`{"type":"conversation.item.input_audio_transcription.text","item_id":"1","text":"过期字幕"}`)
		read("session.finish")
		send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"2","transcript":"再见。"}`)
		send(`{"type":"session.finished"}`)
	}))
	defer server.Close()
	ws, err := websocket.Dial("ws"+strings.TrimPrefix(server.URL, "http"), "", "http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
	p := &realtimeProtocol{}
	if err = p.start(t.Context(), ws, Config{Language: "zh"}, "fixture", time.Now().Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = p.sendAudio(ws, []byte{2, 0, 3, 0}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []wireEvent{{kind: partial, tentative: "早上"}, {kind: partial, stable: "早", tentative: "安"}, {kind: completed, text: "早安。"}, {kind: completed, text: "再见。"}, {kind: finished}} {
		if i == 3 {
			if err = p.finish(ws, ""); err != nil {
				t.Fatal(err)
			}
		}
		got, err := p.receive(ws)
		if err != nil || got != want {
			t.Fatalf("event %d: %+v, %v", i, got, err)
		}
	}
}

func TestRealtimeIncompleteOrInvalidItemCannotFinalize(t *testing.T) {
	p := &realtimeProtocol{pending: map[string]*realtimeItem{}, done: map[string]bool{}}
	value := "草稿"
	if _, _, err := p.decode(realtimeMessage{Type: "conversation.item.input_audio_transcription.text", Item: "x", Text: &value}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []realtimeMessage{
		{Type: "session.finished"},
		{Type: "conversation.item.input_audio_transcription.completed", Item: "x"},
		{Type: "conversation.item.input_audio_transcription.completed", Transcript: &value},
		{Type: "session.created"},
	} {
		if _, _, err := p.decode(m); !errors.Is(err, ErrProtocol) {
			t.Fatalf("accepted %+v", m)
		}
	}
}

func TestRealtimeConcurrentItemsKeepSpeechOrder(t *testing.T) {
	p := &realtimeProtocol{pending: map[string]*realtimeItem{}, done: map[string]bool{}}
	first, second := "早安。", "请进。"
	for _, m := range []realtimeMessage{
		{Type: "input_audio_buffer.committed", Item: "a"},
		{Type: "input_audio_buffer.committed", Item: "b"},
		{Type: "conversation.item.input_audio_transcription.completed", Item: "b", Transcript: &second},
		{Type: "conversation.item.input_audio_transcription.completed", Item: "b", Transcript: &second},
	} {
		if ev, skip, err := p.decode(m); err != nil || !skip {
			t.Fatalf("unconfirmed prior item bypassed: %+v, %v", ev, err)
		}
	}
	ev, skip, err := p.decode(realtimeMessage{Type: "conversation.item.input_audio_transcription.completed", Item: "a", Transcript: &first})
	if skip || err != nil || ev.kind != completed || ev.text != first+second {
		t.Fatalf("out of order: %+v, %v", ev, err)
	}
	if ev, _, err := p.decode(realtimeMessage{Type: "session.finished"}); err != nil || ev.kind != finished {
		t.Fatalf("incomplete session: %+v, %v", ev, err)
	}
}
