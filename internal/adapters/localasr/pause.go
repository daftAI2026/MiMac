// [INPUT] Accepted samples on an opt-in managed press.
// [OUTPUT] Best-effort, unprompted preview on the already loaded worker.
// [POS] Before the first long piece. Never consumes or finalizes any audio.
package localasr

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

type pausePreview struct {
	ctx          context.Context
	cancel       context.CancelFunc
	decode       func(context.Context, []byte)
	ready        <-chan struct{}
	armed        bool
	busy         atomic.Bool
	energy, peak int64
	frame, quiet int
}

// EnablePausePreview observes the accumulated audio only while early pieces
// have not started. Stop cancels ctx before the host starts draining audio.
// notify runs off the input thread. It must respect cancellation and may
// only offer a candidate, never publish text.
func (s *Recognizer) EnablePausePreview(ctx context.Context, notify func(context.Context, string)) error {
	c, ok := s.Sink.(*continuousSink)
	if !ok || s.runtime == nil || s.load == nil || s.load.model.Family != FamilyQwen || notify == nil || ctx == nil {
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
		rt.mu.Unlock()
		if err != nil {
			return
		}
		// pending is append-only. Use its frozen prefix without another PCM sink.
		text, err := rt.transcribeRequest(ctx, pcm, load, request)
		if err == nil && text != "" && ctx.Err() == nil {
			notify(ctx, text)
		}
	}}
	return nil
}

// At 16 kHz, exactly 25 complete quiet frames after speech arm one preview.
// Keep fractional frames across writes. A pause has no effect on the final cut.
func (p *pausePreview) observe(samples []int16) bool {
	const frameSamples = SampleRate / 50
	if len(samples) == 0 {
		return false
	}
	for _, v := range samples {
		n := int64(v)
		if n < 0 {
			n = -n
		}
		p.energy += n
		p.frame++
		if p.frame < frameSamples {
			continue
		}
		p.peak = max(p.peak, p.energy)
		if p.peak > 0 && p.energy <= p.peak/32 {
			p.quiet++
			if p.quiet == 25 {
				p.armed = true
			}
		} else {
			p.quiet = 0
			p.armed = false
		}
		p.energy, p.frame = 0, 0
	}
	if !p.armed {
		return false
	}
	// Loading may finish during the same pause. Check only when PCM
	// arrives. A resumed voice disarms the pause before this check.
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
	if !p.observe(samples) || !p.busy.CompareAndSwap(false, true) {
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
