// [INPUT] A frozen local-only grant and an optional warm preview source.
// [OUTPUT] A ready short candidate, eligible only against this press's Final.
// [POS] Host wiring only. No new session, editor, persistence or publication.
package main

import (
	"context"

	"mimac.local/mimac/internal/textpolish"
)

type pauseRecognizer interface {
	EnablePausePreview(context.Context, func(context.Context, string)) error
}

func (l *leasedRecognizer) EnablePausePreview(ctx context.Context, offer func(context.Context, string)) error {
	if r, ok := l.localRecognizer.(pauseRecognizer); ok {
		return r.EnablePausePreview(ctx, offer)
	}
	return errAudioSessionUnavailable
}

type pauseChoice struct{ preview, polished string }

func (p *revisionPress) startPause(life context.Context, r pieceRecognizer) {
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
	if err := source.EnablePausePreview(ctx, p.polishPause); err != nil {
		p.endPause(true)
	}
}

func (p *revisionPress) polishPause(ctx context.Context, preview string) {
	if ctx.Err() != nil || p.stopped.Load() || p.config.grant.Err() != nil {
		return
	}
	opts := p.config.options
	edited, err := opts.Client.Polish(ctx, textpolish.Request{
		RawText: preview, Mode: textpolish.ModeAutoLocal, ExplicitlyAuthorized: opts.Authorized,
	})
	if err != nil || edited.Status != textpolish.StatusAccepted {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() == nil && p.cancelPause != nil && !p.stopped.Load() && p.config.grant.Err() == nil {
		p.ready = &pauseChoice{preview, edited.Candidate}
	}
}

// Seal admission before Stop is submitted. A completed candidate can survive
// Stop, but a confirmed long piece supersedes it unconditionally.
func (p *revisionPress) endPause(discard bool) {
	p.mu.Lock()
	cancel := p.cancelPause
	p.cancelPause = nil
	if discard {
		p.ready = nil
	}
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *revisionPress) stop() {
	p.stopped.Store(true)
	p.endPause(false)
}

func (p *revisionPress) takePause(raw string) (string, bool) {
	p.mu.Lock()
	ready := p.ready
	p.ready = nil
	p.mu.Unlock()
	if ready == nil || p.config.grant.Err() != nil {
		return "", false
	}
	return textpolish.ReuseShort(ready.preview, ready.polished, raw)
}
