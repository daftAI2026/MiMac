// Package dictation settles recognition for one Core session token.
// The capture runtime retains ownership of the physical press and its PCM.
package dictation

import (
	"context"
	"strings"
	"sync"

	"mimac.local/mimac/internal/bridge"
)

type CaptureKind uint8

const (
	CaptureStarted CaptureKind = iota
	CaptureReleased
	CaptureCanceled
)

// PCM is a read-only snapshot valid for the duration of Recognize.
type CaptureSnapshot struct {
	Token      bridge.SessionToken
	Kind       CaptureKind
	SampleRate int
	PCM        []int16
	Complete   bool
}

type CaptureSource func() CaptureSnapshot

type EventKind uint8

const (
	EventDraft EventKind = iota
	EventSegment
	EventFinal
	EventStopped
	EventFailed
)

// A live adapter pushes the same events that a PCM plugin emits. Snapshot
// covers live recognizers with a cumulative stable prefix and native inputs
// that can edit existing text. Other segments append exactly once per event.
// An empty final seals the accumulated confirmed segments.
type Event struct {
	Token            bridge.SessionToken
	Kind             EventKind
	Text             string
	Confirmed        string
	ReplaceConfirmed bool
	PluginID         string
	Recognizer       string
	Source           string
	Err              error
}

// RecognitionPlugin reads one PCM snapshot and emits recognition events before returning.
type RecognitionPlugin func(context.Context, CaptureSnapshot, func(Event))

type Projection struct {
	Confirmed string
	Draft     string
}

type Recovery struct {
	Text         string
	PluginID     string
	Recognizer   string
	SuffixAnchor string
}

// Both a plugin final and a claimed recovery close the input side. Only
// settlement may then admit publication. A physical cancel skips both gates.
type sessionPhase uint8

const (
	receiving sessionPhase = iota
	awaitingRecovery
	inputClosed
	awaitingPublication
	closed
)

type MiddleLayerSession struct {
	token      bridge.SessionToken
	mu         sync.Mutex
	projection Projection
	phase      sessionPhase
}

func NewSession(token bridge.SessionToken) *MiddleLayerSession {
	return &MiddleLayerSession{token: token}
}

// ObserveCapture handles the physical cancellation edge. Capture release and
// source EOF remain separate and are verified together in Recover.
func (s *MiddleLayerSession) ObserveCapture(capture CaptureSnapshot) {
	if capture.Token != s.token || capture.Kind != CaptureCanceled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.phase = closed
	s.projection = Projection{}
}

func (s *MiddleLayerSession) Receive(e Event) (Projection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Token != s.token || s.phase != receiving {
		return s.projection, false
	}
	if !s.projection.apply(e) {
		return s.projection, false
	}
	switch e.Kind {
	case EventFinal:
		s.phase = inputClosed
	case EventStopped, EventFailed:
		s.phase = awaitingRecovery
	}
	return s.projection, true
}

func (p *Projection) apply(e Event) bool {
	switch e.Kind {
	case EventDraft, EventSegment:
		if e.ReplaceConfirmed {
			p.Confirmed = e.Confirmed
		}
		if e.Kind == EventDraft {
			p.Draft = e.Text
		} else {
			if !e.ReplaceConfirmed {
				p.Confirmed += e.Text
			}
			p.Draft = ""
		}
	case EventFinal:
		if e.Text != "" {
			p.Confirmed = e.Text
		}
		p.Draft = ""
	case EventStopped, EventFailed:
		p.Draft = ""
	default:
		return false
	}
	return true
}

func (s *MiddleLayerSession) Projection() Projection {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projection
}

func (s *MiddleLayerSession) NeedsRecovery() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase == awaitingRecovery
}

// Recover runs after release and verified source EOF. Failed alignment keeps
// the full PCM-derived text so an uncertain overlap never duplicates words.
func (s *MiddleLayerSession) Recover(ctx context.Context, source CaptureSource, plugin RecognitionPlugin) (Recovery, error) {
	if source == nil || plugin == nil {
		return Recovery{}, nil
	}
	capture := source()
	if capture.Token != s.token || capture.Kind != CaptureReleased || !capture.Complete ||
		capture.SampleRate != 16000 || len(capture.PCM) == 0 {
		return Recovery{}, nil
	}
	if err := ctx.Err(); err != nil {
		return Recovery{}, err
	}
	s.mu.Lock()
	if s.phase != awaitingRecovery {
		s.mu.Unlock()
		return Recovery{}, nil
	}
	s.phase = inputClosed
	prefix := s.projection.Confirmed
	s.mu.Unlock()

	var mu sync.Mutex
	var projection Projection
	var terminal Event
	done := false
	plugin(ctx, capture, func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		if done || e.Token != s.token {
			return
		}
		projection.apply(e)
		switch e.Kind {
		case EventFinal, EventStopped, EventFailed:
			terminal, done = e, true
		}
	})
	mu.Lock()
	done = true
	mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Recovery{}, err
	}
	// Cancellation may arrive while the recognizer is running. Its callback
	// output is still token-matched, but the session no longer owns the right
	// to publish a recovered result after that physical cancel edge.
	s.mu.Lock()
	superseded := s.phase != inputClosed
	s.mu.Unlock()
	if superseded {
		return Recovery{}, nil
	}
	if terminal.Kind != EventFinal {
		return Recovery{}, terminal.Err
	}
	result := Recovery{Text: projection.Confirmed, PluginID: terminal.PluginID, Recognizer: terminal.Recognizer, SuffixAnchor: prefix}
	if strings.TrimSpace(prefix) != "" && strings.TrimSpace(result.Text) != "" {
		suffix, alignment := AlignSuffix(prefix, result.Text)
		switch alignment {
		case SuffixReady:
			result.Text = prefix + suffix
		case SuffixAlreadyComplete:
			result.Text = prefix
		}
	}
	return result, terminal.Err
}

type DeliveryStatus string

const (
	ConfirmedInserted      DeliveryStatus = "confirmed_inserted"
	SentUnverified         DeliveryStatus = "sent_unverified"
	BlockedBeforeSend      DeliveryStatus = "blocked_before_send"
	ClipboardRestoreFailed DeliveryStatus = "clipboard_restore_failed"
	AvailableToCopy        DeliveryStatus = "available_to_copy"
)

// OriginalTarget is an opaque handle interpreted only by the delivery adapter.
// SuffixAnchor describes a confirmed prefix and grants no editor write rights.
type OwnedText struct {
	Token           bridge.SessionToken
	Text            string
	OwnedByMiMac    bool
	OriginalTarget  any
	AllowFinalFocus bool
	SuffixAnchor    string
}

type DeliveryResult struct {
	Status           DeliveryStatus
	ClipboardHandled bool
	Err              error
}

type DeliverySink interface {
	Deliver(context.Context, OwnedText) DeliveryResult
}

type DeliveryFunc func(context.Context, OwnedText) DeliveryResult

func (f DeliveryFunc) Deliver(ctx context.Context, req OwnedText) DeliveryResult {
	return f(ctx, req)
}

// Settle closes the terminal gate before calling an adapter that can write.
// A sink can report an existing editor receipt without making a second write.
func (s *MiddleLayerSession) Settle(ctx context.Context, req OwnedText, sink DeliverySink) (DeliveryResult, bool) {
	s.mu.Lock()
	if req.Token != s.token || s.phase == awaitingPublication || s.phase == closed {
		s.mu.Unlock()
		return DeliveryResult{}, false
	}
	s.phase = awaitingPublication
	s.projection = Projection{Confirmed: req.Text}
	s.mu.Unlock()
	if sink == nil {
		return DeliveryResult{Status: AvailableToCopy}, true
	}
	if err := ctx.Err(); err != nil {
		return DeliveryResult{Status: BlockedBeforeSend, Err: err}, true
	}
	return sink.Deliver(ctx, req), true
}

// PublishFinal emits the sole final projection and history payload. A legacy
// observer may have resolved its actual editor text during Settle.
func (s *MiddleLayerSession) PublishFinal(final Event, publish func(Event)) bool {
	s.mu.Lock()
	if final.Token != s.token || s.phase != awaitingPublication || final.Kind != EventFinal ||
		strings.TrimSpace(final.Text) == "" || final.Source == "" {
		s.mu.Unlock()
		return false
	}
	s.phase = closed
	s.projection = Projection{Confirmed: final.Text}
	s.mu.Unlock()
	publish(final)
	return true
}
