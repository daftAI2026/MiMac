// [INPUT] One frozen opt-in loopback grant and a managed recognizer.
// [OUTPUT] A private candidate tied to one exact direct ASR result.
// [POS] Experimental host adapter. No settings, remote route or target ownership.
package main

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/textpolish"
)

// Injected by the experiment only. The grant is canceled on revocation,
// configuration change or shutdown and cannot be renewed in place.
type localRevisionConfig struct {
	PausePreview bool
	grant        context.Context
	options      textpolish.LiveOptions
	tailBudget   time.Duration
}

type revisionPress struct {
	mu          sync.Mutex
	cancelPause context.CancelFunc
	ready       *pauseChoice
	config      localRevisionConfig
	stopped     atomic.Bool
	accepted    atomic.Pointer[revisionChoice]
}

type revisionChoice struct {
	token          bridge.SessionToken
	raw, candidate string
}

type pieceRecognizer interface {
	EnableEarlyPieces(func(string, int64, int64)) error
}

func (l *leasedRecognizer) EnableEarlyPieces(fn func(string, int64, int64)) error {
	if r, ok := l.localRecognizer.(pieceRecognizer); ok {
		return r.EnableEarlyPieces(fn)
	}
	return errAudioSessionUnavailable
}

type revisionWorker struct {
	live   *textpolish.LiveTurns
	detach func() bool
	cancel context.CancelFunc
}

func (s *directRecognitionSink) startRevision(ctx context.Context) {
	p := s.pipeline
	if p == nil || p.revision == nil || !s.route.earlyPieces {
		return
	}
	r, ok := s.recognizer.(pieceRecognizer)
	press := p.revision
	cfg := press.config
	if !ok || press.stopped.Load() || cfg.grant == nil || cfg.grant.Err() != nil || cfg.tailBudget <= 0 {
		return
	}
	life, cancel := context.WithCancel(ctx)
	detach := context.AfterFunc(cfg.grant, cancel)
	turns, err := textpolish.NewLiveTurns(life, s.token.ID(), cfg.options)
	if err != nil {
		detach()
		cancel()
		return
	}
	worker := &revisionWorker{turns, detach, cancel}
	err = r.EnableEarlyPieces(func(text string, covered, accepted int64) {
		press.endPause(true)
		if press.stopped.Load() || cfg.grant.Err() != nil {
			return
		}
		turns.Offer(text, sampleDuration(covered), sampleDuration(accepted))
	})
	if err != nil {
		worker.close()
		return
	}
	press.startPause(life, r)
	s.revision = worker
}

func sampleDuration(n int64) time.Duration {
	return time.Duration(n/localasr.SampleRate)*time.Second + time.Duration(n%localasr.SampleRate)*time.Second/localasr.SampleRate
}

func (w *revisionWorker) close() {
	w.detach()
	w.cancel()
	w.live.Cancel()
}

// No model work runs on the main thread or within a captured AX lease.
// A failure always leaves the authoritative recognizer and its text alone.
func (s *directRecognitionSink) finishRevision(ctx context.Context) {
	p := s.pipeline.revision
	raw, err := s.recognizer.FinalText()
	if err != nil || raw == "" || p.config.grant.Err() != nil {
		return
	}
	p.stop()
	if ctx.Err() != nil {
		return
	}
	if text, ok := p.takePause(raw); ok {
		if text != raw {
			p.accepted.Store(&revisionChoice{s.token, raw, text})
		}
		return
	}
	budget := p.config.tailBudget
	if deadline, ok := ctx.Deadline(); ok {
		// Never spend the last fraction of the ASR drain deadline on optional work.
		budget = min(budget, time.Until(deadline)/2)
	}
	if budget <= 0 {
		return
	}
	tail, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if text, ok := s.revision.live.Finish(tail, raw); ok && text != raw && tail.Err() == nil && p.config.grant.Err() == nil {
		p.accepted.Store(&revisionChoice{s.token, raw, text})
	}
}

func (p *revisionPress) choose(token bridge.SessionToken, raw string) string {
	if p != nil {
		if candidate := p.accepted.Swap(nil); candidate != nil && candidate.token == token && candidate.raw == raw && p.config.grant.Err() == nil {
			return candidate.candidate
		}
	}
	return raw
}
