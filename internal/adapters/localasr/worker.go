package localasr

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

const (
	queueFrames     = 64
	maxFrameSamples = SampleRate
	maxSamples      = 120 * SampleRate
	maxMessageBytes = 256 << 10
	terminateGrace  = 200 * time.Millisecond
)

var (
	ErrWorker   = errors.New("local ASR: worker failed")
	ErrProtocol = errors.New("local ASR: invalid worker response")
	ErrBacklog  = errors.New("local ASR: worker cannot keep up with PCM")
)

type workerSink struct {
	ctx       context.Context
	cancel    context.CancelCauseFunc
	audio     chan []byte
	done      chan struct{}
	streaming bool
	endSent   atomic.Bool

	mu      sync.Mutex
	sealed  bool
	closed  bool
	samples int
	partial func(string, string)

	// Read only after done closes.
	text string
	err  error
}

func openWorker(parent context.Context, p *Plugin, streaming bool) (*workerSink, error) {
	if err := parent.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(parent)
	cmd := exec.Command(p.command(), p.Args...)
	cmd.Dir = filepath.Dir(p.Path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	workerInput, input, err := os.Pipe()
	if err != nil {
		cancel(nil)
		return nil, ErrWorker
	}
	output, workerOutput, err := os.Pipe()
	if err != nil {
		cancel(nil)
		_ = workerInput.Close()
		_ = input.Close()
		return nil, ErrWorker
	}
	cmd.Stdin, cmd.Stdout = workerInput, workerOutput
	// Explicit descriptors let cancellation unblock pipe I/O even if a
	// descendant inherited stdin or stdout.
	err = cmd.Start()
	_ = workerInput.Close()
	_ = workerOutput.Close()
	if err != nil {
		cancel(nil)
		_ = input.Close()
		_ = output.Close()
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		return nil, ErrWorker
	}
	s := &workerSink{ctx: ctx, cancel: cancel, audio: make(chan []byte, queueFrames), done: make(chan struct{}), streaming: streaming}
	terminated := make(chan struct{})
	stopTermination := context.AfterFunc(ctx, func() {
		defer close(terminated)
		pgid := -cmd.Process.Pid
		_ = syscall.Kill(pgid, syscall.SIGTERM)
		_ = input.Close()
		_ = output.Close()
		time.Sleep(terminateGrace)
		_ = syscall.Kill(pgid, syscall.SIGKILL)
	})
	go s.run(cmd, input, output, stopTermination, terminated)
	return s, nil
}

func (s *workerSink) run(cmd *exec.Cmd, input, output *os.File, stopTermination func() bool, terminated <-chan struct{}) {
	written := make(chan error, 1)
	go func() {
		err := s.writeAudio(input)
		_ = input.Close()
		written <- err
	}()
	text, readErr := s.readEvents(output)
	_ = output.Close()
	if readErr != nil {
		s.cancel(readErr)
	}
	waitErr := cmd.Wait()
	if !stopTermination() {
		<-terminated
	}
	writeErr := <-written
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.ctx.Err() != nil:
		s.err = context.Cause(s.ctx)
	case writeErr != nil || waitErr != nil:
		s.err = ErrWorker
	default:
		s.text = text
	}
	for len(s.audio) > 0 {
		<-s.audio
	}
	close(s.done)
}

type startFrame struct {
	Type       string `json:"type"`
	SampleRate int    `json:"sample_rate"`
	Streaming  bool   `json:"streaming"`
}

type audioFrame struct {
	Type string `json:"type"`
	PCM  []byte `json:"pcm,omitempty"`
}

func (s *workerSink) writeAudio(input *os.File) error {
	encoder := json.NewEncoder(input)
	if err := encoder.Encode(startFrame{Type: "start", SampleRate: SampleRate, Streaming: s.streaming}); err != nil {
		return err
	}
	for {
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case pcm, more := <-s.audio:
			if err := s.ctx.Err(); err != nil {
				return err
			}
			if !more {
				s.endSent.Store(true)
				return encoder.Encode(audioFrame{Type: "end"})
			}
			if err := encoder.Encode(audioFrame{Type: "audio", PCM: pcm}); err != nil {
				return err
			}
		}
	}
}

func (s *workerSink) readEvents(output *os.File) (string, error) {
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), maxMessageBytes)
	var final *string
	for scanner.Scan() {
		var event struct {
			Type string  `json:"type"`
			Text *string `json:"text"`
		}
		raw := scanner.Bytes()
		if final != nil || !utf8.Valid(raw) || json.Unmarshal(raw, &event) != nil ||
			event.Text == nil || strings.ContainsRune(*event.Text, 0) {
			return "", ErrProtocol
		}
		text := strings.TrimSpace(*event.Text)
		switch event.Type {
		case "draft":
			if s.streaming && s.ctx.Err() == nil {
				s.mu.Lock()
				handler := s.partial
				s.mu.Unlock()
				if handler != nil {
					handler("", text)
				}
			}
		case "final":
			if !s.endSent.Load() {
				return "", ErrProtocol
			}
			final = &text
		case "error":
			return "", ErrWorker
		default:
			return "", ErrProtocol
		}
	}
	if scanner.Err() != nil {
		return "", ErrProtocol
	}
	if final == nil {
		return "", ErrWorker
	}
	return *final, nil
}

func (s *workerSink) SetPartialHandler(handler func(string, string)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.sealed {
		return openaispeech.ErrSessionEnded
	}
	s.partial = handler
	return nil
}

func (s *workerSink) TryWrite(samples []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.sealed {
		return openaispeech.ErrSessionEnded
	}
	select {
	case <-s.done:
		return s.err
	default:
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if len(samples) > maxSamples-s.samples {
		s.cancel(openaispeech.ErrAudioTooLong)
		return openaispeech.ErrAudioTooLong
	}
	for len(samples) > 0 {
		count := min(len(samples), maxFrameSamples)
		pcm := make([]byte, 2*count)
		for i, sample := range samples[:count] {
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
		}
		select {
		case s.audio <- pcm:
			s.samples += count
		default:
			s.cancel(ErrBacklog)
			return ErrBacklog
		}
		samples = samples[count:]
	}
	return nil
}

func (s *workerSink) Drain(ctx context.Context) error {
	s.mu.Lock()
	if s.closed || s.sealed {
		s.mu.Unlock()
		return openaispeech.ErrSessionEnded
	}
	s.sealed = true
	close(s.audio)
	s.mu.Unlock()
	select {
	case <-s.done:
		return errors.Join(ctx.Err(), s.err)
	case <-ctx.Done():
		s.cancel(ctx.Err())
		<-s.done
		return ctx.Err()
	}
}

func (s *workerSink) FinalText() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", openaispeech.ErrSessionEnded
	}
	select {
	case <-s.done:
		return s.text, s.err
	default:
		return "", openaispeech.ErrSessionEnded
	}
}

func (s *workerSink) Close() error {
	s.mu.Lock()
	s.closed = true
	s.cancel(nil)
	s.mu.Unlock()
	<-s.done
	return nil
}
