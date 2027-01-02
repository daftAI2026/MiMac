package qwenlive

import (
	"context"
	"encoding/binary"
	"sync"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/audiooutput"
)

const (
	audioFrameSamples = SampleRate / 10
	audioQueueDepth   = 8
)

// Sink owns one WebSocket and one speech-recognition task/session.
type Sink struct {
	ctx             context.Context
	cancel          context.CancelFunc
	ws              *websocket.Conn
	protocol        wireProtocol
	taskID          string
	maxBytes        int
	audio           chan []int16
	done            chan struct{}
	writerDone      chan struct{}
	socketDone      chan struct{}
	closeSocketOnce sync.Once
	finishOnce      sync.Once
	mu              sync.Mutex
	acceptedBytes   int
	sealed          bool
	closed          bool
	lastSending     bool
	final           bool
	text            string
	err             error
	partial         func(stable, tentative string)
}

func newSink(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, protocol wireProtocol, taskID string, maxBytes int) *Sink {
	s := &Sink{
		ctx: ctx, cancel: cancel, ws: ws, protocol: protocol, taskID: taskID, maxBytes: maxBytes,
		audio: make(chan []int16, audioQueueDepth), done: make(chan struct{}),
		writerDone: make(chan struct{}), socketDone: make(chan struct{}),
	}
	context.AfterFunc(s.ctx, func() {
		s.closeSocket()
		close(s.socketDone)
	})
	go s.readResponses()
	go s.writeAudio()
	return s
}

func (s *Sink) SetPartialHandler(fn func(stable, tentative string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sessionErrorLocked(); err != nil {
		return err
	}
	s.partial = fn
	return nil
}

// TryWrite copies accepted samples into a bounded queue and enforces a total
// byte limit for the lifetime of the session.
func (s *Sink) TryWrite(samples []int16) error {
	if len(samples) == 0 {
		return nil
	}
	s.mu.Lock()
	if err := s.sessionErrorLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.sealed {
		s.mu.Unlock()
		return errEnded
	}
	if len(samples) > s.maxBytes/2 {
		s.mu.Unlock()
		return s.rejectTooLong()
	}
	copyOfSamples := append([]int16(nil), samples...)
	byteCount := len(samples) * 2
	if byteCount > s.maxBytes-s.acceptedBytes {
		s.mu.Unlock()
		clear(copyOfSamples)
		return s.rejectTooLong()
	}
	select {
	case s.audio <- copyOfSamples:
		s.acceptedBytes += byteCount
		s.mu.Unlock()
		return nil
	default:
		s.mu.Unlock()
		clear(copyOfSamples)
		return audiooutput.ErrBackpressure
	}
}

func (s *Sink) rejectTooLong() error {
	s.fail(ErrAudioTooLong)
	return ErrAudioTooLong
}

// Drain seals the input, sends finish-task/session.finish after queued audio,
// and waits for the provider's terminal event.
func (s *Sink) Drain(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	wait, cancel := context.WithTimeout(ctx, FinalTimeout)
	defer cancel()
	s.mu.Lock()
	if err := s.sessionErrorLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.sealed {
		s.mu.Unlock()
		return errEnded
	}
	if err := wait.Err(); err != nil {
		s.mu.Unlock()
		s.fail(err)
		return err
	}
	s.sealed = true
	close(s.audio)
	s.mu.Unlock()
	if err := waitFor(wait, s.writerDone); err != nil {
		s.fail(err)
		return err
	}
	if err := waitFor(wait, s.done); err != nil {
		s.fail(err)
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if !s.final {
		return ErrTransport
	}
	return nil
}

func waitFor(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Sink) FinalText() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.final && !s.closed {
		return s.text, nil
	}
	if err := s.sessionErrorLocked(); err != nil {
		return "", err
	}
	return "", errEnded
}

func (s *Sink) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.text = ""
	s.partial = nil
	if !s.sealed {
		s.sealed = true
		close(s.audio)
	}
	s.mu.Unlock()
	s.cancel()
	<-s.socketDone
	<-s.done
	<-s.writerDone
	s.mu.Lock()
	for queued := range s.audio {
		clear(queued)
	}
	s.mu.Unlock()
	return nil
}

func (s *Sink) readResponses() {
	defer close(s.done)
	for {
		event, err := s.protocol.receive(s.ws)
		if err != nil {
			if s.ctx.Err() != nil {
				err = s.ctx.Err()
			}
			s.fail(err)
			return
		}
		switch event.kind {
		case partial:
			s.publishPartial(event.stable, event.tentative)
		case completed:
			s.completeSentence(event.text, event.tentative)
		case finished:
			s.mu.Lock()
			finishing := s.lastSending
			s.mu.Unlock()
			if !finishing {
				s.fail(ErrProtocol)
			} else {
				s.finish()
			}
			return
		default:
			s.fail(ErrProtocol)
			return
		}
	}
}

func (s *Sink) publishPartial(stable, tentative string) {
	s.mu.Lock()
	if s.closed || s.final || s.err != nil {
		s.mu.Unlock()
		return
	}
	handler := s.partial
	base := s.text
	if len(base)+len(stable)+len(tentative) > maxResponseBytes {
		s.mu.Unlock()
		s.fail(ErrProtocol)
		return
	}
	s.mu.Unlock()
	if handler == nil || stable == "" && tentative == "" || s.ctx.Err() != nil {
		return
	}
	if stable != "" {
		stable = base + stable
	} else {
		stable = base
	}
	handler(stable, tentative)
}

func (s *Sink) completeSentence(text, tentative string) {
	s.mu.Lock()
	if s.closed || s.final || s.err != nil {
		s.mu.Unlock()
		return
	}
	if len(s.text)+len(text) > maxResponseBytes || len(s.text)+len(text)+len(tentative) > maxResponseBytes {
		s.mu.Unlock()
		s.fail(ErrProtocol)
		return
	}
	s.text += text
	stable := s.text
	handler := s.partial
	s.mu.Unlock()
	if handler != nil && s.ctx.Err() == nil {
		handler(stable, tentative)
	}
}

func (s *Sink) writeAudio() {
	defer close(s.writerDone)
	var frame [audioFrameSamples * 2]byte
	used := 0
	defer clear(frame[:])
	for {
		if s.ctx.Err() != nil {
			return
		}
		select {
		case <-s.ctx.Done():
			return
		case samples, ok := <-s.audio:
			if !ok {
				if s.ctx.Err() != nil {
					return
				}
				if used > 0 {
					if err := s.protocol.sendAudio(s.ws, frame[:used]); err != nil {
						s.fail(err)
						return
					}
				}
				if s.ctx.Err() != nil {
					return
				}
				s.mu.Lock()
				s.lastSending = true
				s.mu.Unlock()
				if err := s.protocol.finish(s.ws, s.taskID); err != nil {
					s.fail(err)
					return
				}
				return
			}
			for i, sample := range samples {
				if i%audioFrameSamples == 0 && s.ctx.Err() != nil {
					clear(samples)
					return
				}
				binary.LittleEndian.PutUint16(frame[used:], uint16(sample))
				used += 2
				if used == len(frame) {
					if err := s.protocol.sendAudio(s.ws, frame[:]); err != nil {
						clear(samples)
						s.fail(err)
						return
					}
					clear(frame[:])
					used = 0
				}
			}
			clear(samples)
		}
	}
}

func (s *Sink) finish() {
	s.finishOnce.Do(func() {
		s.mu.Lock()
		if !s.closed {
			s.final = true
			s.err = nil
		}
		s.mu.Unlock()
		s.cancel()
	})
}

func (s *Sink) fail(err error) {
	if err == nil {
		err = ErrTransport
	}
	s.finishOnce.Do(func() {
		s.mu.Lock()
		if !s.closed {
			s.text = ""
			s.final = false
			s.err = err
		}
		s.mu.Unlock()
		s.cancel()
	})
}

func (s *Sink) sessionErrorLocked() error {
	if s.err != nil {
		return s.err
	}
	if s.closed || s.final {
		return errEnded
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (s *Sink) closeSocket() {
	s.closeSocketOnce.Do(func() { closeSocket(s.ws) })
}
