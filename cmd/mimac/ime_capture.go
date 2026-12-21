// [INPUT] Slot receipts, original editor evidence and press guards.
// [OUTPUT] One guarded delivery or manual recovery.
// [POS] Experimental input method capture settlement.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/imecapture"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/platform/runningapp"
)

type imeCaptureTarget interface {
	HasFieldIdentity() bool
	BindCommitFocus() error
	CheckFocus() error
	OriginalUnchanged() bool
	InsertFinalWithClipboardGuard(string, bool, func() bool, *textoutput.ClipboardGuard) (bool, error)
	Close() error
}

type imeOriginalCommitObserver interface {
	CanObserveOriginalCommit() bool
	ObserveOriginalCommit() string
}

type imeFinishState uint8

const (
	imeFinishPending imeFinishState = iota
	imeFinishInFlight
	imeFinishSubmitted
	imeFinishUncertain
)

type imeCapturePreparation string

const (
	imeCaptureReady           imeCapturePreparation = "armed"
	imeCaptureNoTarget        imeCapturePreparation = "no_target"
	imeCaptureNoField         imeCapturePreparation = "no_field"
	imeCaptureContextMismatch imeCapturePreparation = "context_mismatch"
	imeCaptureContextChanged  imeCapturePreparation = "front_or_source_changed"
	imeCaptureCanceled        imeCapturePreparation = "user_canceled"
)

var errIMECaptureFocusNotRestored = errors.New("input method capture could not verify the original keyboard target")

// One AppKit client belongs to one Core token. The owner thread seals the
// candidate before closing done. The settlement worker reads it after Done.
type imeCaptureRelay struct {
	token          bridge.SessionToken
	target         imeCaptureTarget
	sink           *imecapture.Sink
	valid          func() bool
	current        func() bool
	owner          func(func())
	panel          func()
	done           chan struct{}
	released       func() bool
	draft          func(string, string)
	revokeDraft    func()
	finishState    imeFinishState
	sourceEOF      bool
	frozen         bool
	interrupted    bool
	complete       bool
	originalCommit string
	middle         *dictation.MiddleLayerSession
	recoverySink   dictation.DeliverySink
	heldToDeadline bool
	ownsKeyboard   func() bool

	panelOpenAt, panelArmedAt, shortcutAt time.Time
	firstMarkedAt, firstInsertAt          time.Time
	markedUpdates                         int
	insertUpdates                         int
	finishStartedAt                       time.Time
	lastInsertAt                          time.Time
}

func newIMECaptureRelay(token bridge.SessionToken, target imeCaptureTarget, valid func() bool, owner func(func())) *imeCaptureRelay {
	r := &imeCaptureRelay{token: token, target: target, valid: valid, owner: owner, done: make(chan struct{}), middle: dictation.NewSession(token)}
	r.sink = imecapture.NewSink(r.receive)
	r.sink.Guard(func() bool {
		if !r.valid() {
			r.interrupt()
			return false
		}
		return r.released != nil
	})
	return r
}

func (r *imeCaptureRelay) receive(event imecapture.Event) {
	switch event.Kind {
	case "marked", "unmark", "insert":
		input := dictation.Event{Token: r.token, Kind: dictation.EventDraft, Text: event.Text,
			ReplaceConfirmed: true, Confirmed: r.sink.Receipt().Confirmed}
		if event.Kind == "marked" {
			if r.markedUpdates == 0 {
				r.firstMarkedAt = time.Now()
			}
			r.markedUpdates++
		}
		if event.Kind == "insert" {
			r.insertUpdates++
			r.lastInsertAt = time.Now()
			if r.insertUpdates == 1 {
				r.firstInsertAt = r.lastInsertAt
			}
			input.Kind = dictation.EventSegment
			// Only the still-owned slot can establish a native destination.
			// A later segment replaces this binding. A failed lookup must
			// never fall back to the press-time field.
			if r.released() && (r.finishState == imeFinishInFlight || r.finishState == imeFinishSubmitted) && r.ownsKeyboard != nil {
				if !r.ownsKeyboard() {
					r.interrupt()
					return
				}
				_ = r.target.BindCommitFocus()
			}
		}
		r.project(input)
	case "limit", "rejected-range":
		r.interrupt()
	}
}

func (r *imeCaptureRelay) project(event dictation.Event) {
	projection, accepted := r.middle.Receive(event)
	if accepted && r.draft != nil {
		r.draft(projection.Confirmed, projection.Draft)
	}
}

func (r *imeCaptureRelay) markInterrupted() {
	r.interrupted = true
	r.draft = nil
	if r.revokeDraft != nil {
		r.revokeDraft()
	}
	r.project(dictation.Event{Token: r.token, Kind: dictation.EventStopped})
}

func (r *imeCaptureRelay) freeze() {
	if r.frozen {
		return
	}
	r.frozen = true
	r.complete = r.sink.Receipt().Complete
	r.sink.Close()
}

func (r *imeCaptureRelay) finish() {
	r.freeze()
	if r.panel != nil {
		closePanel := r.panel
		r.panel = nil
		closePanel()
	}
	select {
	case <-r.done:
	default:
		close(r.done)
	}
}

// Blur callbacks run inside an AppKit notification. Seal the document
// immediately and defer window destruction until the notification returns.
func (r *imeCaptureRelay) interrupt() {
	if r.frozen {
		return
	}
	r.markInterrupted()
	r.freeze()
	go r.owner(r.finish)
}

func (r *imeCaptureRelay) Stop() { r.stop(false) }

func (r *imeCaptureRelay) stop(deadline bool) {
	r.owner(func() {
		if !r.frozen {
			if !r.valid() {
				r.markInterrupted()
			} else if deadline && r.panel != nil {
				if r.ownsKeyboard != nil && r.ownsKeyboard() {
					r.heldToDeadline = true
				} else {
					r.markInterrupted()
				}
			}
		}
		r.finish()
	})
}

func (r *imeCaptureRelay) Done() <-chan struct{} { return r.done }
func (r *imeCaptureRelay) Close()                { _ = r.target.Close() }

func (r *imeCaptureRelay) Evidence() textoutput.DictationEditorEvidence {
	if strings.TrimSpace(r.middle.Projection().Confirmed) != "" {
		return textoutput.DictationEditorCommitted
	}
	return textoutput.DictationEditorUnobserved
}

// Read the sealed receipt only after Done. An armed slot can drain all audio
// without ever receiving a complete AppKit commit.
func (r *imeCaptureRelay) needsRecovery() bool {
	return r.interrupted || !r.complete || r.Evidence() != textoutput.DictationEditorCommitted
}

func (r *imeCaptureRelay) traceSealed() {
	event := "ime_capture_sealed_empty"
	switch {
	case r.originalCommit != "":
		event = "ime_capture_original_editor_commit"
	case r.interrupted:
		event = "ime_capture_sealed_interrupted"
	case !r.complete && (r.markedUpdates != 0 || r.insertUpdates != 0):
		event = "ime_capture_sealed_incomplete"
	case r.Evidence() == textoutput.DictationEditorCommitted:
		event = "ime_capture_sealed_confirmed"
	}
	traceIMECaptureSettlement(r, event)
}

func (r *imeCaptureRelay) Settle(fallback string, delivery textoutput.DictationRelayDelivery) textoutput.DictationRelayResult {
	result, _ := r.settle(fallback, "", delivery)
	return result
}

func (r *imeCaptureRelay) settle(fallback, anchor string, delivery textoutput.DictationRelayDelivery) (textoutput.DictationRelayResult, bool) {
	select {
	case <-r.done:
	default:
		return textoutput.DictationRelayResult{}, false
	}
	result := textoutput.DictationRelayResult{Delivery: textoutput.DeliveryBlockedBeforeSend}
	req := dictation.OwnedText{Token: r.token, OriginalTarget: r.target, OwnedByMiMac: true, SuffixAnchor: anchor}
	var sink dictation.DeliverySink
	if r.released != nil && r.released() && r.sourceEOF {
		prefix := r.middle.Projection().Confirmed
		req.Text, result.Observed = prefix, true
		recovering := r.needsRecovery() || delivery.ReceiverStopped
		allowed := func() bool { return r.current == nil || r.current() }
		switch {
		case r.originalCommit != "":
			req.Text, req.OwnedByMiMac, result.Observed = r.originalCommit, false, true
			sink = dictation.DeliveryFunc(func(context.Context, dictation.OwnedText) dictation.DeliveryResult {
				return dictation.DeliveryResult{Status: dictation.ConfirmedInserted}
			})
		case recovering:
			if strings.TrimSpace(fallback) != "" {
				req.Text, result.Observed = fallback, false
				// A blur or receiver handoff can leave an external edit in
				// flight. Require a fresh, unchanged original editor as well as ownership.
				result.Suffix = textoutput.SuffixCaptureOnly
				req.AllowFinalFocus = delivery.Allowed && allowed() && !delivery.ReceiverStopped &&
					!r.interrupted && r.heldToDeadline && r.finishState == imeFinishSubmitted && r.valid() && r.target.OriginalUnchanged()
				if req.AllowFinalFocus {
					sink = r.recoverySink
				}
			} else {
				result.Suffix = textoutput.SuffixFallbackUnavailable
			}
		case delivery.Allowed && allowed() && r.valid() && r.finishState == imeFinishSubmitted &&
			r.complete && strings.TrimSpace(req.Text) != "":
			sink = dictation.DeliveryFunc(func(_ context.Context, req dictation.OwnedText) dictation.DeliveryResult {
				handled, err := req.OriginalTarget.(imeCaptureTarget).InsertFinalWithClipboardGuard(req.Text, delivery.KeepClipboard,
					func() bool { return allowed() && r.valid() }, delivery.Recovery)
				return deliveryResult(handled, err)
			})
		}
	}
	receipt, accepted := r.middle.Settle(context.Background(), req, sink)
	result.Text = req.Text
	if receipt.Status != "" && receipt.Status != dictation.AvailableToCopy {
		result.Delivery = textoutput.DeliveryStatus(receipt.Status)
	}
	result.Delivered = receipt.Status == dictation.ConfirmedInserted
	result.ClipboardHandled = receipt.ClipboardHandled
	if sink != nil && result.Suffix == textoutput.SuffixCaptureOnly &&
		result.Delivery != textoutput.DeliveryBlockedBeforeSend {
		result.Suffix = ""
	}
	return result, accepted
}

func (s *shell) tryIMECapture(token bridge.SessionToken, valid, requested func() bool, capture func() (imeCaptureTarget, error),
	open func(*imecapture.Sink, func() bool, func()) func(), owner func(func())) (*imeCaptureRelay, imeCapturePreparation, error) {
	if !requested() {
		return nil, imeCaptureCanceled, errIMECaptureFocusNotRestored
	}
	if !valid() {
		return nil, imeCaptureContextChanged, errIMECaptureFocusNotRestored
	}
	target, err := capture()
	if !valid() || errors.Is(err, textoutput.ErrTargetChanged) {
		if target != nil {
			_ = target.Close()
		}
		return nil, imeCaptureContextChanged, errIMECaptureFocusNotRestored
	}
	if err != nil {
		return nil, imeCaptureNoTarget, nil
	}
	if !target.HasFieldIdentity() {
		_ = target.Close()
		if !requested() {
			return nil, imeCaptureCanceled, errIMECaptureFocusNotRestored
		}
		return nil, imeCaptureNoField, nil
	}
	r := newIMECaptureRelay(token, target, valid, owner)
	r.panelOpenAt = time.Now()
	r.panel = open(r.sink, valid, r.interrupt)
	r.panelArmedAt = time.Now()
	if r.panel != nil && !r.frozen && requested() && valid() {
		return r, imeCaptureReady, nil
	}
	r.Stop()
	defer r.Close()
	if !valid() {
		return nil, imeCaptureContextChanged, errIMECaptureFocusNotRestored
	}
	if !requested() || r.interrupted {
		return nil, imeCaptureCanceled, errIMECaptureFocusNotRestored
	}
	if target.CheckFocus() != nil {
		return nil, imeCaptureContextMismatch, errIMECaptureFocusNotRestored
	}
	return nil, imeCaptureContextMismatch, nil
}

func (s *shell) beginIMECaptureFinish(token bridge.SessionToken) func(error) {
	p := s.relayPress
	if p == nil || p.token != token || p.capture == nil {
		return nil
	}
	r := p.capture
	if r.finishState != imeFinishPending {
		return nil
	}
	r.finishState = imeFinishInFlight
	r.finishStartedAt = time.Now()
	return func(err error) {
		if err != nil {
			r.finishState = imeFinishUncertain
			return
		}
		r.finishState = imeFinishSubmitted
	}
}

// Called before the one existing tool shortcut. The audio host adopts the
// staged slot only if it admits the exact token; the dispatch tail retires it
// otherwise, including an uncertain shortcut submission.
func (s *shell) stageIMECapture(token bridge.SessionToken) (func(), error) {
	if old := s.relayPress; old != nil && old.capture != nil && old.released.Load() {
		// The producer has no token in its callbacks. A fast follow-up uses
		// the direct route only once the old slot has returned the keyboard.
		r := old.capture
		s.supersedeDictationRelay()
		if !r.valid() || r.target.CheckFocus() != nil {
			return nil, errIMECaptureFocusNotRestored
		}
		return nil, nil
	}
	if !s.preferencesState.value.ExperimentalIMECapture || s.preferencesState.loadFailed {
		return nil, nil
	}
	tool := s.selectedVoiceTool()
	if s.closing || s.coordinator == nil || !voiceToolUsesNativeMarkedText(tool) || !s.pressTargetMatches(token, tool) {
		return nil, nil
	}
	requested := func() bool {
		state := s.coordinator.core.Snapshot()
		return !s.closing && state.HasSession && state.Session.Token == token
	}
	if !requested() {
		return nil, errIMECaptureFocusNotRestored
	}
	keys := s.coordinator.core.Snapshot().Session.Binding.Keys()
	source, required := requiredInputSourceForSelection(tool)
	if h := s.audioSession; h != nil {
		if p, ok := h.planFor(token); ok && p.action.Spec().ActionID != "" && tool.requiredInputSource != nil {
			source, required = tool.requiredInputSource(p.action.Spec().ActionID)
		}
	}
	pid, err := runningapp.FrontmostPID()
	if !required || err != nil || pid <= 0 {
		return nil, nil
	}
	valid := func() bool {
		front, err := runningapp.FrontmostPID()
		if err != nil || front != pid {
			return false
		}
		current, err := s.inputSourceController().CurrentID()
		return err == nil && current == source
	}
	var ownsKeyboard func() bool
	r, preparation, err := s.tryIMECapture(token, valid, requested, func() (imeCaptureTarget, error) {
		target, err := textoutput.CaptureIMEDictationFocus(pid)
		if err != nil {
			return nil, err
		}
		return target, nil
	}, func(sink *imecapture.Sink, validate func() bool, interrupt func()) func() {
		onInterruption := func(reason string) {
			traceAudioSession(token.Device().Generation(), 0, token.ID(), "ime_capture_interrupted", nil)
			traceAudioSession(token.Device().Generation(), 0, token.ID(), "ime_capture_interrupt_"+reason, nil)
			interrupt()
		}
		var closePanel func()
		closePanel, ownsKeyboard = imecapture.OpenPanel(sink, validate, onInterruption, func(event uintptr) bool {
			return keyoutput.MatchesPostedModifier(event, keys)
		})
		return closePanel
	}, mygo.RunOnMain)
	traceAudioSession(token.Device().Generation(), 0, token.ID(), "ime_capture_"+string(preparation), err)
	if r == nil {
		return nil, err
	}
	r.ownsKeyboard = ownsKeyboard
	s.stagedIMECapture = r
	return func() {
		if s.stagedIMECapture == r {
			s.stagedIMECapture = nil
			r.Stop()
			r.Close()
		}
	}, nil
}
