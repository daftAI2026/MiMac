// [INPUT] Qwen3 Realtime VAD session events, PCM16 audio and server item IDs.
// [OUTPUT] Replaceable previews, one confirmed transcript per item and a terminal event.
// [POS] JSON wire protocol. The shared client owns transport, lifetime and delivery.
package qwenlive

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/websocket"
)

type realtimeProtocol struct {
	prefix        string
	seq           uint64 // one writer, including session.update and session.finish
	pending       map[string]*realtimeItem
	order         []string
	bufferedBytes int
	done          map[string]bool
}

type realtimeItem struct {
	text  string
	stash string
	final bool
}

func (p *realtimeProtocol) send(ws *websocket.Conn, typ string, fields map[string]any) error {
	p.seq++
	fields["type"] = typ
	fields["event_id"] = p.prefix + "_" + strconv.FormatUint(p.seq, 10)
	if err := websocket.JSON.Send(ws, fields); err != nil {
		return ErrTransport
	}
	return nil
}

type realtimeMessage struct {
	Type       string  `json:"type"`
	Item       string  `json:"item_id"`
	Text       *string `json:"text"`
	Stash      string  `json:"stash"`
	Transcript *string `json:"transcript"`
}

func readRealtime(ws *websocket.Conn) (realtimeMessage, error) {
	var raw []byte
	var m realtimeMessage
	if err := textFrame.Receive(ws, &raw); err != nil {
		if errors.Is(err, websocket.ErrFrameTooLarge) || errors.Is(err, ErrProtocol) {
			return m, ErrProtocol
		}
		return m, ErrTransport
	}
	if len(raw) > maxResponseBytes || !utf8.Valid(raw) || json.Unmarshal(raw, &m) != nil || m.Type == "" {
		return m, ErrProtocol
	}
	if m.Type == "error" || m.Type == "conversation.item.input_audio_transcription.failed" {
		return m, ErrServer
	}
	return m, nil
}

func (p *realtimeProtocol) start(ctx context.Context, ws *websocket.Conn, cfg Config, id string, _ time.Time) error {
	p.prefix = id
	p.pending = make(map[string]*realtimeItem)
	p.order = nil
	p.bufferedBytes = 0
	p.done = make(map[string]bool)
	if err := ctx.Err(); err != nil {
		return err
	}
	created, err := readRealtime(ws)
	if err != nil {
		return err
	}
	if created.Type != "session.created" {
		return ErrProtocol
	}
	session := map[string]any{
		"input_audio_format": "pcm", "sample_rate": SampleRate,
		"turn_detection": map[string]any{"type": "server_vad", "threshold": 0.0, "silence_duration_ms": 400},
	}
	if cfg.Language != "" {
		session["input_audio_transcription"] = map[string]string{"language": cfg.Language}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.send(ws, "session.update", map[string]any{"session": session}); err != nil {
		return err
	}
	ack, err := readRealtime(ws)
	if err != nil {
		return err
	}
	if ack.Type != "session.updated" {
		return ErrProtocol
	}
	return nil
}

func (p *realtimeProtocol) sendAudio(ws *websocket.Conn, pcm []byte) error {
	// encoding/json encodes a byte slice as one base64 string.
	return p.send(ws, "input_audio_buffer.append", map[string]any{"audio": pcm})
}

func (p *realtimeProtocol) finish(ws *websocket.Conn, _ string) error {
	// VAD mode flushes the trailing utterance on finish. A manual commit
	// would also try to commit empty buffers after a natural pause.
	return p.send(ws, "session.finish", map[string]any{})
}

func (p *realtimeProtocol) receive(ws *websocket.Conn) (wireEvent, error) {
	for {
		m, err := readRealtime(ws)
		if err != nil {
			return wireEvent{}, err
		}
		ev, skip, err := p.decode(m)
		if !skip || err != nil {
			return ev, err
		}
	}
}

func (p *realtimeProtocol) decode(m realtimeMessage) (wireEvent, bool, error) {
	switch m.Type {
	case "session.finished":
		if len(p.pending) != 0 {
			return wireEvent{}, false, ErrProtocol
		}
		return wireEvent{kind: finished}, false, nil
	case "conversation.item.created", "input_audio_buffer.speech_started", "input_audio_buffer.speech_stopped":
		return wireEvent{}, true, nil
	case "input_audio_buffer.committed", "conversation.item.input_audio_transcription.text", "conversation.item.input_audio_transcription.completed":
		if m.Item == "" || len(m.Item) > 256 {
			return wireEvent{}, false, ErrProtocol
		}
		if p.done[m.Item] {
			return wireEvent{}, true, nil
		}
		// The committed item or its first preview establishes speech order.
		// A faster completion must never overtake an earlier pending item.
		item := p.pending[m.Item]
		if item == nil {
			if len(p.done)+len(p.pending) >= 4096 {
				return wireEvent{}, false, ErrProtocol
			}
			item = &realtimeItem{}
			p.pending[m.Item] = item
			p.order = append(p.order, m.Item)
		}
		if item.final || m.Type == "input_audio_buffer.committed" {
			return wireEvent{}, true, nil
		}
		var next realtimeItem
		if m.Type == "conversation.item.input_audio_transcription.text" {
			if m.Text == nil || strings.ContainsRune(*m.Text, 0) || strings.ContainsRune(m.Stash, 0) {
				return wireEvent{}, false, ErrProtocol
			}
			next = realtimeItem{text: *m.Text, stash: m.Stash}
		} else {
			if m.Transcript == nil || strings.ContainsRune(*m.Transcript, 0) {
				return wireEvent{}, false, ErrProtocol
			}
			next = realtimeItem{text: *m.Transcript, final: true}
		}
		p.bufferedBytes += len(next.text) + len(next.stash) - len(item.text) - len(item.stash)
		if p.bufferedBytes > maxResponseBytes {
			return wireEvent{}, false, ErrProtocol
		}
		*item = next
		if p.order[0] != m.Item {
			return wireEvent{}, true, nil
		}
		if !item.final {
			return wireEvent{kind: partial, stable: item.text, tentative: item.stash}, false, nil
		}
		var confirmed strings.Builder
		var preview string
		for len(p.order) != 0 {
			id := p.order[0]
			head := p.pending[id]
			if !head.final {
				preview = head.text + head.stash
				break
			}
			confirmed.WriteString(head.text)
			p.bufferedBytes -= len(head.text)
			delete(p.pending, id)
			p.done[id] = true
			p.order = p.order[1:]
		}
		return wireEvent{kind: completed, text: confirmed.String(), tentative: preview}, false, nil
	default:
		return wireEvent{}, false, ErrProtocol
	}
}
