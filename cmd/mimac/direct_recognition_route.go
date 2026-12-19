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

type localPartialRecognizer interface {
	SetPartialHandler(func(stable, tentative string)) error
}

type directRecognitionRoute struct {
	drainTimeout time.Duration
	*xiaomiAudioRoute
	targets          *transcriptTargetHandoff
	onPartial        func(bridge.SessionToken, string, string) bool
	partialsEnabled  func() bool
	openWithPartials func(context.Context, bool) (localRecognizer, error)
}

type directRecognitionPartials struct {
	onPartial        func(bridge.SessionToken, string, string) bool
	enabled          func() bool
	openWithPartials func(context.Context, bool) (localRecognizer, error)
}

func newDirectRecognitionRoute(name string, generation uint64, source xiaomiAudioSourceFactory, closeDevice func() error,
	open func(context.Context) (localRecognizer, error), capture func() (transcriptTarget, error),
	partials ...directRecognitionPartials) (*directRecognitionRoute, error) {
	if open == nil || capture == nil {
		return nil, errors.New("local speech factories missing")
	}
	route := &directRecognitionRoute{targets: newTranscriptTargetHandoff(name, capture)}
	if len(partials) > 0 {
		route.onPartial = partials[0].onPartial
		route.partialsEnabled = partials[0].enabled
		route.openWithPartials = partials[0].openWithPartials
	}
	base, err := newXiaomiPCMRoute(generation, source, closeDevice, 16000, func(context.Context) (audiosession.Sink, error) {
		// Only the device is prearmed. No speech task or input target exists yet.
		return &directRecognitionSink{route: route, open: open}, nil
	})
	if err != nil {
		return nil, err
	}
	route.xiaomiAudioRoute = base
	return route, nil
}

func (r *directRecognitionRoute) BeforeStart(ctx context.Context) error {
	if r == nil {
		return errors.New("speech route: text target handoff is unavailable")
	}
	return r.targets.BeforeStart(ctx)
}

func (r *directRecognitionRoute) Prepare(ctx context.Context, token bridge.SessionToken) (audiosession.Resources, error) {
	resources, err := r.xiaomiAudioRoute.Prepare(ctx, token)
	if err != nil {
		return resources, err
	}
	lease, ok := resources.Sink.(preparedAudioSink)
	if !ok {
		return resources, errors.New("local speech resource lease missing")
	}
	sink, ok := lease.inner.(*directRecognitionSink)
	if !ok {
		return resources, errors.New("local speech consumer missing")
	}
	target, err := r.targets.Bind(token)
	if err != nil {
		return resources, err
	}
	sink.mu.Lock()
	sink.target, sink.token = target, token
	sink.mu.Unlock()
	resources.DrainTimeout = r.drainTimeout
	return resources, nil
}

func (r *directRecognitionRoute) DeliverTranscript(token bridge.SessionToken, text string) error {
	return r.targets.Deliver(token, text)
}

func (r *directRecognitionRoute) deliverFinalTranscript(token bridge.SessionToken, text string, options directFinalOptions) (bool, error) {
	return r.targets.deliverFinal(token, text, options)
}

func (r *directRecognitionRoute) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	_ = r.targets.ClosePending()
	return r.xiaomiAudioRoute.Close(ctx)
}

type directRecognitionSink struct {
	mu               sync.Mutex
	route            *directRecognitionRoute
	token            bridge.SessionToken
	target           transcriptTarget
	open             func(context.Context) (localRecognizer, error)
	recognizer       localRecognizer
	closed           bool
	acceptedPartials atomic.Int64
	onTranscript     func(localRecognizer, int64)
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
	if s.route.openWithPartials != nil {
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
	return err
}

func (s *directRecognitionSink) TryWrite(pcm []int16) error      { return s.recognizer.TryWrite(pcm) }
func (s *directRecognitionSink) Drain(ctx context.Context) error { return s.recognizer.Drain(ctx) }
func (s *directRecognitionSink) Transcript() (string, bool, error) {
	text, err := s.recognizer.FinalText()
	if err == nil {
		if s.onTranscript != nil {
			s.onTranscript(s.recognizer, s.acceptedPartials.Load())
		}
		s.mu.Lock()
		if !s.closed {
			bindFinalTranscriptTarget(s.target, text)
		}
		s.mu.Unlock()
	}
	return text, true, err
}
func (s *directRecognitionSink) Close() error {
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
