// [INPUT] Seed-ASR configuration, credentials and session audio.
// [OUTPUT] Shared startup transport, streaming results and resource cleanup.
// [POS] Seed-ASR WebSocket adapter.
package volcasr

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net/http"
	"sync"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/audiooutput"
)

const (
	samplesPerFrame = 3200 // 200 ms at 16 kHz
	tailSamples     = 320  // Keep 20 ms for the final audio packet.
	startTimeout    = OpenTimeout
)

var binaryFrame = websocket.Codec{
	Unmarshal: func(data []byte, kind byte, dst any) error {
		if kind != websocket.BinaryFrame {
			return ErrProtocol
		}
		*dst.(*[]byte) = data
		return nil
	},
}

// Sink owns one WebSocket and its reader and writer for one live press or recording.
type Sink struct {
	ctx         context.Context
	cancel      context.CancelFunc
	ws          *websocket.Conn
	audio       chan []int16
	done        chan struct{}
	writerDone  chan struct{}
	socketDone  chan struct{}
	finishOnce  sync.Once
	mu          sync.Mutex
	sealed      bool
	closed      bool
	lastSending bool
	final       bool
	text        string
	err         error
	partial     func(string, string)
}

func Open(ctx context.Context, cfg Config, credentials Credentials) (*Sink, error) {
	sink, err, _, _ := open(ctx, cfg, credentials, false)
	return sink, err
}

func open(ctx context.Context, cfg Config, credentials Credentials, captureHandshakeStatus bool) (*Sink, error, int, error) {
	s, err, status, dialErr := connect(ctx, cfg, credentials, captureHandshakeStatus)
	if err == nil {
		go s.writeAudio()
	}
	return s, err, status, dialErr
}

// TranscribeRecorded owns an independent socket and sends one PCM16 frame at
// a time. A blocked write applies backpressure directly to this caller.
func TranscribeRecorded(ctx context.Context, cfg Config, credentials Credentials, samples []int16) (string, error) {
	if len(samples) == 0 {
		return "", ErrConfig
	}
	s, err, _, _ := connect(ctx, cfg, credentials, false)
	if err != nil {
		return "", err
	}
	defer s.Close()
	s.writeRecording(samples)
	if err := s.waitFinal(ctx); err != nil {
		return "", err
	}
	return s.FinalText()
}

func (s *Sink) writeRecording(samples []int16) {
	defer close(s.writerDone)
	const recordedFrameSamples = 2560 // 160 ms at 16 kHz, independent of live capture.
	var pcm [recordedFrameSamples * 2]byte
	defer clear(pcm[:])
	next := time.Now()
	for seq := int32(2); len(samples) > 0 && s.ctx.Err() == nil; seq++ {
		n := min(recordedFrameSamples, len(samples))
		for i, v := range samples[:n] {
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(v))
		}
		samples = samples[n:]
		if len(samples) == 0 {
			s.mu.Lock()
			s.lastSending = true
			s.mu.Unlock()
			s.sendAudio(-seq, pcm[:2*n])
			return
		}
		if !s.sendAudio(seq, pcm[:2*n]) {
			return
		}
		// Never catch up with a burst after a slow network write.
		next = next.Add(time.Duration(n) * time.Second / 16000)
		if earliest := time.Now().Add(100 * time.Millisecond); next.Before(earliest) {
			next = earliest
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// connect starts the response reader. The caller owns the sole writer and
// must finish it before Close returns.
func connect(ctx context.Context, cfg Config, credentials Credentials, captureHandshakeStatus bool) (*Sink, error, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, err, 0, nil
	}
	cfg, err := cfg.Normalize()
	if err != nil {
		return nil, err, 0, nil
	}
	if !credentials.Valid(cfg.AuthMode) {
		return nil, ErrCredentials, 0, nil
	}
	wsConfig, err := websocket.NewConfig(cfg.Endpoint, "https://openspeech.bytedance.com")
	if err != nil {
		return nil, ErrConfig, 0, nil
	}
	var uuid [16]byte
	rand.Read(uuid[:])
	uuid[6] = uuid[6]&0x0f | 0x40
	uuid[8] = uuid[8]&0x3f | 0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x", uuid[:4], uuid[4:6], uuid[6:8], uuid[8:10], uuid[10:])
	wsConfig.Header = http.Header{}
	if cfg.AuthMode == AuthAPIKey {
		wsConfig.Header.Set("X-Api-Key", credentials.APIKey)
		wsConfig.Header.Set("X-Api-Sequence", "-1")
	} else {
		wsConfig.Header.Set("X-Api-App-Key", credentials.AppID)
		wsConfig.Header.Set("X-Api-Access-Key", credentials.AccessToken)
	}
	wsConfig.Header.Set("X-Api-Resource-Id", cfg.ResourceID)
	wsConfig.Header.Set("X-Api-Connect-Id", id)
	wsConfig.Header.Set("X-Api-Request-Id", id)
	start, stopStart := context.WithTimeout(ctx, startTimeout)
	defer stopStart()
	var handshakeStatus int
	var ws *websocket.Conn
	if captureHandshakeStatus {
		ws, handshakeStatus, err = dialProbeContext(start, wsConfig)
	} else {
		ws, err = wsConfig.DialContext(start)
	}
	if err != nil {
		if err := start.Err(); err != nil {
			return nil, err, 0, nil
		}
		return nil, ErrConnect, handshakeStatus, err
	}
	// The connection caches its handshake configuration. Drop credential
	// headers after the upgrade and keep only per-session transport state.
	wsConfig.Header = nil
	ws.MaxPayloadBytes = maxResponseBytes
	// Abort initial I/O if either the startup budget or the press expires.
	deadline, _ := start.Deadline()
	_ = ws.SetDeadline(deadline)
	initialStopped := make(chan struct{})
	stopInitial := context.AfterFunc(start, func() {
		_ = ws.SetDeadline(time.Now())
		close(initialStopped)
	})
	err = websocket.Message.Send(ws, encodeRequest(fullClient, 1, []byte(startRequest)))
	if err != nil {
		err = ErrTransport
	} else {
		var ack response
		ack, err = receiveResponse(ws)
		if err == nil && ack.Final {
			err = ErrProtocol
		}
	}
	if !stopInitial() {
		<-initialStopped
	}
	if err != nil || start.Err() != nil {
		_ = ws.SetDeadline(time.Now())
		_ = ws.Close()
		if startErr := start.Err(); startErr != nil {
			return nil, startErr, handshakeStatus, nil
		}
		// The socket deadline can release I/O before the context timer fires.
		if err == ErrTransport && !time.Now().Before(deadline) {
			return nil, context.DeadlineExceeded, handshakeStatus, nil
		}
		return nil, err, handshakeStatus, nil
	}
	_ = ws.SetDeadline(time.Time{})
	session, cancel := context.WithCancel(ctx)
	s := &Sink{
		ctx: session, cancel: cancel, ws: ws, audio: make(chan []int16, 8),
		done: make(chan struct{}), writerDone: make(chan struct{}), socketDone: make(chan struct{}),
	}
	context.AfterFunc(session, func() {
		// Close sends a WebSocket Close frame. The deadline also releases
		// a blocked read or write if the peer has stopped responding.
		_ = ws.SetDeadline(time.Now().Add(50 * time.Millisecond))
		_ = ws.Close()
		close(s.socketDone)
	})
	go s.readResponses()
	return s, nil, handshakeStatus, nil
}

func (s *Sink) SetPartialHandler(fn func(stable, tentative string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.partial = fn
	return nil
}

func (s *Sink) TryWrite(samples []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sessionError(); err != nil {
		return err
	}
	if s.sealed {
		return errEnded
	}
	if len(samples) == 0 {
		return nil
	}
	if len(s.audio) == cap(s.audio) {
		return audiooutput.ErrBackpressure
	}
	s.audio <- append([]int16(nil), samples...)
	return nil
}

func (s *Sink) Drain(ctx context.Context) error {
	s.mu.Lock()
	if err := s.sessionError(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.sealed {
		s.mu.Unlock()
		return errEnded
	}
	s.sealed = true
	close(s.audio)
	s.mu.Unlock()

	return s.waitFinal(ctx)
}

func (s *Sink) waitFinal(ctx context.Context) error {
	wait, cancel := context.WithTimeout(ctx, FinalTimeout)
	defer cancel()
	select {
	case <-wait.Done():
	case <-s.done:
	}
	if err := wait.Err(); err != nil {
		s.finish("", false, err)
		return err
	}
	s.mu.Lock()
	err := s.err
	final := s.final
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if !final {
		return ErrTransport
	}
	return nil
}

func (s *Sink) FinalText() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.final && !s.closed {
		return s.text, nil
	}
	if err := s.sessionError(); err != nil {
		return "", err
	}
	return "", errEnded
}

func (s *Sink) Close() error {
	s.mu.Lock()
	s.closed = true
	s.text, s.partial = "", nil
	s.mu.Unlock()
	s.cancel()
	<-s.socketDone
	<-s.done
	<-s.writerDone
	// Release queued PCM immediately on cancellation as well as normal drain.
	s.mu.Lock()
	if !s.sealed {
		s.sealed = true
		close(s.audio)
	}
	for samples := range s.audio {
		clear(samples)
	}
	s.mu.Unlock()
	return nil
}

// sessionError is called while holding mu.
func (s *Sink) sessionError() error {
	if s.err != nil {
		return s.err
	}
	if s.closed || s.final {
		return errEnded
	}
	return s.ctx.Err()
}

func (s *Sink) finish(text string, final bool, err error) {
	s.finishOnce.Do(func() {
		s.mu.Lock()
		if !s.closed {
			s.text, s.final, s.err = text, final, err
		}
		s.mu.Unlock()
		s.cancel()
	})
}

func (s *Sink) connectionError() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return ErrTransport
}

func (s *Sink) writeAudio() {
	defer close(s.writerDone)
	var pcm [(samplesPerFrame + tailSamples) * 2]byte
	defer clear(pcm[:])
	used, seq := 0, int32(2)
	for s.ctx.Err() == nil {
		select {
		case <-s.ctx.Done():
			return
		case samples, ok := <-s.audio:
			if !ok {
				s.mu.Lock()
				s.lastSending = true
				s.mu.Unlock()
				s.sendAudio(-seq, pcm[:used])
				return
			}
			for _, sample := range samples {
				binary.LittleEndian.PutUint16(pcm[used:], uint16(sample))
				used += 2
				if used == len(pcm) {
					if !s.sendAudio(seq, pcm[:samplesPerFrame*2]) {
						clear(samples)
						return
					}
					used = copy(pcm[:], pcm[samplesPerFrame*2:])
					seq++
				}
			}
			clear(samples)
		}
	}
}

func (s *Sink) sendAudio(seq int32, pcm []byte) bool {
	if err := websocket.Message.Send(s.ws, encodeRequest(audioOnly, seq, pcm)); err != nil {
		s.finish("", false, s.connectionError())
		return false
	}
	return true
}

func (s *Sink) readResponses() {
	defer close(s.done)
	for {
		result, err := receiveResponse(s.ws)
		if err != nil {
			if err == ErrTransport {
				err = s.connectionError()
			}
			s.finish("", false, err)
			return
		}
		s.mu.Lock()
		handler, stopping := s.partial, s.lastSending
		s.mu.Unlock()
		if result.Final {
			if !stopping {
				s.finish("", false, ErrProtocol)
				return
			}
			s.finish(result.Text, true, nil)
			return
		}
		if result.Text != "" && handler != nil && s.ctx.Err() == nil {
			handler("", result.Text)
		}
	}
}

func receiveResponse(ws *websocket.Conn) (response, error) {
	var frame []byte
	switch err := binaryFrame.Receive(ws, &frame); err {
	case nil:
		return decodeResponse(frame)
	case ErrProtocol, websocket.ErrFrameTooLarge:
		return response{}, ErrProtocol
	default:
		return response{}, ErrTransport
	}
}
