// [INPUT] A frozen local-only grant and an optional warm preview source.
// [OUTPUT] A ready short candidate, eligible only against this press's Final.
// [POS] Host wiring only. No new session, editor, persistence or publication.
package main

import (
	"context"

	"mimac.local/mimac/internal/textpolish"
)

type pauseRecognizer interface {
	PausePreviewExpired() bool
	EnablePausePreview(context.Context, func(context.Context, string)) error
}

func (l *leasedRecognizer) EnablePausePreview(ctx context.Context, offer func(context.Context, string)) error {
	if r, ok := l.localRecognizer.(pauseRecognizer); ok {
		return r.EnablePausePreview(ctx, offer)
	}
	return errAudioSessionUnavailable
}

func (l *leasedRecognizer) PausePreviewExpired() bool {
	r, ok := l.localRecognizer.(pauseRecognizer)
	return !ok || r.PausePreviewExpired()
}

func (p *revisionPress) startPause(life context.Context, r pieceRecognizer, turns *textpolish.LiveTurns) {
	source, ok := r.(pauseRecognizer)
	if !p.config.PausePreview || !ok {
		return
	}
	ctx, cancel := context.WithCancel(life)
	p.mu.Lock()
	if p.stopped.Load() || p.config.grant.Err() != nil {
		p.mu.Unlock()
		cancel()
		return
	}
	p.cancelPause = cancel
	p.mu.Unlock()
	if err := source.EnablePausePreview(ctx, func(admit context.Context, text string) {
		if !p.stopped.Load() && p.config.grant.Err() == nil {
			turns.Preview(admit, text)
		}
	}); err != nil {
		p.endPause()
	}
}

// Close preview admission before submitting Stop. A started text request
// is owned by the turn worker until Final, supersession or cancellation.
func (p *revisionPress) endPause() {
	p.mu.Lock()
	cancel := p.cancelPause
	p.cancelPause = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *revisionPress) stop() {
	p.stopped.Store(true)
	p.endPause()
}
