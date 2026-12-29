// [INPUT] Release-bound transcript targets and final recognition text.
// [OUTPUT] Renderer preparation lifetime, final-focus capture, and single-use delivery.
// [POS] Host handoff to the text-output adapter.
package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
)

// The final was valid but no output transaction could start. Keep the
// concrete cause alongside this distinction for the delivery trace.
var errDirectFocusUnavailable = errors.New("direct final focus unavailable")

// Direct recognizers return text to MiMac. Prepare accessibility while the user
// speaks, then resolve the actual insertion point when the final result arrives.
type directTranscript struct {
	mu               sync.Mutex
	preparation      transcriptTarget
	destination      transcriptTarget
	capture          func() (transcriptTarget, error)
	captureErr       error
	targetCapture    directTargetTiming
	captureCompleted time.Time
	checksProtection bool // Only a successful protected-input check can attest a safe bind.
	consumed         bool
}

// directTargetTiming contains only durations around target binding and delivery.
// It never carries transcript text, AX values, or target identity.
type directTargetTiming struct {
	Measured                 bool
	CaptureUS                int64
	CaptureToDeliveryStartUS int64
}

func (t directTargetTiming) sanitized() directTargetTiming {
	if !t.Measured {
		return directTargetTiming{}
	}
	const maxTimingUS = int64(60_000_000)
	t.CaptureUS = min(max(t.CaptureUS, 0), maxTimingUS)
	t.CaptureToDeliveryStartUS = min(max(t.CaptureToDeliveryStartUS, 0), maxTimingUS)
	return t
}

// transcriptTargetHandoff owns the one pending target captured for a physical
// press, then associates it with the Core session token that consumed it. Both
// Apple and Hex use this same handoff so final delivery and cleanup do not
// depend on provider-specific route maps.
type transcriptTargetHandoff struct {
	name     string
	capture  func() (transcriptTarget, error)
	mu       sync.Mutex
	pending  transcriptTarget
	sessions map[bridge.SessionToken]*transcriptTargetLease
}

type transcriptTargetLease struct {
	mu             sync.Mutex
	target         transcriptTarget
	delivered      bool
	deliveryClosed bool
}

func newTranscriptTargetHandoff(name string, capture func() (transcriptTarget, error)) *transcriptTargetHandoff {
	return &transcriptTargetHandoff{
		name: name, capture: capture, sessions: make(map[bridge.SessionToken]*transcriptTargetLease),
	}
}

func (h *transcriptTargetHandoff) BeforeStart(ctx context.Context) error {
	if h == nil || h.capture == nil {
		return errors.New("transcript target capture is unavailable")
	}
	if ctx == nil {
		return fmt.Errorf("%s route: start context is required", h.name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := h.capture()
	if err != nil {
		if target != nil {
			err = errors.Join(err, target.Close())
		}
		return err
	}
	if target == nil {
		return fmt.Errorf("%s route: text input target unavailable", h.name)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, target.Close())
	}
	h.mu.Lock()
	old := h.pending
	h.pending = target
	h.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

func (h *transcriptTargetHandoff) Bind(token bridge.SessionToken) (transcriptTarget, error) {
	if h == nil {
		return nil, errors.New("transcript target handoff is unavailable")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.sessions[token]; exists {
		return nil, fmt.Errorf("%s route: transcript target already bound to token", h.name)
	}
	target := h.pending
	if target == nil {
		return nil, fmt.Errorf("%s route: text target was not captured before start", h.name)
	}
	h.pending = nil
	h.sessions[token] = &transcriptTargetLease{target: target}
	return target, nil
}

func (h *transcriptTargetHandoff) Deliver(token bridge.SessionToken, text string) error {
	_, err := h.deliverFinal(token, text, directFinalOptions{})
	return err
}

type directFinalOptions struct {
	keep       bool
	guard      *textoutput.ClipboardGuard
	diagnostic *textoutput.DeliveryDiagnostic
	timing     *directTargetTiming
	startedAt  time.Time
}

func (h *transcriptTargetHandoff) deliverFinal(token bridge.SessionToken, text string, options directFinalOptions) (bool, error) {
	startedAt := time.Now()
	if h == nil {
		return false, errors.New("transcript target handoff is unavailable")
	}
	h.mu.Lock()
	lease := h.sessions[token]
	h.mu.Unlock()
	if lease == nil {
		return false, fmt.Errorf("%s route: text result belongs to a retired session", h.name)
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	if lease.deliveryClosed {
		return false, fmt.Errorf("%s route: transcript delivery is closed", h.name)
	}
	if lease.target == nil {
		return false, fmt.Errorf("%s route: text target already released", h.name)
	}
	if text == "" {
		return false, nil
	}
	if lease.delivered {
		return false, fmt.Errorf("%s route: %w", h.name, textoutput.ErrAlreadySubmitted)
	}
	// Consume before attempting the target write. An uncertain native error
	// must not permit a late result to write into the next focused field.
	lease.delivered = true
	if d, ok := lease.target.(*directTranscript); ok {
		options.startedAt = startedAt
		handled, err := d.insertFinal(text, options)
		if err == nil && options.diagnostic != nil {
			var timing directTargetTiming
			if options.timing != nil {
				timing = *options.timing
			}
			traceDirectFinalSuccess(token, *options.diagnostic, timing)
		}
		return handled, err
	}
	if target, ok := lease.target.(finalDictationTarget); ok {
		return target.InsertFinal(text, options.keep)
	}
	return false, lease.target.Insert(text)
}

func (h *transcriptTargetHandoff) Retire(token bridge.SessionToken) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if lease := h.sessions[token]; lease != nil {
		lease.mu.Lock()
		lease.deliveryClosed = true
		delete(h.sessions, token)
		lease.mu.Unlock()
	}
	h.mu.Unlock()
}

// CloseAndRetire closes an Apple target and prevents any already-looked-up
// delivery from racing the close. The map entry is removed even on close error;
// the sink retains its target and can retry closing it directly.
func (h *transcriptTargetHandoff) CloseAndRetire(token bridge.SessionToken) (bool, error) {
	if h == nil {
		return false, nil
	}
	h.mu.Lock()
	lease := h.sessions[token]
	if lease == nil {
		h.mu.Unlock()
		return false, nil
	}
	lease.mu.Lock()
	h.mu.Unlock()
	lease.deliveryClosed = true
	err := releaseTranscriptTarget(&lease.target)
	lease.mu.Unlock()
	h.mu.Lock()
	if h.sessions[token] == lease {
		delete(h.sessions, token)
	}
	h.mu.Unlock()
	return true, err
}

// CloseTarget blocks delivery before closing. If Close reports an error, keep
// the target in its closed lease so a later cleanup attempt can retry it.
func (h *transcriptTargetHandoff) CloseTarget(token bridge.SessionToken) (bool, error) {
	if h == nil {
		return false, nil
	}
	h.mu.Lock()
	lease := h.sessions[token]
	h.mu.Unlock()
	if lease == nil {
		return false, nil
	}
	lease.mu.Lock()
	defer lease.mu.Unlock()
	lease.deliveryClosed = true
	return true, releaseTranscriptTarget(&lease.target)
}

// The caller holds the owning lease or transcript lock. Once delivery is
// closed, a failed release retains only the right to retry cleanup.
func releaseTranscriptTarget(slot *transcriptTarget) error {
	if *slot != nil {
		if err := (*slot).Close(); err != nil {
			return err
		}
		*slot = nil
	}
	return nil
}

func (h *transcriptTargetHandoff) ClosePending() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	target := h.pending
	h.pending = nil
	h.mu.Unlock()
	if target != nil {
		return target.Close()
	}
	return nil
}

func beginDirectTranscript() (transcriptTarget, error) {
	// CaptureDirectFinalDeliveryTarget rejects secure input and requires
	// unprotected focus evidence, including a verified root for constrained paste.
	return &directTranscript{preparation: textoutput.BeginDictation(), checksProtection: true, capture: func() (transcriptTarget, error) {
		t, err := textoutput.CaptureDirectFinalDeliveryTarget()
		if err != nil {
			return nil, err
		}
		return t, nil
	}}, nil
}

func newDirectTranscriptTarget(preparation transcriptTarget, capture func() (transcriptTarget, error)) (transcriptTarget, error) {
	if capture == nil {
		return nil, errors.New("direct transcript target capture is unavailable")
	}
	return &directTranscript{preparation: preparation, capture: capture}, nil
}

// A fixed target supplied by a caller already owns its insertion point.
// Direct recognizers bind when the route first receives the final text, before
// the completion is queued for delivery on the Core owner.
func bindFinalTranscriptTarget(target transcriptTarget, text string) bool {
	d, ok := target.(*directTranscript)
	if !ok || text == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.consumed || d.capture == nil {
		return false
	}
	// End key-down preparation before binding the final focus. A pending
	// preparation must stop issuing renderer requests during delivery.
	capture := d.capture
	d.capture = nil
	if err := releaseTranscriptTarget(&d.preparation); err != nil {
		d.captureErr = err
		return false
	}
	captureStarted := time.Now()
	d.destination, d.captureErr = capture()
	d.captureCompleted = time.Now()
	d.targetCapture = directTargetTiming{
		Measured:  true,
		CaptureUS: max(0, d.captureCompleted.Sub(captureStarted).Microseconds()),
	}
	if d.captureErr != nil {
		if errors.Is(d.captureErr, textoutput.ErrTargetChanged) || errors.Is(d.captureErr, context.DeadlineExceeded) ||
			errors.Is(d.captureErr, textoutput.ErrNoFocusedElement) || errors.Is(d.captureErr, textoutput.ErrNoFrontmostApp) ||
			textoutput.IsTransientFocusError(d.captureErr) {
			d.captureErr = errors.Join(errDirectFocusUnavailable, d.captureErr)
		}
		d.captureErr = errors.Join(d.captureErr, releaseTranscriptTarget(&d.destination))
	} else if d.destination == nil {
		d.captureErr = textoutput.ErrNoInsertionTarget
	}
	return d.captureErr == nil && d.checksProtection
}

func (d *directTranscript) Insert(text string) error {
	_, err := d.InsertFinal(text, false)
	return err
}

func (d *directTranscript) InsertFinal(text string, keep bool) (bool, error) {
	return d.insertFinal(text, directFinalOptions{keep: keep, startedAt: time.Now()})
}

func (d *directTranscript) insertFinal(text string, options directFinalOptions) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if text == "" {
		return false, nil
	}
	if d.consumed {
		return false, textoutput.ErrAlreadySubmitted
	}
	d.consumed = true
	if options.startedAt.IsZero() {
		options.startedAt = time.Now()
	}
	if options.timing != nil && d.targetCapture.Measured {
		timing := d.targetCapture
		if !d.captureCompleted.IsZero() {
			timing.CaptureToDeliveryStartUS = max(0, options.startedAt.Sub(d.captureCompleted).Microseconds())
		}
		*options.timing = timing
	}
	if d.captureErr != nil {
		return false, d.captureErr
	}
	if d.destination == nil {
		return false, textoutput.ErrNoInsertionTarget
	}
	if target, ok := d.destination.(*textoutput.DictationTarget); ok {
		handled, err := target.InsertFinalWithClipboardGuard(text, options.keep, options.guard)
		if err == nil && options.diagnostic != nil {
			*options.diagnostic = target.FinalDiagnostic()
		}
		return handled, err
	}
	if target, ok := d.destination.(finalDictationTarget); ok {
		return target.InsertFinal(text, options.keep)
	}
	return false, d.destination.Insert(text)
}

func (d *directTranscript) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.consumed = true
	return errors.Join(releaseTranscriptTarget(&d.preparation), releaseTranscriptTarget(&d.destination))
}
