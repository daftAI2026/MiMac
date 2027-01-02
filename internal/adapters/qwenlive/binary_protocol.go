package qwenlive

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/websocket"
)

const maxResponseBytes = 1 << 20

var textFrame = websocket.Codec{
	Unmarshal: func(data []byte, kind byte, dst any) error {
		if kind != websocket.TextFrame {
			return ErrProtocol
		}
		*dst.(*[]byte) = data
		return nil
	},
}

type binaryProtocol struct {
	taskID         string
	lastSentenceID int64
	lastFinalID    int64
	lastResult     binaryResult
}

type binaryResult struct {
	text  string
	stash string
	final bool
}

type binaryClientEvent struct {
	Header  binaryClientHeader  `json:"header"`
	Payload binaryClientPayload `json:"payload"`
}

type binaryClientHeader struct {
	Action    string `json:"action"`
	TaskID    string `json:"task_id"`
	Streaming string `json:"streaming"`
}

type binaryClientPayload struct {
	TaskGroup  string         `json:"task_group,omitempty"`
	Task       string         `json:"task,omitempty"`
	Function   string         `json:"function,omitempty"`
	Model      string         `json:"model,omitempty"`
	Parameters map[string]any `json:"parameters,omitempty"`
	Input      map[string]any `json:"input"`
}

type binaryServerEvent struct {
	Header struct {
		TaskID       string `json:"task_id"`
		Event        string `json:"event"`
		ErrorCode    string `json:"error_code"`
		ErrorMessage string `json:"error_message"`
	} `json:"header"`
	Payload struct {
		Output struct {
			Sentence *struct {
				SentenceID  *int64  `json:"sentence_id"`
				Text        *string `json:"text"`
				SentenceEnd *bool   `json:"sentence_end"`
				Heartbeat   bool    `json:"heartbeat"`
				Stash       *struct {
					Text *string `json:"text"`
				} `json:"stash"`
			} `json:"sentence"`
		} `json:"output"`
	} `json:"payload"`
}

func (p *binaryProtocol) start(ctx context.Context, ws *websocket.Conn, cfg Config, taskID string, _ time.Time) error {
	p.taskID = taskID
	p.lastSentenceID = 0
	p.lastFinalID = 0
	p.lastResult = binaryResult{}
	if err := ctx.Err(); err != nil {
		return err
	}
	parameters := map[string]any{"format": "pcm", "sample_rate": SampleRate}
	if cfg.Model == DefaultModel {
		parameters["intermediate_result_enabled"] = true
	}
	if cfg.Language != "" {
		parameters["language_hints"] = []string{cfg.Language}
	}
	if len(cfg.Hotwords) != 0 {
		vocabulary := make(map[string]int, len(cfg.Hotwords))
		for _, word := range cfg.Hotwords {
			vocabulary[word] = 5
		}
		parameters["vocabulary"] = vocabulary
	}
	message := binaryClientEvent{
		Header: binaryClientHeader{Action: "run-task", TaskID: taskID, Streaming: "duplex"},
		Payload: binaryClientPayload{
			TaskGroup: "audio", Task: "asr", Function: "recognition", Model: cfg.Model,
			Parameters: parameters, Input: map[string]any{},
		},
	}
	if err := websocket.JSON.Send(ws, message); err != nil {
		return ErrTransport
	}
	event, err := p.receive(ws)
	if err != nil {
		return err
	}
	if event.kind != ready {
		return ErrProtocol
	}
	return nil
}

func (p *binaryProtocol) sendAudio(ws *websocket.Conn, pcm []byte) error {
	if len(pcm) == 0 {
		return nil
	}
	if len(pcm)%2 != 0 {
		return ErrProtocol
	}
	if err := websocket.Message.Send(ws, pcm); err != nil {
		return ErrTransport
	}
	return nil
}

func (p *binaryProtocol) finish(ws *websocket.Conn, taskID string) error {
	if taskID == "" || taskID != p.taskID {
		return ErrProtocol
	}
	message := binaryClientEvent{
		Header:  binaryClientHeader{Action: "finish-task", TaskID: taskID, Streaming: "duplex"},
		Payload: binaryClientPayload{Input: map[string]any{}},
	}
	if err := websocket.JSON.Send(ws, message); err != nil {
		return ErrTransport
	}
	return nil
}

func (p *binaryProtocol) receive(ws *websocket.Conn) (wireEvent, error) {
	for {
		event, err := p.receiveOne(ws)
		if err != nil || event.kind != 0 {
			return event, err
		}
	}
}

func (p *binaryProtocol) receiveOne(ws *websocket.Conn) (wireEvent, error) {
	var raw []byte
	if err := textFrame.Receive(ws, &raw); err != nil {
		if errors.Is(err, websocket.ErrFrameTooLarge) {
			return wireEvent{}, ErrProtocol
		}
		if errors.Is(err, ErrProtocol) {
			return wireEvent{}, ErrProtocol
		}
		return wireEvent{}, ErrTransport
	}
	if len(raw) == 0 || len(raw) > maxResponseBytes || !utf8.Valid(raw) {
		return wireEvent{}, ErrProtocol
	}
	var message binaryServerEvent
	if json.Unmarshal(raw, &message) != nil || message.Header.Event == "" ||
		message.Header.TaskID == "" || p.taskID == "" || message.Header.TaskID != p.taskID {
		return wireEvent{}, ErrProtocol
	}
	switch message.Header.Event {
	case "task-started":
		return wireEvent{kind: ready}, nil
	case "task-finished":
		if p.lastSentenceID > p.lastFinalID {
			return wireEvent{}, ErrProtocol
		}
		return wireEvent{kind: finished}, nil
	case "task-failed":
		return wireEvent{kind: 0, err: ErrServer}, ErrServer
	case "result-generated":
		return p.decodeResult(message)
	default:
		return wireEvent{}, ErrProtocol
	}
}

func (p *binaryProtocol) decodeResult(message binaryServerEvent) (wireEvent, error) {
	sentence := message.Payload.Output.Sentence
	if sentence == nil {
		return wireEvent{}, ErrProtocol
	}
	if sentence.Heartbeat {
		return wireEvent{}, nil
	}
	if sentence.Text == nil || sentence.SentenceEnd == nil || sentence.SentenceID == nil || *sentence.SentenceID < 1 ||
		strings.ContainsRune(*sentence.Text, 0) {
		return wireEvent{}, ErrProtocol
	}
	id := *sentence.SentenceID
	stash := ""
	if sentence.Stash != nil && sentence.Stash.Text != nil {
		if strings.ContainsRune(*sentence.Stash.Text, 0) {
			return wireEvent{}, ErrProtocol
		}
		stash = *sentence.Stash.Text
	}
	result := binaryResult{text: *sentence.Text, stash: stash, final: *sentence.SentenceEnd}
	if id < p.lastSentenceID {
		if id <= p.lastFinalID {
			// A late update from a finalized sentence must not replace current text.
			return wireEvent{}, nil
		}
		return wireEvent{}, ErrProtocol
	}
	if id == p.lastSentenceID && id <= p.lastFinalID {
		return wireEvent{}, nil
	}
	if id > p.lastSentenceID && p.lastSentenceID > p.lastFinalID {
		return wireEvent{}, ErrProtocol
	}
	if id == p.lastSentenceID && p.lastResult == result {
		return wireEvent{}, nil
	}
	if id > p.lastSentenceID {
		p.lastSentenceID = id
	}
	p.lastResult = result
	if result.final {
		if id > p.lastFinalID {
			p.lastFinalID = id
		}
		return wireEvent{kind: completed, text: result.text, tentative: result.stash}, nil
	}
	return wireEvent{kind: partial, tentative: result.text}, nil
}

func endpointWithModel(endpoint, model string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u == nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery {
		return "", ErrConfig
	}
	if model == RealtimeModel {
		q := u.Query()
		q.Set("model", model)
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}
