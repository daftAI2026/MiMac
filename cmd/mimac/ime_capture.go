package main

import (
	"strings"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/imecapture"
	"mimac.local/mimac/internal/adapters/keyoutput"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/runningapp"
)

type imeCaptureTarget interface {
	CheckFocus() error
	InsertFinal(string, bool) (bool, error)
	Close() error
}

// One AppKit client belongs to one Core token. The owner thread seals the
// receipt before closing done. The settlement worker reads it only after Done.
type imeCaptureRelay struct {
	token        bridge.SessionToken
	target       imeCaptureTarget
	sink         *imecapture.Sink
	valid        func() bool
	owner        func(func())
	panel        func()
	done         chan struct{}
	released     func() bool
	draft        func(string)
	lateCommit   bool
	finishPosted bool
	frozen       bool
	interrupted  bool
	text         string
	settled      bool
}

func newIMECaptureRelay(token bridge.SessionToken, target imeCaptureTarget, valid func() bool, owner func(func())) *imeCaptureRelay {
	r := &imeCaptureRelay{token: token, target: target, valid: valid, owner: owner, done: make(chan struct{})}
	r.sink = imecapture.NewSink(r.receive)
	return r
}

func (r *imeCaptureRelay) receive(event imecapture.Event) {
	if !r.valid() {
		r.invalidate()
		return
	}
	if r.released == nil {
		// The press has not been admitted by the audio host yet.
		r.invalidate()
		return
	}
	switch event.Kind {
	case "marked":
		if r.draft != nil {
			r.draft(event.Text)
		}
	case "unmark", "insert":
		if r.draft != nil {
			r.draft("")
		}
		if event.Kind == "insert" && strings.TrimSpace(event.Text) != "" && r.released() {
			r.lateCommit = true
		}
	case "limit", "rejected-range":
		r.invalidate()
	}
}

func (r *imeCaptureRelay) freeze() {
	if r.frozen {
		return
	}
	r.frozen = true
	if r.lateCommit {
		r.text = r.sink.CommittedDocument()
	}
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

// Blur callbacks run inside an AppKit notification. Seal immediately so
// unmark/insert callbacks from the same notification cannot extend the receipt.
func (r *imeCaptureRelay) interrupt() {
	if r.frozen {
		return
	}
	r.interrupted = true
	if r.draft != nil {
		r.draft("")
	}
	r.freeze()
	go r.owner(r.finish)
}

func (r *imeCaptureRelay) invalidate() {
	r.lateCommit = false
	r.interrupt()
}

func (r *imeCaptureRelay) Stop() {
	r.owner(func() {
		if !r.frozen && !r.valid() {
			r.interrupted = true
		}
		r.finish()
	})
}
func (r *imeCaptureRelay) Done() <-chan struct{} { return r.done }
func (r *imeCaptureRelay) Close()                { _ = r.target.Close() }

func (r *imeCaptureRelay) Evidence() textoutput.DictationEditorEvidence {
	if strings.TrimSpace(r.text) != "" {
		return textoutput.DictationEditorCommitted
	}
	return textoutput.DictationEditorUnobserved
}

func (r *imeCaptureRelay) Settle(_ string, delivery textoutput.DictationRelayDelivery) textoutput.DictationRelayResult {
	if r.settled {
		return textoutput.DictationRelayResult{}
	}
	r.settled = true
	result := textoutput.DictationRelayResult{Text: r.text}
	if delivery.Allowed && !delivery.ReceiverStopped && !r.interrupted &&
		strings.TrimSpace(r.text) != "" && r.target.CheckFocus() == nil {
		handled, err := r.target.InsertFinal(r.text, delivery.KeepClipboard)
		result.Delivered, result.ClipboardHandled = err == nil, handled
	}
	return result
}

func (s *shell) tryIMECapture(token bridge.SessionToken, valid func() bool, capture func() (imeCaptureTarget, error),
	open func(*imecapture.Sink, func() bool, func()) func(), owner func(func())) *imeCaptureRelay {
	if !s.preferencesState.value.ExperimentalIMECapture || !valid() {
		return nil
	}
	target, err := capture()
	if err != nil {
		return nil
	}
	r := newIMECaptureRelay(token, target, valid, owner)
	r.panel = open(r.sink, valid, r.interrupt)
	if r.panel == nil || r.frozen {
		r.Stop()
		r.Close()
		return nil
	}
	return r
}

func (s *shell) finishIMECaptureShortcut(token bridge.SessionToken) {
	if p := s.relayPress; p != nil && p.token == token && p.capture != nil && p.released.Load() {
		p.capture.finishPosted = true
	}
}

// Called before the one existing tool shortcut. The audio host adopts the
// staged slot only if it admits the exact token; the dispatch tail retires it
// otherwise, including an uncertain shortcut submission.
func (s *shell) stageIMECapture(token bridge.SessionToken) func() {
	if old := s.relayPress; old != nil && old.capture != nil && old.released.Load() {
		// The producer has no token in its callbacks. During a rapid
		// follow-up use the direct route while the previous slot retires.
		s.supersedeDictationRelay()
		return nil
	}
	if !s.preferencesState.value.ExperimentalIMECapture || s.preferencesState.loadFailed {
		return nil
	}
	tool := s.selectedVoiceTool()
	if s.closing || s.coordinator == nil || !voiceToolUsesNativeMarkedText(tool) || tool.id != s.liveAudio.toolID ||
		token.Device().Generation() != s.liveAudio.generation {
		return nil
	}
	state := s.coordinator.core.Snapshot()
	if !state.HasSession || state.Session.Token != token {
		return nil
	}
	keys := state.Session.Binding.Keys()
	source, required := requiredInputSourceForSelection(tool)
	pid, err := runningapp.FrontmostPID()
	if !required || err != nil || pid <= 0 {
		return nil
	}
	valid := func() bool {
		front, err := runningapp.FrontmostPID()
		if err != nil || front != pid {
			return false
		}
		current, err := s.inputSourceController().CurrentID()
		return err == nil && current == source
	}
	r := s.tryIMECapture(token, valid, func() (imeCaptureTarget, error) {
		target, err := textoutput.CaptureFinalDictationTarget()
		if err == nil && target.CapturedProcessID() != pid {
			_ = target.Close()
			return nil, textoutput.ErrTargetChanged
		}
		return target, err
	}, func(sink *imecapture.Sink, validate func() bool, interrupt func()) func() {
		onBlur := func() {
			traceAudioSession(token.Device().Generation(), 0, token.ID(), "ime_capture_interrupted", nil)
			interrupt()
		}
		return imecapture.OpenPanel(sink, validate, onBlur, func(event uintptr) bool {
			return keyoutput.MatchesPostedModifier(event, keys)
		})
	}, mygo.RunOnMain)
	if r == nil {
		traceAudioSession(token.Device().Generation(), 0, token.ID(), "ime_capture_direct_fallback", nil)
		return nil
	}
	traceAudioSession(token.Device().Generation(), 0, token.ID(), "ime_capture_armed", nil)
	s.stagedIMECapture = r
	return func() {
		if s.stagedIMECapture == r {
			s.stagedIMECapture = nil
			r.Stop()
			r.Close()
		}
	}
}
