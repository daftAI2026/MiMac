// [INPUT] Seed-ASR configuration, credentials, live policy and session audio.
// [OUTPUT] Shared startup transport, streaming results and resource cleanup.
// [POS] Seed-ASR WebSocket adapter.
package volcasr

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/privacy"
)

const (
	samplesPerFrame = 3200 // 200 ms at 16 kHz
	tailSamples     = 320  // Keep 20 ms for the final audio packet.
)

// Only the constant, credential-free initialization payload is reusable.
// x/net/websocket masks a separate copy for each connection.
var startFrame = sync.OnceValue(func() []byte {
	return encodeRequest(fullClient, 1, []byte(startRequest))
})

var binaryFrame = websocket.Codec{
	Unmarshal: func(data []byte, kind byte, dst any) error {
		if kind != websocket.BinaryFrame {
			return ErrProtocol
		}
		*dst.(*[]byte) = data
		return nil
	},
}

// Diagnostics contains only fixed stages, locally measured intervals and
// sanitized handshake results. Dial includes DNS, TCP and (for wss) TLS.
type Diagnostics struct {
	Phase                                    string
	Dial, Upgrade, InitWrite, Ack, FinalWait time.Duration
	HTTPStatus                               int
	HandshakeError                           error
}

type streamFailure struct {
	info  Diagnostics
	cause error
}

func (f *streamFailure) Error() string { return "seed " + f.info.Phase + ": " + f.cause.Error() }
func (f *streamFailure) Unwrap() error { return f.cause }

// FailureInfo extracts the Seed failure from a wrapped session error.
func FailureInfo(err error) (Diagnostics, bool) {
	if f, ok := errors.AsType[*streamFailure](err); ok {
		return f.info, true
	}
	return Diagnostics{}, false
}

// FinalMetrics describes local audio send attempts and the decoded final.
// It contains no transcript, PCM, headers or provider-controlled labels.
type FinalMetrics struct {
	Frames, Samples, TailSamples int
	ReportedAudioMillis          int64 // -1 if absent or invalid in the final response.
	Peak                         int
	RMS                          float64
	Partials, FinalBytes         int
	Subscribed                   bool
	MinGap, MaxGap, FinalLatency time.Duration
	kind                         string
}

func (m FinalMetrics) FinalKind() string { return m.kind }

func (s *Sink) FinalMetrics() FinalMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.final {
		return FinalMetrics{}
	}
	return s.metrics
}

// Sink owns one WebSocket and its reader and writer for one live press or recording.
type Sink struct {
	startup     Diagnostics
	metrics     FinalMetrics
	sendStarted time.Time
	lastSent    time.Time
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

// Client counts dial attempts, not frames or successful upgrades. Configure
// Policy before use, support concurrent reads and never copy a used client.
type Client struct {
	Policy             func() privacy.EgressPolicy
	blocked, forwarded atomic.Uint64
}

func (c *Client) Blocked() uint64   { return c.blocked.Load() }
func (c *Client) Forwarded() uint64 { return c.forwarded.Load() }

var defaultClient Client

func Open(ctx context.Context, cfg Config, credentials Credentials) (*Sink, error) {
	return defaultClient.Open(ctx, cfg, credentials)
}

func (c *Client) Open(ctx context.Context, cfg Config, credentials Credentials) (*Sink, error) {
	return c.OpenWithHotwords(ctx, cfg, credentials, nil)
}

// OpenWithHotwords opens one live session. The caller must supply only terms
// approved for this destination, in priority order. The first frame is sent
// before any audio is captured.
func OpenWithHotwords(ctx context.Context, cfg Config, credentials Credentials, words []string) (*Sink, error) {
	return defaultClient.OpenWithHotwords(ctx, cfg, credentials, words)
}

func (c *Client) OpenWithHotwords(ctx context.Context, cfg Config, credentials Credentials, words []string) (*Sink, error) {
	s, err := c.connect(ctx, cfg, credentials, words, privacy.PhasePreStop)
	if err == nil {
		go s.writeAudio()
	}
	return s, err
}

// TranscribeRecorded owns an independent socket and sends one PCM16 frame at
// a time. A blocked write applies backpressure directly to this caller.
func TranscribeRecorded(ctx context.Context, cfg Config, credentials Credentials, samples []int16) (string, error) {
	return defaultClient.TranscribeRecorded(ctx, cfg, credentials, samples)
}

func (c *Client) TranscribeRecorded(ctx context.Context, cfg Config, credentials Credentials, samples []int16) (string, error) {
	if len(samples) == 0 {
		return "", ErrConfig
	}
	s, err := c.connect(ctx, cfg, credentials, nil, privacy.PhasePostStop)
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

func (c *Client) startWebSocket(ctx context.Context, cfg Config, credentials Credentials, words []string, purpose privacy.EgressPurpose, phase privacy.EgressPhase) (*websocket.Conn, Diagnostics, error) {
	var info Diagnostics
	if err := ctx.Err(); err != nil {
		return nil, info, err
	}
	cfg, err := cfg.Normalize()
	if err != nil {
		return nil, info, err
	}
	if !credentials.Valid(cfg.AuthMode) {
		return nil, info, ErrCredentials
	}
	wsConfig, err := websocket.NewConfig(cfg.Endpoint, "https://openspeech.bytedance.com")
	if err != nil {
		return nil, info, ErrConfig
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
	start, cancel := context.WithTimeout(ctx, OpenTimeout)
	defer cancel()
	deadline, _ := start.Deadline()
	info.Phase = "dial"
	// Check the whole requested session before DNS, TCP or upgrade. Require
	// glossary permission even if an unsupported endpoint would strip terms.
	policy := privacy.CurrentPolicy(c.Policy)
	_, err = privacy.Authorize(policy, purpose, phase, wsConfig.Location.Host)
	if err == nil && len(words) > 0 {
		_, err = privacy.Authorize(policy, privacy.PurposeCloudGlossaryHint, phase, wsConfig.Location.Host)
	}
	if err != nil {
		c.blocked.Add(1)
		return nil, info, err
	}
	if err := start.Err(); err != nil {
		return nil, info, err
	}
	c.forwarded.Add(1)
	began := time.Now()
	conn, err := dialContext(start, wsConfig)
	info.Dial = time.Since(began)
	if err != nil {
		info.HandshakeError = classifyDialProbeError(err)
		err = ErrConnect
	} else {
		var ws *websocket.Conn
		if !cfg.supportsHotwords() {
			words = nil
		}
		ws, err = initialize(start, deadline, wsConfig, &handshakeConn{Conn: conn}, &info, words)
		if err == nil && start.Err() == nil {
			return ws, info, nil
		}
		_ = conn.Close()
	}
	if start.Err() != nil {
		err = start.Err()
	} else if (err == ErrTransport || err == ErrConnect) && !time.Now().Before(deadline) {
		// The socket deadline can release I/O before the context timer fires.
		err = context.DeadlineExceeded
	}
	return nil, info, &streamFailure{info, err}
}

func initialize(ctx context.Context, deadline time.Time, cfg *websocket.Config, conn *handshakeConn, info *Diagnostics, words []string) (*websocket.Conn, error) {
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, ErrConnect
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
		close(stopped)
	})
	defer func() {
		if !stop() {
			<-stopped
		}
	}()

	info.Phase = "upgrade"
	began := time.Now()
	ws, err := websocket.NewClient(cfg, conn)
	info.Upgrade, info.HTTPStatus = time.Since(began), conn.status
	cfg.Header = nil // The connection caches its handshake configuration.
	if err != nil {
		if conn.status != 0 {
			info.HandshakeError = classifyProbeHandshakeStatus(conn.status)
		} else {
			info.HandshakeError = classifyDialProbeError(err)
		}
		return nil, ErrConnect
	}
	conn.unlimited = true
	ws.MaxPayloadBytes = maxResponseBytes
	info.Phase = "init_write"
	began = time.Now()
	err = websocket.Message.Send(ws, sessionStartFrame(words))
	info.InitWrite = time.Since(began)
	if err != nil {
		return nil, ErrTransport
	}
	info.Phase = "init_ack"
	began = time.Now()
	ack, err := receiveResponse(ws)
	info.Ack = time.Since(began)
	if err != nil {
		return nil, err
	}
	if ack.Final {
		return nil, ErrProtocol
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, ErrTransport
	}
	return ws, nil
}

func closeSocket(ws *websocket.Conn) {
	// Bound the Close frame and release blocked readers and writers.
	_ = ws.SetDeadline(time.Now().Add(50 * time.Millisecond))
	_ = ws.Close()
}

// connect starts the response reader. The caller owns the sole writer and
// must finish it before Close returns.
func (c *Client) connect(ctx context.Context, cfg Config, credentials Credentials, words []string, phase privacy.EgressPhase) (*Sink, error) {
	ws, info, err := c.startWebSocket(ctx, cfg, credentials, words, privacy.PurposeCloudASR, phase)
	if err != nil {
		return nil, err
	}
	session, cancel := context.WithCancel(ctx)
	s := &Sink{
		startup: info, ctx: session, cancel: cancel, ws: ws, audio: make(chan []int16, 8),
		done: make(chan struct{}), writerDone: make(chan struct{}), socketDone: make(chan struct{}),
	}
	context.AfterFunc(session, func() {
		closeSocket(ws)
		close(s.socketDone)
	})
	go s.readResponses()
	return s, nil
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
	if err := ctx.Err(); err != nil {
		info := s.startup
		info.Phase = "drain"
		s.mu.Unlock()
		s.finish("", false, err)
		return &streamFailure{info, err}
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
	waitErr := wait.Err()
	if waitErr != nil {
		s.finish("", false, waitErr)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if waitErr != nil {
		// A racing final must not become readable after a cancelled drain.
		s.text, s.final, s.err = "", false, waitErr
	}
	if s.err != nil {
		return s.failureLocked(s.err)
	}
	if !s.final {
		return s.failureLocked(ErrTransport)
	}
	return nil
}

func (s *Sink) failureLocked(err error) error {
	info := s.startup
	info.Phase = "stream"
	if !s.lastSent.IsZero() {
		info.Phase = "final"
		info.FinalWait = time.Since(s.lastSent)
	} else if s.sealed || s.lastSending {
		info.Phase = "drain"
	}
	return &streamFailure{info, err}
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
		return s.failureLocked(s.err)
	}
	if s.closed || s.final {
		return errEnded
	}
	if err := s.ctx.Err(); err != nil {
		return s.failureLocked(err)
	}
	return nil
}

func (s *Sink) finish(text string, final bool, err error) {
	s.finishOnce.Do(func() {
		s.mu.Lock()
		if !s.closed {
			if final && s.ctx.Err() != nil {
				text, final, err = "", false, s.ctx.Err()
			}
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
	var squares uint64
	var peak int
	for s.ctx.Err() == nil {
		select {
		case <-s.ctx.Done():
			return
		case samples, ok := <-s.audio:
			if !ok {
				s.mu.Lock()
				s.metrics.Peak = peak
				if n := s.metrics.Samples + used/2; n > 0 {
					s.metrics.RMS = math.Sqrt(float64(squares) / float64(n))
				}
				s.mu.Unlock()
				s.sendAudio(-seq, pcm[:used])
				return
			}
			for _, sample := range samples {
				v := int(sample)
				peak = max(peak, v, -v)
				squares += uint64(v * v)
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
	frame := encodeRequest(audioOnly, seq, pcm)
	if s.ctx.Err() != nil {
		return false
	}
	// A final can arrive before Send returns. Count attempts at the same
	// boundary as lastSending, never as a remote acknowledgement.
	s.mu.Lock()
	now := time.Now()
	m := &s.metrics
	if m.Frames > 0 {
		gap := now.Sub(s.sendStarted)
		if m.Frames == 1 || gap < m.MinGap {
			m.MinGap = gap
		}
		m.MaxGap = max(m.MaxGap, gap)
	}
	s.sendStarted = now
	m.Frames++
	m.Samples += len(pcm) / 2
	if seq < 0 {
		s.lastSending = true
		m.TailSamples = len(pcm) / 2
	}
	s.mu.Unlock()
	if err := websocket.Message.Send(s.ws, frame); err != nil {
		s.finish("", false, s.connectionError())
		return false
	}
	if seq < 0 {
		s.mu.Lock()
		s.lastSent = time.Now()
		s.mu.Unlock()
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
		if result.Final && stopping {
			m := &s.metrics
			m.FinalLatency = time.Since(s.sendStarted)
			m.Subscribed = handler != nil
			m.FinalBytes = len(result.Text)
			m.ReportedAudioMillis = result.audioMillis
			switch {
			case !result.hasPayload:
				m.kind = "no_payload"
			case !result.hasText:
				m.kind = "missing_text"
			case strings.TrimSpace(result.Text) == "":
				m.kind = "blank"
			default:
				m.kind = "text"
			}
		} else if !result.Final && result.Text != "" {
			s.metrics.Partials++
		}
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
