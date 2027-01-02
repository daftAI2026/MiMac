// [INPUT] Accepted mono s16le samples and one press-scoped decoder with optional idle work.
// [OUTPUT] Disjoint sample coverage, confirmed text and optional display drafts and one final after Drain.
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
// Bound the live decoder backlog separately from optional history retention.
// Recorded tasks feed this queue incrementally through WriteRecording.
const maxOutstandingBytes = 16 << 20
const startPieceBytes = 60 * SampleRate * 2

const (
	managedPieceStartSamples = 60 * SampleRate
	managedPieceMinPending   = 30 * SampleRate
	managedPieceMinSamples   = 20 * SampleRate
	managedPieceMaxSamples   = 45 * SampleRate
	managedPiecePauseSamples = 300 * SampleRate / 1000
	pieceRecheckSamples      = SampleRate

	earlyPieceStartSamples    = 20 * SampleRate
	earlyPieceMinPending      = 15 * SampleRate
	earlyPieceWindowStart     = 10 * SampleRate
	earlyOtherWindowStart     = 8 * SampleRate
	earlyPieceWindowEnd       = 25 * SampleRate
	earlyPiecePauseSamples    = 300 * SampleRate / 1000
	earlyPieceFallbackSamples = SampleRate / 10
)

var errRecognitionBacklog = errors.New("local ASR: outstanding audio exceeds decoder backlog")
var errEarlyPiecesStarted = errors.New("local ASR: early pieces must be enabled before writing audio")
var errEarlySegmentationStarted = errors.New("local ASR: early segmentation must be enabled before writing audio")
var errEarlySegmentationEnabled = errors.New("local ASR: early segmentation is already enabled")
var errEarlySegmentationUnsupported = errors.New("local ASR: early segmentation is unsupported for this managed model")
var errEarlyPiecesUnsupported = errors.New("local ASR: early pieces require a managed Qwen model")
var errEarlyPiecesCallback = errors.New("local ASR: early pieces callback is required")

type continuousSink struct {
	planning              context.Context
	stopTail              context.CancelFunc
	ordinaryWindow        bool
	prefetch              func(context.Context, int64, []byte)
	attemptedTail         int64
	attemptedShort        int64
	pieceClaim            int64 // accepted sample count when the last successful piece was claimed
	tailDetector          pauseDetector
	shortEnd              int // optional draft prefix length in samples from the confirmed cut
	pause                 *pausePreview
	frames                *pauseFrameCache
	remoteScoring         *workerLoad
	partialMu             sync.Mutex // callbacks may inspect Transcript; never call them under mu
	caption               *captionPreview
	partial               func(string, string)
	earlyNotify           func(string, int64, int64)
	earlyEnabled          bool
	earlyWindowStart      int
	preferSparse          bool // ordinary pieces only, fixed by the selected decoder
	ctx                   context.Context
	cancel                context.CancelCauseFunc
	decode                pieceDecoder
	restart               func(context.Context, int64, error) (pieceDecoder, error)
	interrupted           error // preserve pending for Drain or the next full window
	mu                    sync.Mutex
	pending               []byte
	running               chan struct{}
	sealed, closed, final bool
	earlyStopped          bool
	request               *workerRequest
	acceptedSamples       int64
	coveredSamples        int64
	nextPieceCheck        int64
	err                   error
	result                strings.Builder
}

func newContinuousSink(parent context.Context, decode func(context.Context, []byte) (string, error)) *continuousSink {
	ctx, cancel := context.WithCancelCause(parent)
	return &continuousSink{ctx: ctx, cancel: cancel, decode: decode, earlyWindowStart: earlyPieceWindowStart}
}

func (s *continuousSink) enableEarlyPieces(notify func(string, int64, int64)) error {
	if notify == nil {
		return errEarlyPiecesCallback
	}
	return s.enableEarlySegmentation(notify)
}

func (s *continuousSink) enableEarlySegmentation(notify func(string, int64, int64)) error {
	return s.enableEarlySegmentationAt(notify, earlyPieceWindowStart)
}

func (s *continuousSink) enableEarlySegmentationAt(notify func(string, int64, int64), windowStart int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.sealed {
		return openaispeech.ErrSessionEnded
	}
	if s.acceptedSamples != 0 {
		return errEarlySegmentationStarted
	}
	if s.earlyEnabled {
		return errEarlySegmentationEnabled
	}
	s.earlyEnabled = true
	s.earlyWindowStart = windowStart
	s.earlyNotify = notify
	s.nextPieceCheck = earlyPieceStartSamples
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
	// Ignore digital silence before the first packet with audio. A large
	// first write counts in full, including any leading quiet samples.
	if p := s.caption; p != nil && p.next == 0 && hasNonZeroPCM(s.pending[off:]) {
		p.next = s.acceptedSamples + captionFirst
		if p.resume {
			p.next = s.acceptedSamples + captionStep
		}
	}
	s.acceptedSamples += int64(len(samples))
	if s.pause != nil {
		s.previewAcceptedLocked(samples)
	}
	if s.canTrackTailLocked() {
		for i, v := range samples {
			s.trackTailSample(v, off/2+i+1, s.pieceClaim+1)
		}
	}
	if s.running == nil && (s.shouldConsumeLocked() || s.tailDueLocked()) {
		s.cancelCaptionLocked()
		s.running = make(chan struct{})
		go s.consume()
	}
	s.maybeCaptionLocked()
	return nil
}

func (s *continuousSink) shouldConsumeLocked() bool {
	if s.planningEnded() {
		return false
	}
	if s.interrupted != nil {
		// A full decode window accumulated *while capture continued*. Use
		// the existing recheck cadence, never a timer or a retry loop.
		return len(s.pending) >= startPieceBytes && s.acceptedSamples >= s.nextPieceCheck
	}
	if s.earlyEnabled {
		return !s.earlyStopped && s.acceptedSamples >= s.nextPieceCheck && int64(len(s.pending)/2) >= earlyPieceMinPending
	}
	return s.acceptedSamples >= managedPieceStartSamples && int64(len(s.pending)/2) >= managedPieceMinPending &&
		s.acceptedSamples >= s.nextPieceCheck
}

func (s *continuousSink) failLocked(err error) {
	if s.err == nil {
		s.err = err
	}
	s.stopPauseLocked()
	s.cancel(err)
	s.pending = nil
	s.frames = nil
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
		if s.interrupted != nil {
			if !s.sealed && !s.shouldConsumeLocked() {
				return
			}
			if s.coveredSamples+int64(len(s.pending)/2) != s.acceptedSamples || len(s.pending) == 0 {
				s.failLocked(s.interrupted)
				return
			}
			restart, confirmed, cause := s.restart, s.coveredSamples, s.interrupted
			s.restart, s.interrupted = nil, nil
			s.mu.Unlock()
			decode, err := restart(s.ctx, confirmed, cause)
			s.mu.Lock()
			if err != nil {
				s.failLocked(err)
				return
			}
			s.decode = decode
			continue
		}
		n := len(s.pending)
		if n == 0 || (!s.sealed && !s.shouldConsumeLocked()) {
			if s.tailDueLocked() {
				start := s.coveredSamples
				if n/2 < tailWindowSamples {
					s.attemptedShort = start
					if s.shortEnd != 0 && !s.tailDetector.armed {
						n = 2 * s.shortEnd
					}
				} else {
					s.attemptedTail = start
					if !s.earlyEnabled {
						n = 2 * tailWindowSamples
					}
				}
				audio := s.pending[:n:n]
				hint, cancel := context.WithCancel(s.ctx)
				s.stopTail = cancel
				var detach func() bool
				if s.planning != nil {
					detach = context.AfterFunc(s.planning, cancel)
				}
				s.mu.Unlock()
				s.prefetch(hint, start, audio)
				if detach != nil {
					detach()
				}
				cancel()
				s.mu.Lock()
				s.stopTail = nil
				continue
			}
			s.final = s.sealed
			return
		}
		early := s.earlyEnabled
		planning := !s.sealed
		accepted := s.acceptedSamples
		pcm := s.pending[:n:n]
		// Only this consumer reads or resets frame energies. Close and Drain
		// can detach the cache while the search runs without mutating it.
		if planning && s.frames == nil {
			s.frames = s.newPauseFrames()
		}
		frames := s.frames
		s.mu.Unlock()
		switch {
		case planning:
			var cut int
			var ready bool
			if early {
				cut, ready = frames.cutFrom(pcm, s.earlyWindowStart)
			} else {
				cut, ready = frames.managedCut(pcm)
			}
			s.mu.Lock()
			// A concurrent Drain owns the entire unclaimed tail. Re-evaluate
			// under its seal before starting any further recognition.
			if s.sealed || s.closed || s.err != nil || s.planningEnded() {
				continue
			}
			if !ready {
				s.nextPieceCheck = accepted + pieceRecheckSamples
				continue
			}
			n = cut
			s.mu.Unlock()
		case early:
			n = min(n, startPieceBytes)
		case n >= startPieceBytes && s.preferSparse:
			// A full pending window also has a bounded cut during Drain.
			full := pauseFrameCache{preferSparse: true}
			n, _ = full.managedCut(pcm[:startPieceBytes])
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
			// A local process exit is distinct from a rejection. Keep the
			// confirmed prefix and the entire unclaimed suffix in their current
			// buffers. New work may never inherit the old preview or its tail.
			if s.restart != nil && s.coveredSamples > 0 && !s.closed && s.err == nil && s.ctx.Err() == nil && (unexpectedExit(err) || retiredTailExit(s.request, err)) {
				s.stopPauseLocked()
				s.prefetch = nil
				s.nextPieceCheck = s.acceptedSamples + pieceRecheckSamples
				s.frames = nil
				s.interrupted = err
				continue
			}
			// A recoverable piece rejection leaves the samples unclaimed.
			// Only Drain may try the remaining audio. Never resubmit to a failed
			// worker, after cancellation, or once a deadline expired.
			if planning && early && s.canDeferPiece(err) {
				s.earlyStopped = true
				s.frames = nil
				continue
			}
			s.failLocked(err)
			return
		}
		if s.frames != nil {
			s.frames.reset()
		}
		s.pending = s.pending[n:]
		if len(s.pending) == 0 {
			s.pending = nil
		}
		s.coveredSamples += int64(n / 2)
		s.tailDetector = pauseDetector{}
		s.shortEnd = 0
		// Keep the request clock separate from the confirmed PCM boundary.
		s.pieceClaim = accepted
		// Some or all of the new pause may have arrived while the previous
		// decode was in flight. Seed the detector once at the confirmed cut.
		// Never scan the backlog when the next piece or Drain is due.
		if s.canTrackTailLocked() && !s.shouldConsumeLocked() {
			// A brief gap that has already closed while the worker was busy
			// cannot trigger an early hint. Rebuild the frame history and
			// keep the normal pacing boundary for this backlog only.
			earliestGapEnd := accepted + continuousHintInterval
			for i := 0; i < len(s.pending); i += 2 {
				s.trackTailSample(int16(binary.LittleEndian.Uint16(s.pending[i:])), i/2+1, earliestGapEnd)
			}
		}
		grew := appendPiece(&s.result, text)
		if planning && early && !s.sealed && !s.planningEnded() && grew && s.earlyNotify != nil {
			notify := s.earlyNotify
			confirmed, covered, accepted := s.result.String(), s.coveredSamples, s.acceptedSamples
			s.mu.Unlock()
			notify(confirmed, covered, accepted)
			s.mu.Lock()
		}
		if notify := s.partial; notify != nil && grew && !s.sealed {
			confirmed := s.result.String()
			s.mu.Unlock()
			s.partialMu.Lock()
			notify(confirmed, "")
			s.partialMu.Unlock()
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
	s.cancelCaptionLocked()
	if s.stopTail != nil {
		s.stopTail()
	}
	s.frames = nil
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
	s.cancelCaptionLocked()
	s.stopPauseLocked()
	s.partial = nil
	s.earlyNotify = nil
	s.cancel(context.Canceled)
	running := s.running
	s.pending = nil
	s.frames = nil
	s.result.Reset()
	s.mu.Unlock()
	if running != nil {
		<-running
	}
	return nil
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
