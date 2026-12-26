// [INPUT] Accepted mono s16le samples and one press-scoped managed decoder.
// [OUTPUT] Ordered background recognition of disjoint spans, one final after Drain.
// [POS] Managed workers only. HTTP providers own their own request budgets.
package localasr

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

// A slow worker may fall behind, but recording duration itself has no cap.
// Bound outstanding PCM by the size of one maximum in-memory history recording.
// This also admits recorded tasks that supply the entire recording in one call.
const maxOutstandingBytes = 16 << 20
const startPieceBytes = 60 * SampleRate * 2

var errRecognitionBacklog = errors.New("local ASR: outstanding audio exceeds decoder backlog")

type continuousSink struct {
	partial               func(string, string)
	ctx                   context.Context
	cancel                context.CancelCauseFunc
	decode                func(context.Context, []byte) (string, error)
	mu                    sync.Mutex
	pending               []byte
	running               chan struct{}
	sealed, closed, final bool
	err                   error
	result                strings.Builder
}

func newContinuousSink(parent context.Context, decode func(context.Context, []byte) (string, error)) *continuousSink {
	ctx, cancel := context.WithCancelCause(parent)
	return &continuousSink{ctx: ctx, cancel: cancel, decode: decode}
}

func (s *continuousSink) TryWrite(samples []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.closed || s.sealed {
		return openaispeech.ErrSessionEnded
	}
	if err := contextError(s.ctx); err != nil {
		return err
	}
	if len(samples) > (maxOutstandingBytes-len(s.pending))/2 {
		s.failLocked(errRecognitionBacklog)
		return s.err
	}
	off := len(s.pending)
	end := off + len(samples)*2
	if end > cap(s.pending) {
		next := make([]byte, off, min(maxOutstandingBytes, max(4096, end, 2*cap(s.pending))))
		copy(next, s.pending)
		s.pending = next
	}
	s.pending = s.pending[:end]
	for i, v := range samples {
		binary.LittleEndian.PutUint16(s.pending[off+2*i:], uint16(v))
	}
	if len(s.pending) >= startPieceBytes && s.running == nil {
		s.running = make(chan struct{})
		go s.consume()
	}
	return nil
}

func (s *continuousSink) failLocked(err error) {
	if s.err == nil {
		s.err = err
	}
	s.cancel(err)
	s.pending = nil
	s.result.Reset()
}

// Exactly one reader per press. Leave the claimed bytes in pending until
// decoding succeeds. The writer may append or reallocate but never mutate
// that prefix. No cut search, model load or inference holds the ingress lock.
func (s *continuousSink) consume() {
	s.mu.Lock()
	defer func() { close(s.running); s.running = nil; s.mu.Unlock() }()
	for {
		if err := contextError(s.ctx); err != nil {
			s.failLocked(err)
			return
		}
		n := len(s.pending)
		if n == 0 || (n < startPieceBytes && !s.sealed) {
			s.final = s.sealed
			return
		}
		pcm := s.pending[:n:n]
		s.mu.Unlock()
		if n >= startPieceBytes {
			n = pieceCut(pcm[:startPieceBytes])
		}
		segment, cancel := context.WithTimeout(s.ctx, DrainTimeout)
		text, err := s.decode(segment, pcm[:n:n])
		if err == nil {
			err = contextError(segment)
		}
		cancel()
		s.mu.Lock()
		if err == nil {
			err = contextError(s.ctx)
		}
		if err != nil {
			s.failLocked(err)
			return
		}
		s.pending = s.pending[n:]
		if len(s.pending) == 0 {
			s.pending = nil
		}
		appendPiece(&s.result, text)
		if notify := s.partial; notify != nil && text != "" && !s.sealed {
			confirmed := s.result.String()
			s.mu.Unlock()
			notify(confirmed, "")
			s.mu.Lock()
		}
	}
}

func (s *continuousSink) Drain(ctx context.Context) error {
	s.mu.Lock()
	if s.err != nil {
		err := s.err
		s.mu.Unlock()
		return err
	}
	if s.closed || s.sealed {
		s.mu.Unlock()
		return openaispeech.ErrSessionEnded
	}
	s.sealed = true
	stop := context.AfterFunc(ctx, func() { s.cancel(contextError(ctx)) })
	defer stop()
	if ctx.Err() != nil {
		s.cancel(contextError(ctx))
	}
	running := s.running
	if running == nil {
		s.running = make(chan struct{})
	}
	s.mu.Unlock()
	if running == nil {
		s.consume()
	} else {
		<-running
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := contextError(ctx); err != nil {
		s.failLocked(err)
		s.final = false
	}
	if s.closed {
		return context.Canceled
	}
	return s.err
}

func (s *continuousSink) Transcript() (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.final || s.closed || s.err != nil {
		return "", false, s.err
	}
	return s.result.String(), true, nil
}
func (s *continuousSink) FinalText() (string, error) {
	text, _, err := s.Transcript()
	return text, err
}

func (s *continuousSink) Close() error {
	s.mu.Lock()
	s.closed = true
	s.partial = nil
	s.cancel(context.Canceled)
	running := s.running
	s.pending = nil
	s.result.Reset()
	s.mu.Unlock()
	if running != nil {
		<-running
	}
	return nil
}

// Choose the midpoint of the longest quiet run (at least 300 ms), or the
// quietest 100 ms when speech continues. Ties favor 30 s. This is a relative
// energy heuristic, never an endpoint or a license to discard weak samples.
func pieceCut(pcm []byte) int {
	const frame = SampleRate * 2 / 50 // 20 ms
	const lo, target, hi = 20 * 50, 30 * 50, 45 * 50
	var energy [hi - lo]int
	peak := 0
	for i := range energy {
		f := pcm[(lo+i)*frame : (lo+i+1)*frame]
		for j := 0; j < len(f); j += 2 {
			v := int(int16(binary.LittleEndian.Uint16(f[j:])))
			if v < 0 {
				v = -v
			}
			energy[i] += v
		}
		peak = max(peak, energy[i])
	}
	distance := func(i int) int { return max(i-(target-lo), target-lo-i) }
	best, run, longest, window, lowest := target-lo, 0, 0, 0, -1
	for i, e := range energy {
		window += e
		if i >= 5 {
			window -= energy[i-5]
		}
		if i >= 4 && longest == 0 && (lowest < 0 || window < lowest || window == lowest && distance(i-2) < distance(best)) {
			lowest, best = window, i-2
		}
		if e > peak/32 {
			run = 0
			continue
		}
		run++
		center := i + 1 - run/2
		if run >= 15 && (run > longest || run == longest && distance(center) < distance(best)) {
			longest, best = run, center
		}
	}
	return (lo + best) * frame
}

func appendPiece(b *strings.Builder, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	last, _ := utf8.DecodeLastRuneInString(b.String())
	first, _ := utf8.DecodeRuneInString(text)
	word := func(r rune) bool { return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) }
	if word(first) && (word(last) || strings.ContainsRune(".,!?:;", last)) {
		b.WriteByte(' ')
	}
	b.WriteString(text)
}

// WriteRecording supplies a whole offline recording before Drain. Only this
// producer can wait for a busy decoder. In particular, an 8 kHz history
// attachment may double in size when resampled to the worker's sample rate.
// A write boundary does not force a cut or finish a recognition request.
func (s *Recognizer) WriteRecording(pcm []int16) error {
	c, managed := s.Sink.(*continuousSink)
	if !managed {
		return s.TryWrite(pcm)
	}
	for len(pcm) > 0 {
		n := min(len(pcm), startPieceBytes/2)
		if err := c.TryWrite(pcm[:n]); err != nil {
			return err
		}
		pcm = pcm[n:]
		if len(pcm) > 0 {
			c.mu.Lock()
			running := c.running
			c.mu.Unlock()
			if running != nil {
				<-running
			}
		}
	}
	return nil
}
