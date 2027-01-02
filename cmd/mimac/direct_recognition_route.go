// [INPUT] Recognition factories, press snapshot and session targets.
// [OUTPUT] Source-independent sink, drain policy and delivery.
// [POS] Direct recognition destination.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

type transcriptTarget interface {
	Insert(string) error
	Close() error
}

type localRecognizer interface {
	audiosession.Sink
	FinalText() (string, error)
}

type piecePlanner interface {
	BindPiecePlanning(context.Context, bool)
}

func (l *leasedRecognizer) BindPiecePlanning(life context.Context, ordinaryWindow bool) {
	if r, ok := l.localRecognizer.(piecePlanner); ok {
		r.BindPiecePlanning(life, ordinaryWindow)
	}
}

type remotePauseScorer interface{ UseRemotePauseScoring() }

func (l *leasedRecognizer) UseRemotePauseScoring() {
	if rec, ok := l.localRecognizer.(remotePauseScorer); ok {
		rec.UseRemotePauseScoring()
	}
}

type earlySegmenter interface {
	EnableEarlySegmentation() error
}

func (l *leasedRecognizer) EnableEarlySegmentation() error {
	if rec, ok := l.localRecognizer.(earlySegmenter); ok {
		return rec.EnableEarlySegmentation()
	}
	return errAudioSessionUnavailable
}

type localPartialRecognizer interface {
	SetPartialHandler(func(stable, tentative string)) error
}

type directRecognitionRoute struct {
	earlyPieces        bool // Qwen-only prefetch and incremental revision
	batchPieces        bool // earlier cuts without Qwen worker or revision capabilities
	openWithVocabulary func(context.Context, *compiledVocabulary) (localRecognizer, error)
	readyOnPCM         bool
	drainTimeout       time.Duration
	open               func(context.Context) (localRecognizer, error)
	openTimeout        time.Duration
	targets            *transcriptTargetHandoff
	onPartial          func(bridge.SessionToken, string, string) bool
	partialsEnabled    func() bool
	openWithPartials   func(context.Context, bool) (localRecognizer, error)
}

type directRecognitionPartials struct {
	onPartial        func(bridge.SessionToken, string, string) bool
	enabled          func() bool
	openWithPartials func(context.Context, bool) (localRecognizer, error)
}

func newDirectRecognitionRoute(name string,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error),
	partials ...directRecognitionPartials) (*directRecognitionRoute, error) {
	if open == nil || capture == nil {
		return nil, errors.New("local speech factories missing")
	}
	route := &directRecognitionRoute{open: open, targets: newTranscriptTargetHandoff(name, capture)}
	if len(partials) > 0 {
		route.onPartial = partials[0].onPartial
		route.partialsEnabled = partials[0].enabled
		route.openWithPartials = partials[0].openWithPartials
	}
	return route, nil
}

func (r *directRecognitionRoute) BeforeStart(ctx context.Context) error {
	if r == nil {
		return errors.New("speech route: text target handoff is unavailable")
	}
	return r.targets.BeforeStart(ctx)
}

func (r *directRecognitionRoute) newSink() *directRecognitionSink {
	return &directRecognitionSink{route: r, open: r.open}
}

func (r *directRecognitionRoute) attach(resources audiosession.Resources, sink *directRecognitionSink, token bridge.SessionToken) (audiosession.Resources, error) {
	target, err := r.targets.Bind(token)
	if err != nil {
		return resources, err
	}
	sink.mu.Lock()
	sink.target, sink.token = target, token
	sink.mu.Unlock()
	resources.DrainTimeout = r.drainTimeout
	resources.OpenTimeout = r.openTimeout
	return resources, nil
}

func (r *directRecognitionRoute) DeliverTranscript(token bridge.SessionToken, text string) error {
	return r.targets.Deliver(token, text)
}

func (r *directRecognitionRoute) deliverFinalTranscript(token bridge.SessionToken, text string, options directFinalOptions) (bool, error) {
	return r.targets.deliverFinal(token, text, options)
}

type directRecognitionSink struct {
	polishOwner        *historyPress
	drainLife          context.Context
	remotePauseScoring bool
	revision           *revisionWorker
	pipeline           *pressPipeline
	mu                 sync.Mutex
	route              *directRecognitionRoute
	token              bridge.SessionToken
	target             transcriptTarget
	open               func(context.Context) (localRecognizer, error)
	recognizer         localRecognizer
	closed             bool
	acceptedPartials   atomic.Int64
	onTranscript       func(localRecognizer, int64)
}

func (s *directRecognitionSink) StartSession(ctx context.Context) error {
	// Runtime owns StartSession and joins it before Close; Open receives its
	// cancellation context and returns even partial native ownership here.
	s.mu.Lock()
	target := s.target
	s.mu.Unlock()
	if target == nil {
		return errors.New("local speech input target missing")
	}
	partialEnabled := s.route.partialsEnabled != nil && s.route.partialsEnabled()
	var recognizer localRecognizer
	var err error
	if s.pipeline != nil && s.pipeline.vocab != nil && s.route.openWithVocabulary != nil {
		recognizer, err = s.route.openWithVocabulary(ctx, s.pipeline.vocab)
	} else if s.route.openWithPartials != nil {
		recognizer, err = s.route.openWithPartials(ctx, partialEnabled)
	} else {
		recognizer, err = s.open(ctx)
	}
	s.mu.Lock()
	s.recognizer = recognizer
	s.mu.Unlock()
	if err == nil && recognizer == nil {
		err = errors.New("local recognizer missing")
	}
	if err == nil && recognizer != nil && partialEnabled && s.route.onPartial != nil {
		if partials, ok := recognizer.(localPartialRecognizer); ok {
			err = partials.SetPartialHandler(func(stable, tentative string) {
				s.mu.Lock()
				closed := s.closed
				activeToken := s.token
				s.mu.Unlock()
				if !closed && (s.route.partialsEnabled == nil || s.route.partialsEnabled()) {
					if s.route.onPartial(activeToken, stable, tentative) {
						s.acceptedPartials.Add(1)
					}
				}
			})
		}
	}
	if err == nil {
		if p := s.pipeline; p != nil && p.pieceLife != nil {
			if r, ok := recognizer.(piecePlanner); ok {
				r.BindPiecePlanning(p.pieceLife, p.ordinaryWindow && s.route != nil && s.route.earlyPieces)
			}
		}
		s.startRevision(ctx)
		// Live revision already owns the same schedule. Without it, the
		// per-press setting can opt into earlier cuts alone. A declined opt-in
		// leaves the ordinary recognizer usable and never enables a text client.
		if s.revision == nil && s.pipeline != nil && s.pipeline.earlyLocalPieces && (s.route.earlyPieces || s.route.batchPieces) {
			if rec, ok := recognizer.(earlySegmenter); ok {
				if rec.EnableEarlySegmentation() == nil && s.remotePauseScoring {
					if scorer, ok := recognizer.(remotePauseScorer); ok {
						scorer.UseRemotePauseScoring()
					}
				}
			}
		}
	}
	return err
}

func (s *directRecognitionSink) TryWrite(pcm []int16) error { return s.recognizer.TryWrite(pcm) }
func (s *directRecognitionSink) Drain(ctx context.Context) error {
	if err := s.recognizer.Drain(ctx); err != nil {
		return err
	}
	if s.revision != nil {
		s.finishRevision(ctx)
	}
	if s.polishOwner != nil {
		s.drainLife = ctx
	}
	return nil
}
func (s *directRecognitionSink) Transcript() (string, bool, error) {
	text, err := s.recognizer.FinalText()
	if err == nil {
		if s.onTranscript != nil {
			s.onTranscript(s.recognizer, s.acceptedPartials.Load())
		}
		s.proposeDictation(text)
		s.mu.Lock()
		if !s.closed {
			safe := bindFinalTranscriptTarget(s.target, text)
			if p := s.pipeline; p != nil && (p.cleanup.Policy.Enabled || p.revision != nil || p.model != nil) {
				p.safe.Store(safe)
			}
		}
		s.mu.Unlock()
	}
	return text, true, err
}

func (s *directRecognitionSink) Close() error {
	if s.revision != nil {
		s.revision.close()
	}
	s.mu.Lock()
	s.closed = true
	var targetErr error
	routedTarget := false
	if s.target != nil {
		if s.route != nil && s.route.targets != nil {
			routedTarget, targetErr = s.route.targets.CloseAndRetire(s.token)
		}
		if !routedTarget {
			targetErr = s.target.Close()
		}
		if targetErr == nil {
			s.target = nil
		}
	}
	recognizer := s.recognizer
	s.mu.Unlock()
	if !routedTarget && s.route != nil && s.route.targets != nil {
		s.route.targets.Retire(s.token)
	}
	if recognizer != nil {
		return errors.Join(targetErr, recognizer.Close())
	}
	return targetErr
}
