package qwenlive

import (
	"context"
	"time"

	"golang.org/x/net/websocket"
)

type wireEventKind uint8

const (
	ready wireEventKind = iota + 1
	partial
	completed
	finished
)

type wireEvent struct {
	kind      wireEventKind
	stable    string
	tentative string
	text      string
	err       error
}

// wireProtocol isolates provider event formats from the shared streaming Sink.
// start owns the initial acknowledgement; receive owns all later server events.
type wireProtocol interface {
	start(context.Context, *websocket.Conn, Config, string, time.Time) error
	sendAudio(*websocket.Conn, []byte) error
	finish(*websocket.Conn, string) error
	receive(*websocket.Conn) (wireEvent, error)
}

func protocolFor(cfg Config) wireProtocol {
	if cfg.Model == RealtimeModel {
		return &realtimeProtocol{}
	}
	return &binaryProtocol{}
}
