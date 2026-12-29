// [INPUT] One live early-segmentation press and the unclaimed PCM after a successful cut.
// [OUTPUT] Optional, single-use acoustic window identity for the next piece or final.
// [POS] Same serial consumer and worker. Never supplies text or advances the audio cursor.
package localasr

import "context"

// v1 covers one 800-frame window plus a frame of right context for the
// frontend. The worker compares the complete normalized features again.
const tailWindowSamples = 8*SampleRate + SampleRate/50

type tailWindow struct {
	start      int64
	generation uint64
	id         string
}

func (r *workerRequest) takeTailWindow(generation uint64, samples int) string {
	w := r.tail
	r.tail = tailWindow{}
	if w.start <= 0 || w.start != int64(r.audio.ReceivedSamples) || w.generation != generation ||
		r.options.Prompt != "" || samples < tailWindowSamples {
		return ""
	}
	return w.id
}

// BindPiecePlanning closes admission on the release edge, before the final
// short source read. Authoritative, already claimed audio still drains.
func (r *Recognizer) BindPiecePlanning(life context.Context) {
	c, ok := r.Sink.(*continuousSink)
	if !ok || life == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acceptedSamples == 0 && !c.closed && !c.sealed && c.planning == nil {
		c.planning = life
	}
}

func (s *continuousSink) planningEnded() bool {
	return s.planning != nil && s.planning.Err() != nil
}

func (s *continuousSink) canTrackTailLocked() bool {
	return s.prefetch != nil && s.earlyEnabled && !s.earlyStopped && !s.sealed &&
		s.coveredSamples > s.attemptedTail && len(s.pending) <= 2*earlyPieceMinPending && !s.planningEnded()
}

// Wait for a new pause after the first complete window. A later louder
// syllable can change the normalized log-mel floor across that whole window.
func (s *continuousSink) tailDueLocked() bool {
	if !s.canTrackTailLocked() || !s.tailDetector.armed {
		return false
	}
	quietStart := len(s.pending)/2 - s.tailDetector.quiet*pauseFrameSamples - s.tailDetector.frame
	return quietStart >= tailWindowSamples
}

// The worker acknowledges receipt before optional encoding. There is no
// preview decoder, text callback or outstanding reply for Final to cancel.
func (r *Runtime) prefetchTail(ctx context.Context, load *workerLoad, owner *workerRequest, start int64, pcm []byte) {
	r.mu.Lock()
	req, err := r.previewRequestLocked(ctx, load, maxPreviewGrace)
	if err != nil || !load.worker.supportsTail || !owner.issued.Load() ||
		start != int64(owner.audio.ReceivedSamples) || owner.options.Prompt != "" {
		r.mu.Unlock()
		return
	}
	req.options.prefetch = true
	r.mu.Unlock()
	if _, err = r.transcribeRequest(ctx, pcm, load, req); err != nil || req.windowID == "" || !req.issued.Load() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.load == load && load.epoch == req.epoch && int64(owner.audio.ReceivedSamples) == start {
		owner.tail = tailWindow{start: start, generation: load.generation, id: req.windowID}
	}
}
