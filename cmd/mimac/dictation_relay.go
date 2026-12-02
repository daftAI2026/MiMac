package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/dictationhistory"
)

const dictationCommitWindow = 2 * time.Second

type relayDeliveryOutcome string

const (
	relayDelivered       relayDeliveryOutcome = "delivered"
	relayAvailableToCopy relayDeliveryOutcome = "available-to-copy"
	relaySuperseded      relayDeliveryOutcome = "superseded"
	relayEmpty           relayDeliveryOutcome = "empty"
)

// The source adapter owns stop and EOF. This interface only relates that
// press's final text to editable fields and permits one settlement.
type dictationRelayObserver interface {
	Stop()
	Done() <-chan struct{}
	Evidence() textoutput.DictationEditorEvidence
	Settle(string, textoutput.DictationRelayDelivery) textoutput.DictationRelayResult
	Close()
}

func (p *historyPress) retireRelay() {
	if p == nil || p.relay == nil {
		return
	}
	p.relay.Stop()
	go func() {
		<-p.relay.Done()
		p.relay.Close()
	}()
}

func (s *shell) supersedeDictationRelay() {
	if p := s.relayPress; p != nil && p.released.Load() {
		if p.cancel != nil {
			p.cancel()
		}
		p.awaitingCommit.Store(false)
		p.relay.Stop()
		s.relayPress = nil
		if s.clipboardPress == p {
			s.clipboardPress = nil
		}
	}
}

func (s *shell) beginDictationRelay(p *historyPress) {
	s.relayPress = p
	reader := s.audioSession.localCaptionFor(p.token)
	feed := &s.voiceOverlay.interim
	p.relay = textoutput.ObserveDictationRelay(p.released.Load, func(draft string) {
		feed.publishNative(p.observed, p.token, draft)
	}, func(safe bool) {
		feed.allowLocal(p.observed, p.token, safe)
		if reader != nil && safe && p.observed.Err() == nil {
			reader.SetEligible(true)
		}
	})
}

func (s *shell) settleAudioRelay(p *historyPress, c audiosession.Completion, post func(func())) {
	if !p.released.Load() {
		if p.cancel != nil {
			p.cancel()
		}
		if s.historyObserved == p {
			s.historyObserved = nil
		}
		if s.relayPress == p {
			s.relayPress = nil
		}
		if s.clipboardPress == p {
			s.clipboardPress = nil
		}
		p.retireRelay()
		return
	}
	receiverStopped := errors.Is(c.Err, errCompatReceiverStopped)
	eligible := c.SourceFinished && !c.CleanupFailed && (c.Err == nil || receiverStopped)
	p.awaitingCommit.Store(eligible)
	if !eligible {
		p.relay.Stop()
	}
	pcm := c.Recording
	if pcm == nil {
		pcm = c.ReceiverPCM
	}
	var audio *interruptedRecordingSnapshot
	if eligible && pcm != nil && pcm.Token == p.token {
		audio, _ = snapshotInterruptedRecording(pcm)
	}
	transcribe := s.dictationFallback()
	if s.interruptedRecognizer == nil {
		s.interruptedRecognizer = make(chan struct{}, 1)
	}
	gate := s.interruptedRecognizer
	if post == nil {
		post = mygo.RunOnMain
	}
	go func() {
		timer := time.NewTimer(dictationCommitWindow)
		defer timer.Stop()
		select {
		case <-p.relay.Done():
		case <-timer.C:
			p.relay.Stop()
			<-p.relay.Done()
		}
		var final dictationFinal
		var err error
		attempted := false
		evidence := p.relay.Evidence()
		if audio != nil {
			if evidence != textoutput.DictationEditorCommitted &&
				(receiverStopped || (p.awaitingCommit.Load() && evidence == textoutput.DictationEditorNoCommit)) {
				attempted = true
				final, err = transcribeRelayPCM(gate, audio, transcribe)
			}
			clear(audio.samples)
		}
		post(func() {
			defer p.relay.Close()
			if p.cancel != nil {
				p.cancel()
			}
			if s.historyObserved == p {
				s.historyObserved = nil
			}
			if !s.closing {
				if attempted {
					traceAudioSession(p.token.Device().Generation(), 0, p.token.ID(), "dictation_relay_transcription", err)
				}
				outcome := s.completeAudioRelay(p, final, eligible, receiverStopped)
				traceDictationRelayDelivery(p.token, outcome)
			}
		})
	}()
}

func transcribeRelayPCM(gate chan struct{}, audio *interruptedRecordingSnapshot, transcribe dictationFallbackRecognizer) (dictationFinal, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return dictationFinal{}, ctx.Err()
	}
	text, recognizer, err := transcribe(ctx, audio.sampleRate, audio.samples)
	if err != nil {
		return dictationFinal{}, err
	}
	return dictationFinal{text: text, source: dictationhistory.TranscriptSourceFallback, recognizer: recognizer}, nil
}

func (s *shell) completeAudioRelay(p *historyPress, final dictationFinal, allowDelivery, receiverStopped bool) relayDeliveryOutcome {
	current := s.relayPress == p
	defer func() {
		p.awaitingCommit.Store(false)
		if s.relayPress == p {
			s.relayPress = nil
		}
		if s.clipboardPress == p {
			s.clipboardPress = nil
		}
		if current {
			s.invalidateDeviceView()
		}
	}()
	if current && s.coordinator != nil && s.coordinator.core != nil {
		state := s.coordinator.core.Snapshot()
		current = state.Generation == p.token.Device().Generation() &&
			(!state.HasSession || state.Session.Token == p.token) &&
			s.currentVoiceTool == p.toolID && s.liveAudio.toolID == p.toolID
	}
	result := p.relay.Settle(final.text, textoutput.DictationRelayDelivery{
		Allowed: current && allowDelivery, KeepClipboard: current && s.shouldKeepFinalOnClipboard(p),
		ReceiverStopped: receiverStopped,
	})
	if result.ClipboardHandled && s.clipboardPress == p {
		s.clipboardPress = nil
	}
	if strings.TrimSpace(result.Text) == "" {
		if current && receiverStopped {
			s.finishVoiceOverlay(p.token, true)
		}
		return relayEmpty
	}
	if result.Observed {
		final = dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceObservedEditor}
	}
	if !s.publishDictationFinal(p.token, p, final) || !current {
		return relaySuperseded
	}
	s.keepFinalOnClipboard(p, final.text)
	if !result.Delivered {
		s.uninsertedDictation = result.Text
		return relayAvailableToCopy
	}
	s.finishVoiceOverlay(p.token, false)
	s.uninsertedDictation = ""
	if s.voiceStartBlocked == interruptedRecordingAvailable {
		s.voiceStartBlocked = ""
	}
	return relayDelivered
}

// The existing relay lease can keep its dot presentation alive across Core's
// audio terminal event. A newer press owns the normal live projection.
func (s *shell) pendingDictationRelay(generation uint64) *historyPress {
	p := s.relayPress
	if p != nil && p.awaitingCommit.Load() && p.token.Device().Generation() == generation &&
		s.currentVoiceTool == p.toolID && s.liveAudio.toolID == p.toolID {
		return p
	}
	return nil
}
