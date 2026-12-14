// [INPUT] PCM chunks and a context-aware batch transcription function.
// [OUTPUT] A bounded, cancellable audio sink with one final result.
// [POS] Shared PCM buffering for cloud and local batch recognition.
package openaispeech

import (
	"context"
	"encoding/binary"
	"sync"
)

// Sink owns the audio and result of one press. Runtime owns the session
// lifecycle, including cancellation and joining Drain before publishing text.
type Sink struct {
	transcribe    func(context.Context, []byte) (string, error)
	maxAudioBytes int
	mu            sync.Mutex
	pcm           []byte
	cancel        context.CancelFunc
	sealed        bool
	closed        bool
	final         bool
	text          string
	err           error
}

// NewBatchSink buffers one press as signed 16-bit little-endian PCM and gives
// the finished recording to transcribe with the drain's cancellation context.
func NewBatchSink(transcribe func(context.Context, []byte) (string, error)) *Sink {
	return &Sink{transcribe: transcribe, maxAudioBytes: defaultMaxAudioBytes}
}

func (s *Sink) TryWrite(samples []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.closed || s.sealed {
		return ErrSessionEnded
	}
	limit := s.maxAudioBytes
	if len(samples) > (limit-len(s.pcm))/2 {
		s.pcm, s.err = nil, ErrAudioTooLong
		return s.err
	}
	start := len(s.pcm)
	end := start + 2*len(samples)
	if end > cap(s.pcm) {
		grown := make([]byte, start, min(limit, max(end, cap(s.pcm)*2, 4096)))
		copy(grown, s.pcm)
		s.pcm = grown
	}
	s.pcm = s.pcm[:end]
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(s.pcm[start+2*i:], uint16(sample))
	}
	return nil
}

func (s *Sink) Drain(ctx context.Context) error {
	s.mu.Lock()
	if s.err != nil || s.closed || s.sealed {
		err := s.err
		if err == nil {
			err = ErrSessionEnded
		}
		s.mu.Unlock()
		return err
	}
	s.sealed = true
	pcm := s.pcm
	s.pcm = nil
	requestCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()
	defer cancel()

	text, err := "", requestCtx.Err()
	if err == nil && len(pcm) > 0 {
		text, err = s.transcribe(requestCtx, pcm)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel = nil
	if ctxErr := requestCtx.Err(); ctxErr != nil && err == nil {
		err = ctxErr
	}
	if s.closed {
		return context.Canceled
	}
	s.text, s.final, s.err = text, err == nil, err
	return err
}

func (s *Sink) Transcript() (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text, s.final, s.err
}

func (s *Sink) FinalText() (string, error) {
	text, _, err := s.Transcript()
	return text, err
}

func (s *Sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.pcm, s.text, s.final = nil, "", false
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}
