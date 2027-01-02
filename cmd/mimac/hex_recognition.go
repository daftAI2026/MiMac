// [INPUT] Authenticated Hex discovery and a token-bound transcript target.
// [OUTPUT] Streaming PCM sink, SSE drafts and window captions with one whole-stream final receipt.
// [POS] Device-independent Hex recognition destination.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"sync"
	"time"

	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

const (
	hexStreamToolID         = "voice-hex-stream"
	hexStreamDrainTimeout   = 122 * time.Second // Hex finish waits up to 120s; allow response and SSE handoff.
	hexStreamLeasePeriod    = 3 * time.Second
	hexStreamRequestLimit   = 5 * time.Second
	hexStreamCreateTimeout  = 3 * time.Second
	hexStreamReadyTimeout   = 3 * time.Second
	hexModelUnavailableText = "请在 Hex 中启动本地识别服务并加载听写模型后重试"
)

var errHexConflictingFinal = errors.New("hex session: final receipts disagree")

type hexStream interface {
	ID() uint64
	Partials() bool
	WritePCM(context.Context, []int16) error
	ReadEvents(context.Context, func(hexapi.Event)) error
	Finish(context.Context) (string, error)
	Heartbeat(context.Context) error
	Cancel(context.Context) error
}

type hexStreamClient interface {
	CreateStream(context.Context) (hexStream, error)
}

type nativeHexStreamClient struct{ client *hexapi.Client }

func (c nativeHexStreamClient) CreateStream(ctx context.Context) (hexStream, error) {
	return c.client.CreateStream(ctx)
}

// Device setup can resolve discovery on its worker. A microphone route keeps
// only this fingerprint until Runtime starts each admitted stream.
type hexDiscovery struct{ home, appPath string }

func discoveryForHex(cfg audioRouteConfig) hexDiscovery {
	return hexDiscovery{home: cfg.Locator.Home, appPath: cfg.AppPath}
}

func (d hexDiscovery) open(ctx context.Context) (nativeHexStreamClient, error) {
	if ctx == nil {
		return nativeHexStreamClient{}, errors.New("hex route: context is required")
	}
	if d.home == "" {
		return nativeHexStreamClient{}, errors.New("hex route: user home is unavailable")
	}
	client, err := hexapi.NewClientForAppPath(ctx, d.home, d.appPath)
	return nativeHexStreamClient{client: client}, err
}

func (d hexDiscovery) CreateStream(ctx context.Context) (hexStream, error) {
	client, err := d.open(ctx)
	if err != nil {
		return nil, err
	}
	return client.CreateStream(ctx)
}

type hexRecognition struct {
	client    hexStreamClient
	targets   *transcriptTargetHandoff
	onPartial func(bridge.SessionToken, string, string) bool
}

func newHexRecognition(client hexStreamClient, onPartial func(bridge.SessionToken, string, string) bool,
	capture func() (transcriptTarget, error)) (*hexRecognition, error) {
	if client == nil || capture == nil {
		return nil, errors.New("hex route: stream client and text target capture are required")
	}
	return &hexRecognition{client: client, targets: newTranscriptTargetHandoff("hex", capture), onPartial: onPartial}, nil
}

func (r *hexRecognition) newSink() *hexSessionSink {
	return &hexSessionSink{targets: r.targets, client: r.client, onPartial: r.onPartial}
}

func (r *hexRecognition) handoff() *transcriptTargetHandoff { return r.targets }

func (r *hexRecognition) prepareSink(token bridge.SessionToken) (audiosession.Resources, error) {
	sink := r.newSink()
	// Stop may have to wait for both startup stages while the FIFO is full.
	return r.attach(audiosession.Resources{Sink: sink, OpenTimeout: hexStreamCreateTimeout + hexStreamReadyTimeout}, sink, token)
}

func (r *hexRecognition) BeforeStart(ctx context.Context) error {
	if r == nil {
		return errors.New("hex route: text target capture is unavailable")
	}
	return r.targets.BeforeStart(ctx)
}

func (r *hexRecognition) attach(resources audiosession.Resources, sink *hexSessionSink, token bridge.SessionToken) (audiosession.Resources, error) {
	target, err := r.targets.Bind(token)
	if err != nil {
		return resources, err
	}
	sink.mu.Lock()
	sink.target, sink.token = target, token
	sink.mu.Unlock()
	resources.DrainTimeout = hexStreamDrainTimeout
	return resources, nil
}

func (r *hexRecognition) DeliverTranscript(token bridge.SessionToken, text string) error {
	return r.targets.Deliver(token, text)
}

func (r *hexRecognition) deliverFinalTranscript(token bridge.SessionToken, text string, options directFinalOptions) (bool, error) {
	return r.targets.deliverFinal(token, text, options)
}

type hexSessionSink struct {
	mu            sync.Mutex
	targets       *transcriptTargetHandoff
	client        hexStreamClient
	stream        hexStream
	ctx           context.Context
	cancel        context.CancelFunc
	ready         chan struct{}
	finalReady    chan struct{}
	eventsDone    chan struct{}
	heartbeatDone chan struct{}
	token         bridge.SessionToken
	target        transcriptTarget
	onPartial     func(bridge.SessionToken, string, string) bool

	captionIsSegment bool
	readySignalled   bool
	finalPresent     bool
	finalText        string
	finalErr         error
	eventErr         error
	terminal         bool
	finishing        bool
	closed           bool
}

func (s *hexSessionSink) StartSession(ctx context.Context) error {
	if s == nil || s.client == nil {
		return errors.New("hex session: stream client is unavailable")
	}
	if ctx == nil {
		return errors.New("hex session: context is required")
	}
	s.mu.Lock()
	if s.closed || s.stream != nil {
		s.mu.Unlock()
		return errors.New("hex session: stream session is already started or closed")
	}
	if s.target == nil || s.token.ID() == 0 {
		s.mu.Unlock()
		return errors.New("hex session: captured text target is missing")
	}
	s.mu.Unlock()
	createCtx, cancelCreate := context.WithTimeout(ctx, hexStreamCreateTimeout)
	stream, err := s.client.CreateStream(createCtx)
	cancelCreate()
	if err != nil {
		return err
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.closed || ctx.Err() != nil {
		startErr := ctx.Err()
		if startErr == nil {
			startErr = context.Canceled
		}
		s.mu.Unlock()
		cancel()
		cancelCtx, cancelRemote := context.WithTimeout(context.Background(), 2*time.Second)
		cancelErr := stream.Cancel(cancelCtx)
		cancelRemote()
		if errors.Is(cancelErr, hexapi.ErrStreamNotFound) {
			cancelErr = nil
		}
		return errors.Join(startErr, cancelErr)
	}
	s.stream, s.ctx, s.cancel = stream, sessionCtx, cancel
	s.ready, s.finalReady, s.eventsDone = make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.mu.Unlock()
	go s.readEvents(sessionCtx, stream)
	readyTimeout := time.NewTimer(hexStreamReadyTimeout)
	defer readyTimeout.Stop()
	select {
	case <-s.ready:
		s.mu.Lock()
		if s.closed || sessionCtx.Err() != nil {
			s.mu.Unlock()
			return context.Canceled
		}
		done := make(chan struct{})
		s.heartbeatDone = done
		s.mu.Unlock()
		go s.heartbeat(sessionCtx, stream, done)
		return nil
	case <-s.eventsDone:
		return s.eventError()
	case <-ctx.Done():
		return ctx.Err()
	case <-readyTimeout.C:
		return errors.New("hex session: timed out waiting for the ready event")
	}
}

func (s *hexSessionSink) TryWrite(pcm []int16) error {
	s.mu.Lock()
	stream, ctx, eventErr, closed, terminal := s.stream, s.ctx, s.eventErr, s.closed, s.terminal
	s.mu.Unlock()
	if closed || stream == nil || ctx == nil {
		return errors.New("hex session: stream is not ready")
	}
	if eventErr != nil {
		return eventErr
	}
	if terminal {
		return hexapi.ErrStreamEnded
	}
	requestCtx, cancel := context.WithTimeout(ctx, hexStreamRequestLimit)
	defer cancel()
	return stream.WritePCM(requestCtx, pcm)
}

func (s *hexSessionSink) Drain(ctx context.Context) error {
	if ctx == nil {
		return errors.New("hex session: drain context is required")
	}
	s.mu.Lock()
	stream, eventErr, finalPresent := s.stream, s.eventErr, s.finalPresent
	if stream == nil || s.closed {
		s.mu.Unlock()
		return errors.New("hex session: stream is not ready")
	}
	if eventErr != nil && !finalPresent {
		s.mu.Unlock()
		return eventErr
	}
	if finalPresent {
		s.finishing = true
		finalErr := s.finalErr
		s.mu.Unlock()
		return finalErr
	}
	s.finishing = true
	s.mu.Unlock()

	text, err := stream.Finish(ctx)
	if err == nil {
		return s.setFinal(text)
	}
	if !errors.Is(err, hexapi.ErrFinishTimeout) {
		s.mu.Lock()
		finalErr := s.finalErr
		finalPresent = s.finalPresent
		s.mu.Unlock()
		if finalPresent {
			return finalErr
		}
		return err
	}
	select {
	case <-s.finalReady:
		return s.finalResult()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *hexSessionSink) Transcript() (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finalErr != nil {
		return "", false, s.finalErr
	}
	if s.eventErr != nil && !s.finalPresent {
		return "", false, s.eventErr
	}
	if !s.finalPresent {
		return "", false, nil
	}
	return s.finalText, true, nil
}

func (s *hexSessionSink) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	stream, cancel, eventsDone, heartbeatDone := s.stream, s.cancel, s.eventsDone, s.heartbeatDone
	if cancel != nil {
		cancel()
	}
	s.mu.Unlock()
	if heartbeatDone != nil {
		<-heartbeatDone
	}
	if eventsDone != nil {
		<-eventsDone
	}
	var cancelErr error
	s.mu.Lock()
	remoteTerminal := s.terminal
	s.mu.Unlock()
	if stream != nil && !remoteTerminal {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cancelErr = stream.Cancel(cancelCtx)
		cancel()
		if errors.Is(cancelErr, hexapi.ErrStreamNotFound) {
			cancelErr = nil
		}
	}

	s.mu.Lock()
	var targetErr error
	routedTarget := false
	if s.target != nil {
		if s.targets != nil {
			routedTarget, targetErr = s.targets.CloseTarget(s.token)
		}
		if !routedTarget {
			targetErr = s.target.Close()
		}
		if targetErr == nil {
			s.target = nil
		}
	}
	if cancelErr == nil && targetErr == nil {
		s.closed = true
	}
	closed := s.closed
	s.mu.Unlock()
	if closed {
		s.targets.Retire(s.token)
	}
	return errors.Join(cancelErr, targetErr)
}

func (s *hexSessionSink) readEvents(ctx context.Context, stream hexStream) {
	err := stream.ReadEvents(ctx, s.receiveEvent)
	s.mu.Lock()
	if ctx.Err() == nil {
		if err != nil {
			s.eventErr = err
		} else if !s.terminal && s.eventErr == nil {
			s.eventErr = errors.New("hex session: events ended without a final transcript")
		}
		if s.eventErr != nil {
			s.signalFinalLocked()
		}
	}
	close(s.eventsDone)
	s.mu.Unlock()
}

func (s *hexSessionSink) receiveEvent(event hexapi.Event) {
	s.mu.Lock()
	// The SSE scanner may already have decoded text when Runtime cancels.
	// Do not publish it or bind the editor while Close joins the reader.
	if s.closed || s.ctx != nil && s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	switch event.Type {
	case "ready":
		s.signalReadyLocked()
	case "partial", "segment":
		callback := s.onPartial
		token := s.token
		stable, tentative := event.Stable, event.Tentative
		// A window can finish before another partial arrives. Show its
		// correction in place without binding a target or finalizing the press.
		if event.Type == "segment" {
			stable, tentative = event.Text, ""
		} else if s.captionIsSegment && stable == "" && tentative == "" {
			// The next window opens empty, often in the same frame. It
			// has no draft of its own to retract until it publishes text.
			s.mu.Unlock()
			return
		}
		s.captionIsSegment = event.Type == "segment" && stable != ""
		partials := !s.finishing && !s.terminal && s.stream != nil && s.stream.Partials()
		s.mu.Unlock()
		if partials && callback != nil {
			callback(token, stable, tentative)
		}
		return
	case "final":
		s.recordFinalLocked(event.Text)
	case "error", "cancelled":
		s.eventErr = event.Err()
		s.terminal = true
		s.signalFinalLocked()
	}
	s.mu.Unlock()
}

func (s *hexSessionSink) heartbeat(ctx context.Context, stream hexStream, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(hexStreamLeasePeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			heartbeatCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := stream.Heartbeat(heartbeatCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.mu.Lock()
				if !s.terminal && s.eventErr == nil {
					s.eventErr = err
				}
				s.mu.Unlock()
				return
			}
		}
	}
}

func (s *hexSessionSink) eventError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eventErr != nil {
		return s.eventErr
	}
	return errors.New("hex session: events ended before ready")
}

func (s *hexSessionSink) setFinal(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx != nil && s.ctx.Err() != nil {
		return context.Canceled
	}
	s.recordFinalLocked(text)
	return s.finalErr
}

func (s *hexSessionSink) recordFinalLocked(text string) {
	if s.finalPresent {
		if s.finalText != text {
			s.finalErr = errHexConflictingFinal
		}
		return
	}
	if !s.closed {
		bindFinalTranscriptTarget(s.target, text)
	}
	s.finalPresent, s.finalText, s.terminal = true, text, true
	s.signalFinalLocked()
}

func (s *hexSessionSink) finalResult() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eventErr != nil && !s.finalPresent {
		return s.eventErr
	}
	if !s.finalPresent {
		return errors.New("hex session: finish ended without a final transcript")
	}
	return s.finalErr
}

func (s *hexSessionSink) signalReadyLocked() {
	if s.ready != nil && !s.readySignalled {
		s.readySignalled = true
		close(s.ready)
	}
}

func (s *hexSessionSink) signalFinalLocked() {
	if s.finalReady != nil {
		select {
		case <-s.finalReady:
		default:
			close(s.finalReady)
		}
	}
}

var _ audiosession.Sink = (*hexSessionSink)(nil)
var _ audiosession.SessionSink = (*hexSessionSink)(nil)
var _ audiosession.TranscriptSink = (*hexSessionSink)(nil)
