// [INPUT] Accepted mono s16le samples and one press-scoped managed decoder.
// [OUTPUT] Disjoint sample coverage, growing text updates and one final after Drain.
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

const (
	managedPieceStartSamples   = 60 * SampleRate
	managedPieceMinPending     = 30 * SampleRate
	managedPieceMinSamples     = 20 * SampleRate
	managedPieceMaxSamples     = 45 * SampleRate
	managedPiecePauseSamples   = 300 * SampleRate / 1000
	managedPieceRecheckSamples = SampleRate

	earlyPieceStartSamples    = 20 * SampleRate
	earlyPieceMinPending      = 15 * SampleRate
	earlyPieceWindowStart     = 10 * SampleRate
	earlyPieceWindowEnd       = 25 * SampleRate
	earlyPiecePauseSamples    = 300 * SampleRate / 1000
	earlyPieceFallbackSamples = SampleRate / 10
	earlyPieceRecheckSamples  = SampleRate
)

var errRecognitionBacklog = errors.New("local ASR: outstanding audio exceeds decoder backlog")
var errEarlyPiecesStarted = errors.New("local ASR: early pieces must be enabled before writing audio")
var errEarlyPiecesEnabled = errors.New("local ASR: early pieces are already enabled")
var errEarlyPiecesCallback = errors.New("local ASR: early pieces callback is required")

type continuousSink struct {
	pause                 *pausePreview
	partial               func(string, string)
	earlyNotify           func(string, int64, int64)
	ctx                   context.Context
	cancel                context.CancelCauseFunc
	decode                func(context.Context, []byte) (string, error)
	mu                    sync.Mutex
	pending               []byte
	running               chan struct{}
	sealed, closed, final bool
	earlyStopped          bool
	request               *workerRequest
	acceptedSamples       int64
	coveredSamples        int64
	nextPieceCheck        int64
	nextEarlyCheck        int64
	err                   error
	result                strings.Builder
}

func newContinuousSink(parent context.Context, decode func(context.Context, []byte) (string, error)) *continuousSink {
	ctx, cancel := context.WithCancelCause(parent)
	return &continuousSink{ctx: ctx, cancel: cancel, decode: decode}
}

func (s *continuousSink) enableEarlyPieces(notify func(string, int64, int64)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if notify == nil {
		return errEarlyPiecesCallback
	}
	if s.closed || s.sealed {
		return openaispeech.ErrSessionEnded
	}
	if s.acceptedSamples != 0 {
		return errEarlyPiecesStarted
	}
	if s.earlyNotify != nil {
		return errEarlyPiecesEnabled
	}
	s.earlyNotify = notify
	s.nextEarlyCheck = earlyPieceStartSamples
	return nil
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
	s.acceptedSamples += int64(len(samples))
	if s.pause != nil {
		s.previewAcceptedLocked(samples)
	}
	if s.running == nil && s.shouldConsumeLocked() {
		s.running = make(chan struct{})
		go s.consume()
	}
	return nil
}

func (s *continuousSink) shouldConsumeLocked() bool {
	if s.earlyNotify != nil {
		return !s.earlyStopped && s.acceptedSamples >= s.nextEarlyCheck && int64(len(s.pending)/2) >= earlyPieceMinPending
	}
	return s.acceptedSamples >= managedPieceStartSamples && int64(len(s.pending)/2) >= managedPieceMinPending &&
		(s.nextPieceCheck == 0 || s.acceptedSamples >= s.nextPieceCheck)
}

func (s *continuousSink) failLocked(err error) {
	if s.err == nil {
		s.err = err
	}
	s.stopPauseLocked()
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
		if n == 0 || (!s.sealed && !s.shouldConsumeLocked()) {
			s.final = s.sealed
			return
		}
		early := s.earlyNotify != nil
		planning := early && !s.sealed
		sealed := s.sealed
		accepted := s.acceptedSamples
		pcm := s.pending[:n:n]
		s.mu.Unlock()
		switch {
		case planning:
			cut, ready := earlyPieceCut(pcm)
			s.mu.Lock()
			// Recheck after the unlocked search. If Drain arrived first, plan
			// nothing and restart with the entire remaining input under the seal.
			if s.sealed || s.closed || s.err != nil {
				continue
			}
			if !ready {
				s.nextEarlyCheck = accepted + earlyPieceRecheckSamples
				// A write during the search may already have crossed the next check.
				continue
			}
			n = cut
			s.mu.Unlock()
		case early:
			// Bound each decoder request even if the producer outran it.
			n = min(n, startPieceBytes)
		case !sealed:
			checkBytes := min(n, managedPieceMaxSamples*2)
			cut, ready := managedPieceCut(pcm[:checkBytes])
			s.mu.Lock()
			// A seal or cancellation during the unlocked search owns the next
			// decision. Restart so Drain keeps its existing final-piece rules.
			if s.sealed || s.closed || s.err != nil {
				continue
			}
			if !ready {
				s.nextPieceCheck = accepted + managedPieceRecheckSamples
				continue
			}
			n = cut
			s.nextPieceCheck = 0
			s.mu.Unlock()
		case n >= startPieceBytes:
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
			// A recoverable piece rejection leaves the samples unclaimed.
			// Only Drain may try the remaining audio. Never resubmit to a failed
			// worker, after cancellation, or once a deadline expired.
			if planning && s.canDeferPiece(err) {
				s.earlyStopped = true
				continue
			}
			s.failLocked(err)
			return
		}
		s.pending = s.pending[n:]
		if len(s.pending) == 0 {
			s.pending = nil
		}
		s.coveredSamples += int64(n / 2)
		grew := appendPiece(&s.result, text)
		if planning && !s.sealed && grew {
			notify := s.earlyNotify
			confirmed, covered, accepted := s.result.String(), s.coveredSamples, s.acceptedSamples
			s.mu.Unlock()
			notify(confirmed, covered, accepted)
			s.mu.Lock()
		}
		if notify := s.partial; notify != nil && grew && !s.sealed {
			confirmed := s.result.String()
			s.mu.Unlock()
			notify(confirmed, "")
			s.mu.Lock()
		}
	}
}

func (s *continuousSink) canDeferPiece(err error) bool {
	if s.ctx.Err() != nil || s.request != nil && s.request.issued.Load() {
		return false
	}
	if _, failed := FailureInfo(err); failed {
		return false
	}
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, ErrWorkerGenerationInvalid) && !errors.Is(err, ErrWorkerExited) &&
		!errors.Is(err, errRuntimeClosed) && !errors.Is(err, ErrWorkerProtocolCancelled)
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
	s.stopPauseLocked()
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
	s.stopPauseLocked()
	s.partial = nil
	s.earlyNotify = nil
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

// earlyPieceCut looks only at the leading 10–25 seconds of pending audio.
// An open quiet tail may be the end of the recording. Prefer a completed
// pause so Stop need not decode an isolated silent remainder. At the search
// ceiling the bounded low-energy fallback still guarantees progress.
func earlyPieceCut(pcm []byte) (int, bool) {
	const frameSamples = SampleRate / 50 // 20 ms
	const minFrames = earlyPiecePauseSamples / frameSamples
	const fallbackFrames = earlyPieceFallbackSamples / frameSamples
	samples := len(pcm) / 2
	if samples < earlyPieceMinPending {
		return 0, false
	}
	start := earlyPieceWindowStart / frameSamples
	end := min(earlyPieceWindowEnd/frameSamples, samples/frameSamples)
	if end <= start {
		return 0, false
	}
	energy := make([]int64, end-start)
	peak := int64(0)
	for i := range energy {
		begin := (start + i) * frameSamples * 2
		frame := pcm[begin : begin+frameSamples*2]
		for j := 0; j < len(frame); j += 2 {
			v := int64(int16(binary.LittleEndian.Uint16(frame[j:])))
			if v < 0 {
				v = -v
			}
			energy[i] += v
		}
		peak = max(peak, energy[i])
	}
	threshold := peak / 32
	best, bestRun := -1, 0
	for i := 0; i < len(energy); {
		if energy[i] > threshold {
			i++
			continue
		}
		j := i + 1
		for j < len(energy) && energy[j] <= threshold {
			j++
		}
		closed := j < len(energy) || samples > earlyPieceWindowEnd
		if run := j - i; closed && run >= minFrames && run > bestRun {
			best, bestRun = i+(run/2), run
		}
		i = j
	}
	if best >= 0 {
		return (start + best) * frameSamples * 2, true
	}
	if samples < earlyPieceWindowEnd {
		return 0, false
	}
	bestWindow, lowest := 0, int64(-1)
	var sum int64
	for i := 0; i < fallbackFrames; i++ {
		sum += energy[i]
	}
	lowest = sum
	for i := 1; i+fallbackFrames <= len(energy); i++ {
		sum += energy[i+fallbackFrames-1] - energy[i-1]
		if sum < lowest {
			bestWindow, lowest = i, sum
		}
	}
	return ((start+bestWindow)*frameSamples + earlyPieceFallbackSamples/2) * 2, true
}

// managedPieceCut prefers a completed low-energy pause between 20 and 45
// seconds. An open quiet tail is left alone while more capture may arrive.
// At 45 seconds, retain pieceCut's existing near-30-second fallback.
func managedPieceCut(pcm []byte) (int, bool) {
	const frameSamples = SampleRate / 50 // 20 ms
	const minFrames = managedPiecePauseSamples / frameSamples
	const minFrame = managedPieceMinSamples / frameSamples
	const maxFrame = managedPieceMaxSamples / frameSamples
	const targetFrame = 30 * 50
	const lookStartFrame = minFrame - minFrames
	samples := len(pcm) / 2
	endFrame := min(samples, managedPieceMaxSamples) / frameSamples
	if endFrame <= minFrame {
		return 0, false
	}
	energy := make([]int64, endFrame-lookStartFrame)
	peak := int64(0)
	for i := range energy {
		frameIndex := lookStartFrame + i
		begin := frameIndex * frameSamples * 2
		frame := pcm[begin : begin+frameSamples*2]
		for j := 0; j < len(frame); j += 2 {
			v := int64(int16(binary.LittleEndian.Uint16(frame[j:])))
			if v < 0 {
				v = -v
			}
			energy[i] += v
		}
		if frameIndex >= minFrame {
			peak = max(peak, energy[i])
		}
	}
	threshold := peak / 32
	best, bestRun := -1, 0
	bestDistance := maxFrame
	for i := 0; i < len(energy); {
		if energy[i] > threshold {
			i++
			continue
		}
		j := i + 1
		for j < len(energy) && energy[j] <= threshold {
			j++
		}
		run := j - i
		center := lookStartFrame + i + run/2
		closed := j < len(energy)
		if closed && run >= minFrames && center >= minFrame && center <= maxFrame {
			distance := center - targetFrame
			if distance < 0 {
				distance = -distance
			}
			if run > bestRun || run == bestRun && distance < bestDistance {
				best, bestRun, bestDistance = center, run, distance
			}
		}
		i = j
	}
	if best >= 0 {
		return best * frameSamples * 2, true
	}
	if samples < managedPieceMaxSamples {
		return 0, false
	}
	return pieceCut(pcm[:managedPieceMaxSamples*2]), true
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

func appendPiece(b *strings.Builder, text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(b.String())
	first, _ := utf8.DecodeRuneInString(text)
	word := func(r rune) bool { return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) }
	if word(first) && (word(last) || strings.ContainsRune(".,!?:;", last)) {
		b.WriteByte(' ')
	}
	b.WriteString(text)
	return true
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
