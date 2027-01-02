// [INPUT] One live managed press and the unclaimed PCM after a successful cut.
// [OUTPUT] Optional, single-use window or speculative token identity for the next piece or final.
// [POS] Same serial consumer and worker. Never supplies text or advances the audio cursor.
package localasr

import (
	"context"
	"strconv"
)

// AcousticWindowStats counts successful foreground requests after a cut.
// Eligible is the number with enough audio for a complete window, Parents
// is the subset sent with a long-window reference. Only an explicit worker
// count can distinguish a miss from an unknown result. One hit may reuse
// more than one window. Never include speculative short-token handoffs.
type AcousticWindowStats struct {
	Eligible, Parents, Reported, Hits, Reused uint64
	// Unattributed misses (including legacy workers) stay outside these counters.
	MissEmpty, MissOwner, MissShort, MissFeatures uint64
}

func (s *AcousticWindowStats) record(raw, reason []byte) {
	s.Parents++
	n, err := strconv.ParseUint(string(raw), 10, 32)
	if err != nil {
		return
	}
	s.Reported++
	if n > 0 {
		s.Hits++
		s.Reused += n
		return
	}
	switch string(reason) {
	case `"empty"`:
		s.MissEmpty++
	case `"owner"`:
		s.MissOwner++
	case `"short"`:
		s.MissShort++
	case `"features"`:
		s.MissFeatures++
	}
}

// ShortTailStats counts successful foreground handoffs within one press.
// Reported distinguishes an explicit zero from absent or unusable counters.
// Only the worker can confirm that a token was verified or accepted.
type ShortTailStats struct {
	Parents, Reported, Checked, Kept uint64
}

func (s *ShortTailStats) record(response workerResponse) {
	s.Parents++
	checked, e1 := strconv.ParseUint(string(response.DraftChecked), 10, 32)
	kept, e2 := strconv.ParseUint(string(response.DraftKept), 10, 32)
	if e1 != nil || e2 != nil || kept > checked {
		return
	}
	s.Reported++
	s.Checked += checked
	s.Kept += kept
}

// v1 covers one 800-frame window plus a frame of right context for the
// frontend. The worker compares the complete normalized features again.
const tailWindowSamples = 8*SampleRate + SampleRate/50
const shortTailMinSamples = 2 * SampleRate    // minimum PCM the worker accepts from the cut
const continuousHintInterval = 2 * SampleRate // pace unpaused speech from the foreground claim

type tailWindow struct {
	start        int64
	generation   uint64
	id           string
	shortSamples int // nonzero only for a speculative token prefix
}

func (r *workerRequest) takeTailWindow(generation uint64, samples int) string {
	w := r.tail
	r.tail = tailWindow{}
	required := tailWindowSamples
	if w.shortSamples != 0 {
		required = w.shortSamples
		if r.options.prompted() || required < shortTailMinSamples || required >= tailWindowSamples {
			return ""
		}
	}
	if w.start <= 0 || w.start != int64(r.audio.ReceivedSamples) || w.generation != generation ||
		samples < required {
		return ""
	}
	return w.id
}

// BindPiecePlanning closes admission on the release edge, before the final
// short source read. Authoritative, already claimed audio still drains.
func (r *Recognizer) BindPiecePlanning(life context.Context, ordinaryWindow bool) {
	c, ok := r.Sink.(*continuousSink)
	if !ok || life == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acceptedSamples == 0 && !c.closed && !c.sealed && c.planning == nil {
		c.planning = life
		c.ordinaryWindow = ordinaryWindow
	}
}

func (s *continuousSink) planningEnded() bool {
	return s.planning != nil && s.planning.Err() != nil
}

func (s *continuousSink) canTrackTailLocked() bool {
	return s.prefetch != nil && s.earlyEnabled && !s.earlyStopped && !s.sealed &&
		s.coveredSamples > s.attemptedTail && len(s.pending) <= 2*earlyPieceMinPending && !s.planningEnded()
}

// Resuming speech gives the idle worker an earlier opportunity without
// speculating on every brief silence just before release. Only lend the
// prefix through the gap, independent of how much new speech arrived with it.
func (s *continuousSink) trackTailSample(v int16, end int, earliestGapEnd int64) {
	const resumedGapFrames = 120 * SampleRate / 1000 / pauseFrameSamples
	closed := s.tailDetector.trackSample(v, earlyPiecePauseSamples/pauseFrameSamples)
	if closed < resumedGapFrames || s.shortEnd != 0 || s.attemptedShort >= s.coveredSamples {
		return
	}
	prefix := end - pauseFrameSamples
	if prefix >= shortTailMinSamples && prefix < tailWindowSamples && s.coveredSamples+int64(prefix) >= earliestGapEnd {
		s.shortEnd = prefix
	}
}

// Only the serial consumer can spend this opportunity. A gap can release a
// useful prefix as soon as the worker is free. Continuous speech also gets
// one opportunity, without requiring a pause or arming a timer at Stop.
func (s *continuousSink) tailDueLocked() bool {
	// An optional hint must never cancel a display request. The next audio
	// write will recheck, and an aligned caption can provide the window.
	if s.caption != nil && s.caption.cancel != nil {
		return false
	}
	// Ordinary live dictation needs no pause detector for the first complete
	// window. Never spend a hint on recordings, backlog or a released press.
	if !s.earlyEnabled {
		return s.ordinaryWindow && s.planning != nil && s.prefetch != nil && !s.sealed && !s.closed && s.interrupted == nil &&
			s.coveredSamples > s.attemptedTail && len(s.pending) >= 2*tailWindowSamples &&
			len(s.pending) < 2*managedPieceMinPending && !s.planningEnded()
	}
	if !s.canTrackTailLocked() {
		return false
	}
	samples := len(s.pending) / 2
	if samples < tailWindowSamples {
		if (s.request != nil && s.request.options.prompted()) || samples < shortTailMinSamples || s.coveredSamples <= s.attemptedShort || s.acceptedSamples <= s.pieceClaim {
			return false
		}
		if s.shortEnd != 0 || s.tailDetector.armed {
			return true
		}
		// Leave a developing pause alone until it closes or reaches 300 ms.
		return s.tailDetector.peak > 0 && s.tailDetector.quiet == 0 &&
			s.acceptedSamples-s.pieceClaim >= continuousHintInterval
	}
	// During continuous speech a complete window needs no second pause.
	// On a new write, let a due aligned caption provide the window. At
	// piece completion the consumer still owns the idle worker and the
	// display cannot start yet. Lend that prefix before handing it back.
	if s.planning != nil && s.tailDetector.peak > 0 && s.tailDetector.quiet == 0 {
		return s.running != nil || s.caption == nil || s.caption.next == 0 || s.acceptedSamples < s.caption.next
	}
	quietStart := samples - s.tailDetector.quiet*pauseFrameSamples - s.tailDetector.frame
	return s.tailDetector.armed && quietStart >= tailWindowSamples
}

// The worker acknowledges receipt before optional work. No speculative text
// leaves it. The next authoritative request still carries every pending sample.
func (r *Runtime) prefetchTail(ctx context.Context, load *workerLoad, owner *workerRequest, start int64, pcm []byte) {
	r.mu.Lock()
	req, err := r.previewRequestLocked(ctx, load, maxPreviewGrace)
	samples := len(pcm) / 2
	short := samples < tailWindowSamples
	if err != nil || !load.worker.supportsTail || (short && (owner.options.prompted() || !load.worker.supportsShort || samples < shortTailMinSamples)) ||
		!owner.issued.Load() ||
		start != int64(owner.audio.ReceivedSamples) {
		r.mu.Unlock()
		return
	}
	req.refreshOwner = owner
	req.options.prefetch = !short
	req.options.prefetchDraft = short
	r.mu.Unlock()
	_, err = r.transcribeRequest(ctx, pcm, load, req)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil || req.windowID == "" || !req.issued.Load() {
		// Only the acknowledged owner of a confirmed piece may recover a
		// suffix after its own unresponsive hint was fenced and reaped.
		if ctx.Err() != nil && r.failedPreview == load && load.exitReason == WorkerExitReasonContextCancelled {
			owner.retiredTail = load.generation
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	if r.load == load && load.epoch == req.epoch && int64(owner.audio.ReceivedSamples) == start {
		owner.tail = tailWindow{start: start, generation: load.generation, id: req.windowID}
		if short {
			owner.tail.shortSamples = samples
		}
	}
}
