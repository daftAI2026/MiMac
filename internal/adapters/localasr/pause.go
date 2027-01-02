// [INPUT] Accepted samples and worker readiness on an opt-in managed press.
// [OUTPUT] Unprompted preview, matching acoustic windows and one same-press draft for a supporting worker.
// [POS] Before the first long piece. Never consumes or finalizes any audio.
package localasr

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Check the worker protocol limits before retaining a guess.
func validPreviewDraft(text string) bool {
	return text != "" && len(text) <= maxDraftBytes && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

// Only a preview from the same append-only prefix can lend a draft.
// The worker still receives all authoritative samples and verifies the tokens.
type pauseDraft struct {
	start      int64 // absolute sample at the start of the preview
	generation uint64
	samples    int
	text       string
	windowID   string
}

// Called under Runtime.mu. A shorter cut or a replacement worker consumes
// eligibility too, so no subsequent tail can inherit a different prefix.
func (r *workerRequest) takePreview(generation uint64, samples int) pauseDraft {
	d := r.preview
	r.preview = pauseDraft{}
	if int64(r.audio.ReceivedSamples) != d.start || d.generation != generation || d.samples <= 0 || d.samples > samples {
		return pauseDraft{}
	}
	// A final prompt changes text decoding only. Keep a complete acoustic
	// reference from the same press but never verify an unprompted draft.
	if r.options.prompted() {
		if d.samples < tailWindowSamples || d.windowID == "" {
			return pauseDraft{}
		}
		d.text = ""
	}
	// A later tail prefetch can have replaced the caption window.
	if d.start != 0 && (d.windowID == "" || r.tail.id != d.windowID || r.tail.start != d.start || r.tail.generation != generation || r.tail.shortSamples != 0) {
		return pauseDraft{}
	}
	return d
}

type pausePreview struct {
	ctx      context.Context
	cancel   context.CancelFunc
	decode   func(context.Context, []byte)
	ready    <-chan struct{}
	watching bool
	busy     atomic.Bool
	pauseDetector
}

type pauseDetector struct {
	armed        bool
	energy, peak int64
	frame, quiet int
}

// EnablePausePreview observes the accumulated audio only while early pieces
// have not started. Stop cancels ctx before the host starts draining audio.
// notify runs off the input thread. It must respect cancellation and may
// only offer a candidate, never publish text.
func (s *Recognizer) EnablePausePreview(ctx context.Context, notify func(context.Context, string)) error {
	c, ok := s.Sink.(*continuousSink)
	if !ok || s.runtime == nil || s.load == nil || !managedQwenModel(s.load.model) || notify == nil || ctx == nil {
		return errors.New("local ASR: pause preview unavailable")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.earlyNotify == nil || c.pause != nil || c.acceptedSamples != 0 || c.sealed || c.closed || ctx.Err() != nil {
		return errEarlyPiecesStarted
	}
	life, cancel := context.WithCancel(ctx)
	rt, load := s.runtime, s.load
	c.pause = &pausePreview{ctx: life, cancel: cancel, ready: load.done, decode: func(ctx context.Context, pcm []byte) {
		rt.mu.Lock()
		request, err := rt.previewRequestLocked(ctx, load, 80*time.Millisecond)
		if err == nil && load.worker.supportsWindows && s.request != nil &&
			s.request.audio.ReceivedSamples == 0 && (!s.request.options.prompted() || len(pcm)/2 >= tailWindowSamples) {
			// The encoder can acknowledge cancellation only between graphs.
			// Cancel immediately but allow its terminal to arrive before
			// replacing a healthy worker and cold-starting Final.
			request.grace = maxPreviewGrace
			request.options.retainWindows = true
			prior := s.request.preview
			if prior.generation == load.generation && prior.samples <= len(pcm)/2 {
				request.options.windowParent = prior.windowID
			}
		}
		rt.mu.Unlock()
		if err != nil {
			return
		}
		request.refreshOwner = s.request
		// pending is append-only. Use its frozen prefix without another PCM sink.
		text, err := rt.transcribeRequest(ctx, pcm, load, request)
		if err == nil && ctx.Err() == nil {
			// A completed encoder window can be handed off even when the
			// decoder returns no text or cannot verify speculative tokens.
			rt.mu.Lock()
			if ctx.Err() == nil && rt.load == load && s.request != nil &&
				s.request.audio.ReceivedSamples == 0 && load.epoch == request.epoch {
				prefix := pauseDraft{generation: load.generation, samples: len(pcm) / 2, windowID: request.windowID}
				if !s.request.options.prompted() && load.worker.supportsDraft && validPreviewDraft(text) {
					prefix.text = text
				}
				s.request.preview = prefix
			}
			rt.mu.Unlock()
			if text != "" && ctx.Err() == nil {
				notify(ctx, text)
			}
		}
	}}
	return nil
}

// At 16 kHz, exactly 25 complete quiet frames after speech arm one preview.
// Keep fractional frames across writes. A pause has no effect on the final cut.
func (p *pausePreview) observe(samples []int16) bool {
	if len(samples) == 0 {
		return false
	}
	p.track(samples, 25)
	if !p.armed {
		return false
	}
	// A write and the cold-start watcher can both observe readiness.
	// The sink lock serializes their claim on the same pause.
	if p.ready != nil {
		select {
		case <-p.ready:
		default:
			return false
		}
	}
	p.armed = false
	return true
}

func (p *pauseDetector) track(samples []int16, threshold int) {
	for _, v := range samples {
		p.trackSample(v, threshold)
	}
}

// trackSample returns the length in frames of a quiet run only on the first
// completed active frame after it. An open run is still governed by threshold.
func (p *pauseDetector) trackSample(v int16, threshold int) int {
	const frameSamples = SampleRate / 50
	n := int64(v)
	if n < 0 {
		n = -n
	}
	p.energy += n
	p.frame++
	if p.frame < frameSamples {
		return 0
	}
	closed := 0
	p.peak = max(p.peak, p.energy)
	if p.peak > 0 && p.energy <= p.peak/32 {
		p.quiet++
		if p.quiet == threshold {
			p.armed = true
		}
	} else {
		closed = p.quiet
		p.quiet = 0
		p.armed = false
	}
	p.energy, p.frame = 0, 0
	return closed
}

func (s *continuousSink) stopPauseLocked() {
	if p := s.pause; p != nil {
		s.pause = nil
		p.cancel()
	}
}

func (s *continuousSink) previewAcceptedLocked(samples []int16) {
	p := s.pause
	if s.acceptedSamples >= earlyPieceStartSamples || p.ctx.Err() != nil {
		s.stopPauseLocked()
		return
	}
	if p.observe(samples) {
		s.launchPreviewLocked(p)
	} else if p.armed && !p.watching {
		// Only the first qualified pause that finds a cold worker needs
		// a waiter. No timer, queued snapshot or new model request.
		p.watching = true
		go s.previewWhenReady(p)
	}
}

func (s *continuousSink) previewWhenReady(p *pausePreview) {
	select {
	case <-s.ctx.Done():
		return
	case <-p.ctx.Done():
		return
	case <-p.ready:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Stop, Drain or a long piece can detach the subscription. A resumed
	// voice disarms the pause even when the worker finishes loading.
	if s.pause != p || !p.armed || s.ctx.Err() != nil || p.ctx.Err() != nil {
		return
	}
	p.armed = false
	s.launchPreviewLocked(p)
}

func (s *continuousSink) launchPreviewLocked(p *pausePreview) {
	// A preview launched inside the handoff budget can still be running
	// when the first piece takes the worker, forcing a cold restart.
	// Decline only new speculation. Never wait or advance the PCM cursor.
	const handoffSamples = int64(maxPreviewGrace * SampleRate / time.Second)
	if s.acceptedSamples >= earlyPieceStartSamples-handoffSamples {
		return
	}
	if !p.busy.CompareAndSwap(false, true) {
		return
	}
	pcm := s.pending[:len(s.pending):len(s.pending)]
	go func() {
		defer p.busy.Store(false)
		if p.ctx.Err() == nil {
			p.decode(p.ctx, pcm)
		}
	}()
}

// PausePreviewExpired checks accepted audio after Drain. The first piece
// callback can be suppressed when Stop arrives during its decode.
func (s *Recognizer) PausePreviewExpired() bool {
	c, ok := s.Sink.(*continuousSink)
	if !ok {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acceptedSamples >= earlyPieceStartSamples
}
