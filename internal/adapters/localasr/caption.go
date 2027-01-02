// [INPUT] Managed Qwen press, subscribed display and append-only pending PCM.
// [OUTPUT] Replaceable display text and an optional verified-decoding hint, never a final.
// [POS] Low-priority work on the same worker and sample clock.
package localasr

import (
	"context"
	"strings"
	"unicode"
)

const (
	captionFirst  = 3 * SampleRate / 10
	captionStep   = SampleRate
	captionWindow = 6 * SampleRate
)

type captionPreview struct {
	ready  <-chan struct{}
	decode pieceDecoder
	next   int64 // zero while waiting for the next non-silent packet
	resume bool  // only the start of a press gets the shorter first interval
	cancel context.CancelFunc
}

func (s *Recognizer) newCaptionPreview(sink *continuousSink) *captionPreview {
	if s.load == nil || s.runtime == nil || !managedQwenModel(s.load.model) {
		return nil
	}
	rt, load, owner := s.runtime, s.load, s.request
	return &captionPreview{ready: load.done, decode: func(ctx context.Context, pcm []byte) (string, error) {
		rt.mu.Lock()
		req, err := rt.previewRequestLocked(ctx, load, maxPreviewGrace)
		// Only a continuous, post-cut snapshot can borrow a tail window.
		// A normal rolling caption is shorter than the minimum window.
		var start int64
		if err != nil {
			rt.mu.Unlock()
			return "", err
		}
		req.refreshOwner = owner
		if len(pcm)/2 >= tailWindowSamples && owner != nil && load.worker.supportsWindows {
			start = int64(owner.audio.ReceivedSamples)
			if start > 0 {
				req.options.retainWindows = true
				if prior := owner.tail; prior.start == start && prior.generation == load.generation && prior.shortSamples == 0 {
					req.options.windowParent = prior.id
				}
			}
		}
		rt.mu.Unlock()
		if start > 0 {
			// This decode already asks for the same acoustic window. An
			// optional pause prefetch must not cancel it and start over.
			// Pieces and release still preempt both kinds of preview.
			sink.mu.Lock()
			if ctx.Err() == nil && sink.coveredSamples == start {
				sink.attemptedTail = start
			}
			sink.mu.Unlock()
		}
		text, err := rt.transcribeRequest(ctx, pcm, load, req)
		if start > 0 && err == nil && req.windowID != "" && ctx.Err() == nil {
			rt.mu.Lock()
			if ctx.Err() == nil && rt.load == load && load.epoch == req.epoch && int64(owner.audio.ReceivedSamples) == start {
				owner.tail = tailWindow{start: start, generation: load.generation, id: req.windowID}
				// Only these full, cut-aligned snapshots can supply tokens. The
				// worker verifies them against all audio, including the last read.
				if !owner.options.prompted() && validPreviewDraft(text) {
					owner.preview = pauseDraft{start: start, generation: load.generation, samples: len(pcm) / 2, text: text, windowID: req.windowID}
				}
			}
			rt.mu.Unlock()
		}
		return text, err
	}}
}

// No request queue. A cold worker snapshots the latest eligible audio.
// A planned piece, prefetch or release takes priority over captions.
func (s *continuousSink) maybeCaptionLocked() {
	p := s.caption
	if p == nil || s.err != nil || s.closed || s.sealed || s.ctx.Err() != nil || p.cancel != nil || s.partial == nil || s.running != nil || s.interrupted != nil ||
		s.planningEnded() || p.next == 0 || s.acceptedSamples < p.next ||
		(s.coveredSamples > 0 && s.acceptedSamples-s.coveredSamples < captionStep) ||
		(s.pause != nil && s.pause.busy.Load()) {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	p.cancel = cancel
	var detach func() bool
	if s.planning != nil {
		detach = context.AfterFunc(s.planning, cancel)
	}
	go func() {
		defer func() {
			if detach != nil {
				detach()
			}
			cancel()
			s.mu.Lock()
			p.cancel = nil
			// Coalesce audio received during inference into at most one fresh snapshot.
			if s.caption == p {
				s.maybeCaptionLocked()
			}
			s.mu.Unlock()
		}()
		select {
		case <-ctx.Done():
			return
		case <-p.ready:
		}
		s.mu.Lock()
		if s.caption != p || s.closed || s.sealed || s.running != nil || s.planningEnded() || ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		covered := s.coveredSamples
		p.next = s.acceptedSamples + captionStep
		// Bound work even when the speaker never pauses. The ingress queue
		// only appends. Holding this slice leaves the authoritative cursor alone.
		n := len(s.pending)
		start := max(0, n-2*captionWindow)
		// Reuse the same prefix from the confirmed cut while the first
		// acoustic window can still be handed to the next final request.
		if covered > 0 && s.prefetch != nil && n >= 2*tailWindowSamples && n <= 2*earlyPieceMinPending {
			start = 0
		}
		pcm := s.pending[start:n:n]
		s.mu.Unlock()
		// Complete a word at the preceding boundary, but skip sustained silence.
		const recentBytes = 2 * (captionStep + earlyPiecePauseSamples)
		if !hasNonZeroPCM(pcm[max(0, len(pcm)-recentBytes):]) {
			// Do not poll a silent stream. A write racing this scan already
			// owns the next interval and may have brought new speech.
			s.mu.Lock()
			if s.acceptedSamples == p.next-captionStep {
				p.next, p.resume = 0, true
			}
			s.mu.Unlock()
			return
		}
		if start > 0 {
			pcm = captionTail(pcm)
		}
		draft, err := p.decode(ctx, pcm)
		if err != nil || ctx.Err() != nil || !hasCaptionContent(draft) {
			return
		}
		s.partialMu.Lock()
		defer s.partialMu.Unlock()
		s.mu.Lock()
		valid := s.caption == p && !s.closed && !s.sealed && !s.planningEnded() &&
			ctx.Err() == nil && s.coveredSamples == covered && s.err == nil
		notify, stable := s.partial, s.result.String()
		s.mu.Unlock()
		if valid && notify != nil {
			// A rolling tail is not contiguous with an older committed prefix.
			if start != 0 {
				stable = ""
			}
			notify(stable, draft)
		}
	}()
}

// Very short audio can yield punctuation alone. Do not open a caption
// window or replace readable text until the recognizer has content.
func hasCaptionContent(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsSymbol(r)
	}) >= 0
}

func (s *continuousSink) cancelCaptionLocked() {
	if p := s.caption; p != nil && p.cancel != nil {
		p.cancel()
	}
}

// If the left edge sliced through speech, start inside the first nearby
// pause. Limit the search to the oldest two seconds of this six-second view.
// This measurement is off the input thread and cannot change the piece cache.
func captionTail(pcm []byte) []byte {
	const gap = earlyPiecePauseSamples / pauseFrameSamples
	var frames pauseFrameCache
	energy := frames.measure(pcm, 0, 0, min(2*SampleRate, len(pcm)/2)/pauseFrameSamples)
	threshold := frames.speechPeak() / 32
	if threshold == 0 {
		return pcm
	}
	quiet := 0
	for i, v := range energy {
		if v > threshold {
			quiet = 0
			continue
		}
		quiet++
		if quiet == gap {
			if i+1 == gap {
				break
			}
			return pcm[(i+1-gap/2)*pauseFrameSamples*2:]
		}
	}
	return pcm
}
