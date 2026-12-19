package volcasr

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
)

const (
	headerV1         = 0x11
	fullClient       = 0x1
	audioOnly        = 0x2
	fullServer       = 0x9
	serverError      = 0xf
	sequencePresent  = 0x1
	lastPacket       = 0x2
	eventPresent     = 0x4
	jsonGzip         = 0x11
	maxResponseBytes = 1 << 20
)

const startRequest = `{"user":{"uid":"mimac"},"audio":{"format":"pcm","codec":"raw","rate":16000,"bits":16,"channel":1},"request":{"model_name":"bigmodel","result_type":"full","enable_ddc":false}}`

func encodeRequest(kind byte, sequence int32, payload []byte) []byte {
	flags := byte(sequencePresent)
	if sequence < 0 {
		flags |= lastPacket
	}
	var packet bytes.Buffer
	// The official streaming SDK uses the same serialization nibble for
	// both client message types. Audio-only bodies contain raw PCM.
	packet.Write([]byte{headerV1, kind<<4 | flags, jsonGzip, 0})
	var prefix [8]byte
	binary.BigEndian.PutUint32(prefix[:4], uint32(sequence))
	packet.Write(prefix[:])
	z, _ := gzip.NewWriterLevel(&packet, gzip.BestSpeed)
	_, _ = z.Write(payload)
	_ = z.Close()
	frame := packet.Bytes()
	binary.BigEndian.PutUint32(frame[8:12], uint32(len(frame)-12))
	return frame
}

type response struct {
	Text                string
	Final               bool
	hasPayload, hasText bool
	audioMillis         int64
}

func decodeResponse(frame []byte) (response, error) {
	if len(frame) < 4 || frame[0]>>4 != 1 {
		return response{}, ErrProtocol
	}
	headerSize := int(frame[0]&0xf) * 4
	if headerSize < 4 || headerSize > len(frame) {
		return response{}, ErrProtocol
	}
	kind, flags := frame[1]>>4, frame[1]&0xf
	if flags & ^byte(sequencePresent|lastPacket|eventPresent) != 0 {
		return response{}, ErrProtocol
	}
	offset := headerSize
	if flags&sequencePresent != 0 {
		offset += 4
	}
	if flags&eventPresent != 0 {
		offset += 4
	}
	if kind == serverError {
		offset += 4
	}
	if len(frame) < offset+4 || uint64(binary.BigEndian.Uint32(frame[offset:offset+4])) != uint64(len(frame)-offset-4) {
		return response{}, ErrProtocol
	}
	if kind == serverError {
		return response{}, fmt.Errorf("%w (code %d)", ErrServer, binary.BigEndian.Uint32(frame[offset-4:offset]))
	}
	if kind != fullServer {
		return response{}, ErrProtocol
	}
	result := response{Final: flags&lastPacket != 0, audioMillis: -1}
	payload := frame[offset+4:]
	if len(payload) == 0 {
		return result, nil
	}
	switch frame[2] {
	case jsonGzip:
		z, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return response{}, ErrProtocol
		}
		defer z.Close()
		payload, err = io.ReadAll(io.LimitReader(z, maxResponseBytes+1))
		if err != nil || len(payload) > maxResponseBytes {
			return response{}, ErrProtocol
		}
	case 0x10: // JSON without compression
	default:
		return response{}, ErrProtocol
	}
	var body struct {
		AudioInfo json.RawMessage `json:"audio_info"`
		Result    struct {
			Text *string `json:"text"`
		} `json:"result"`
		Error string `json:"error"`
	}
	if json.Unmarshal(payload, &body) != nil {
		return response{}, ErrProtocol
	}
	if body.Error != "" {
		return response{}, ErrServer
	}
	result.hasPayload = true
	if result.Final && len(body.AudioInfo) != 0 {
		// Optional diagnostics must never invalidate a valid transcript.
		var info struct {
			Duration *int64 `json:"duration"`
		}
		if json.Unmarshal(body.AudioInfo, &info) == nil && info.Duration != nil && *info.Duration >= 0 {
			result.audioMillis = *info.Duration
		}
	}
	if body.Result.Text != nil {
		result.hasText = true
		result.Text = *body.Result.Text
	}
	return result, nil
}
