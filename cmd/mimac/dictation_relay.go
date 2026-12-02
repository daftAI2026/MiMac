package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

const dictationCommitWindow = 2 * time.Second

type relayDeliveryOutcome string

const (
	relayDelivered       relayDeliveryOutcome = "delivered"
	relayAvailableToCopy relayDeliveryOutcome = "available-to-copy"
	relaySentUnverified  relayDeliveryOutcome = "sent-unverified"
	relayRestoreFailed   relayDeliveryOutcome = "clipboard-restore-failed"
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
	if feed.PartialsEnabled() {
		s.beginVoiceInterim(p.token, p.toolID)
	}
	if r := s.stagedIMECapture; r != nil && r.token == p.token {
		s.stagedIMECapture = nil
		p.capture, p.relay = r, r
		r.released = p.released.Load
		r.current = func() bool { return s.relayPress == p && !s.closing }
		r.draft = func(confirmed, tentative string) {
			if !p.released.Load() {
				feed.publish(p.observed, p.token, confirmed, tentative)
			}
		}
		return
	}
	feed.requireRelayFocus(p.token)
	p.relay = textoutput.ObserveDictationRelay(p.released.Load, func(draft string) {
		if !p.released.Load() {
			feed.publishNative(p.observed, p.token, draft)
		}
	}, func(safe bool) {
		safe = safe && !p.released.Load()
		feed.allowLocal(p.observed, p.token, safe)
		if reader != nil && p.observed.Err() == nil {
			reader.SetEligible(safe)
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
	if p.capture != nil {
		p.capture.sourceEOF = eligible && c.SourcePCMRead &&
			(c.Event == bridge.SourceDrained(p.token) || (receiverStopped && c.Event == bridge.SourceFailed(p.token)))
		eligible = p.capture.sourceEOF
	}
	p.awaitingCommit.Store(eligible)
	if !eligible {
		p.relay.Stop()
	}
	pcm := c.Recording
	if pcm == nil {
		pcm = c.ReceiverPCM
	}
	var audio *interruptedRecordingSnapshot
	if eligible && (p.capture == nil || receiverStopped) && pcm != nil && pcm.Token == p.token {
		audio, _ = snapshotInterruptedRecording(pcm)
	}
	transcribe := s.dictationFallback()
	gate := s.dictationRecoveryGate()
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
			if receiverStopped || (p.awaitingCommit.Load() && evidence == textoutput.DictationEditorNoCommit) {
				attempted = true
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				final, err = transcribeRecordedDictation(ctx, gate, audio, dictationhistory.TranscriptSourceFallback, transcribe)
				cancel()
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
				s.completeAudioRelay(p, final, eligible, receiverStopped)
			}
		})
	}()
}

func (s *shell) completeAudioRelay(p *historyPress, final dictationFinal, allowDelivery, receiverStopped bool) (outcome relayDeliveryOutcome) {
	var receipt textoutput.DictationRelayResult
	defer func() {
		traceDictationRelayDelivery(p.token, outcome, receipt.Delivery, receipt.Diagnostic, receipt.Suffix)
	}()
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
	if !p.claimFinal(p.token) {
		return relaySuperseded
	}
	receipt = p.relay.Settle(final.text, textoutput.DictationRelayDelivery{
		Allowed: current && allowDelivery, KeepClipboard: current && s.shouldKeepFinalOnClipboard(p),
		ReceiverStopped: receiverStopped,
	})
	if receipt.Delivery == "" {
		receipt.Delivery = textoutput.DeliveryBlockedBeforeSend
		if receipt.Delivered {
			receipt.Delivery = textoutput.DeliveryConfirmedInserted
		}
	}
	result := receipt
	if result.ClipboardHandled && s.clipboardPress == p {
		s.clipboardPress = nil
	}
	if strings.TrimSpace(result.Text) == "" {
		if current && (receiverStopped || p.capture != nil) {
			s.finishVoiceOverlay(p.token, true)
		}
		return relayEmpty
	}
	if p.capture != nil && result.Observed {
		final = dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceIMECapture}
	} else if result.Observed {
		final = dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceObservedEditor}
	}
	if p.capture != nil {
		s.publishClaimedDictationFinal(p.token, p, final, current)
	} else {
		s.publishClaimedDictationFinal(p.token, p, final, p.toolID != "voice-doubao")
	}
	if !current {
		return relaySuperseded
	}
	if p.capture == nil || result.Delivered {
		s.keepFinalOnClipboard(p, final.text)
	}
	if result.Delivery == textoutput.DeliverySentUnverified || result.Delivery == textoutput.DeliveryClipboardRestoreFailed {
		s.finishVoiceOverlay(p.token, false)
		s.uninsertedDictation = ""
		if result.Suffix == textoutput.SuffixDeliveryUnconfirmed {
			s.uninsertedDictation = result.Text
		}
		if result.Delivery == textoutput.DeliveryClipboardRestoreFailed {
			s.setHistoryError("听写后未能恢复剪贴板")
			return relayRestoreFailed
		}
		return relaySentUnverified
	}
	if !result.Delivered {
		if p.capture != nil {
			s.finishVoiceOverlay(p.token, false)
		}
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
