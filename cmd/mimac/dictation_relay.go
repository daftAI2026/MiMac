// [INPUT] 外部输入法回执与备用定稿
// [OUTPUT] 按下时剪贴板保护、单次交付、取回回执与只读历史回填
// [POS] 宿主的输入法会话结算。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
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
	relayHistoryObserved relayDeliveryOutcome = "history-observed"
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
		r.current = func() bool { return s.relayPress == p && s.desktopAllowed(p) }
		r.recoverySink = s.ownedDictationDelivery(r, captureRecoveryDictationTarget)
		r.draft = func(confirmed, tentative string) {
			if !p.released.Load() {
				// A slot edit has already passed the bound context guard.
				feed.allowLocal(p.observed, p.token, true)
				feed.publishNativeDraft(p.observed, p.token, confirmed, tentative)
			}
		}
		feed.allowLocal(p.observed, p.token, !r.frozen)
		if reader != nil && !r.frozen {
			reader.SetEligible(true)
		}
		r.revokeDraft = func() {
			feed.allowLocal(p.observed, p.token, false)
			if reader != nil {
				reader.Stop(applecaptions.Disabled)
			}
		}
		return
	}
	p.middleSession()
	feed.requireRelayFocus(p.token)
	p.relay = textoutput.ObserveDictationRelay(p.released.Load, func(draft string) {
		if !p.released.Load() {
			if projection, ok := p.middle.Receive(dictation.Event{Token: p.token, Kind: dictation.EventDraft, Text: draft}); ok {
				feed.publishNative(p.observed, p.token, projection.Draft)
			}
		}
	}, func(safe bool) {
		safe = safe && !p.released.Load()
		feed.allowLocal(p.observed, p.token, safe)
		if reader != nil && p.observed.Err() == nil {
			reader.SetEligible(safe)
		}
	}, s.imeRelayOptions(p.toolID))
}

// Freeze the experiment and tool at the same press that starts observation.
func (s *shell) imeRelayOptions(toolID string) textoutput.DictationRelayOptions {
	if s.preferencesState.loadFailed || !s.preferencesState.value.ExperimentalIMECapture {
		return textoutput.DictationRelayOptions{}
	}
	return textoutput.DictationRelayOptions{ClearStaleMarkedText: toolID == wetypeVoiceToolID, RecoverAcrossEditors: toolID == "voice-doubao"}
}

func (s *shell) settleAudioRelay(p *historyPress, c audiosession.Completion, post func(func())) {
	if !p.released.Load() {
		p.middleSession().ObserveCapture(dictation.CaptureSnapshot{Token: p.token, Kind: dictation.CaptureCanceled})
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
	if p.capture != nil || p.source.system != nil && p.source.connection != nil {
		// Reuse the source runtime's receiver-loss classification. It may
		// finish a healthy recording even when the target switched input UID.
		receiverStopped = retainSourceAfterReceiverLoss(c.Err)
	}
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
	middle := p.middleSession()
	capture := dictation.CaptureSnapshot{Token: p.token, Kind: dictation.CaptureReleased}
	fallbackContext, transcribe := s.automaticDictationFallback()
	if fallbackContext != nil && eligible && pcm != nil && pcm.Token == p.token && pcm.SampleRate == 16000 && hasRetainedInterruptedRecording(pcm) {
		capture.SampleRate, capture.Complete = pcm.SampleRate, true
		capture.PCM = append([]int16(nil), pcm.Samples...)
	}
	gate := s.dictationRecoveryGate()
	if post == nil {
		post = mygo.RunOnMain
	}
	go func() {
		timer := time.NewTimer(dictationCommitWindow)
		defer timer.Stop()
		deadline := false
		select {
		case <-p.relay.Done():
		case <-timer.C:
			deadline = true
			if p.capture != nil {
				p.capture.stop(true)
			} else {
				p.relay.Stop()
			}
			<-p.relay.Done()
		}
		original := ""
		if eligible && p.capture != nil {
			original = observeIMECaptureOriginal(p, timer.C, deadline)
		}
		var final dictationFinal
		var err error
		// A confirmed original commit wins even after a keyboard receiver loss.
		keyboardIME := p.source.system != nil && p.source.connection != nil && p.capture == nil
		var evidence textoutput.DictationEditorEvidence
		if p.capture == nil && eligible && (!receiverStopped || keyboardIME) {
			evidence = p.relay.Evidence()
		}
		if keyboardIME && evidence == textoutput.DictationEditorCommitted {
			receiverStopped = false
		}
		if original == "" && (receiverStopped || (eligible && p.capture != nil && p.capture.needsRecovery()) ||
			(p.capture == nil && eligible && evidence == textoutput.DictationEditorNoCommit)) {
			middle.Receive(dictation.Event{Token: p.token, Kind: dictation.EventStopped})
		}
		attempted := original == "" && fallbackContext != nil && fallbackContext.Err() == nil && capture.Complete && middle.NeedsRecovery()
		if attempted {
			ctx, cancel := context.WithTimeout(fallbackContext, 30*time.Second)
			recovered, recoveryErr := middle.Recover(ctx, func() dictation.CaptureSnapshot { return capture }, recordedRecognitionPlugin(gate, transcribe))
			cancel()
			err = recoveryErr
			if err == nil {
				final = dictationFinal{text: recovered.Text, source: dictationhistory.TranscriptSourceFallback,
					recognizer: recovered.Recognizer, pluginID: recovered.PluginID, suffixAnchor: recovered.SuffixAnchor}
			}
		}
		clear(capture.PCM)
		post(func() {
			defer p.relay.Close()
			// A native commit can arrive while the fallback is running.
			// Reconcile on the owner before cancellation and before delivery.
			if attempted && p.capture != nil && !s.closing && s.relayPress == p {
				original = readIMECaptureOriginal(p)
			}
			if p.cancel != nil {
				p.cancel()
			}
			if s.historyObserved == p {
				s.historyObserved = nil
			}
			if !s.closing {
				if attempted && fallbackContext.Err() != nil {
					final, err = dictationFinal{}, fallbackContext.Err()
				}
				if p.capture != nil && eligible {
					p.capture.originalCommit = original
					p.capture.traceSealed()
					if original == "" && s.relayPress == p && s.desktopAllowed(p) && p.capture.needsRecovery() && strings.TrimSpace(final.text) == "" {
						if fallbackContext == nil || fallbackContext.Err() != nil {
							s.setHistoryError("输入法接收槽未收到完整定稿，自动备用转写已关闭")
						} else if attempted {
							s.setHistoryError("输入法接收槽未收到完整定稿，备用转写未返回文字")
						} else {
							s.setHistoryError("输入法接收槽未收到完整定稿，本轮没有可转写的完整录音")
						}
					}
				}
				if attempted {
					traceAudioSession(p.token.Device().Generation(), 0, p.token.ID(), "dictation_relay_transcription", err)
				}
				allow := eligible && !(keyboardIME && evidence == textoutput.DictationEditorUnobserved && final.text != "")
				unobserved := eligible && p.capture == nil && (!receiverStopped || keyboardIME) && evidence == textoutput.DictationEditorUnobserved
				outcome := s.settleRelayHistory(p, final, allow, receiverStopped, unobserved)
				if s.desktopAllowed(p) && receiverStopped && outcome == relayEmpty && err != nil {
					s.offerInterruptedDictationRetry(p, err)
				}
			}
		})
	}()
}

func observeIMECaptureOriginal(p *historyPress, timer <-chan time.Time, deadline bool) string {
	r := p.capture
	observer, ok := r.target.(imeOriginalCommitObserver)
	if !ok || !observer.CanObserveOriginalCommit() || !p.awaitingCommit.Load() {
		return ""
	}
	var canceled <-chan struct{}
	if p.observed != nil {
		canceled = p.observed.Done()
	}
	// Losing the panel can hand the original editor a pending IME commit.
	// Keep the original observation open until the existing settlement cutoff.
	if r.interrupted && !deadline {
		select {
		case <-canceled:
			return ""
		case <-timer:
		}
	}
	result := make(chan string, 1)
	r.owner(func() { result <- readIMECaptureOriginal(p) })
	select {
	case <-canceled:
		return ""
	case text := <-result:
		return text
	}
}

func readIMECaptureOriginal(p *historyPress) string {
	r := p.capture
	// Receiver loss deliberately suppresses the second toggle tap. The
	// original editor may still prove a native commit after the source EOF.
	interruptedKeyboard := p.source.system != nil && p.source.connection != nil &&
		r.interrupted && r.sourceEOF && p.released.Load() && r.finishState == imeFinishPending
	observer, ok := r.target.(imeOriginalCommitObserver)
	if !ok || !p.awaitingCommit.Load() || (p.observed != nil && p.observed.Err() != nil) ||
		(r.current != nil && !r.current()) || (!interruptedKeyboard && r.finishState != imeFinishSubmitted) || !r.valid() {
		return ""
	}
	return observer.ObserveOriginalCommit()
}

func (s *shell) completeAudioRelay(p *historyPress, final dictationFinal, allowDelivery, receiverStopped bool) relayDeliveryOutcome {
	return s.settleRelayHistory(p, final, allowDelivery, receiverStopped, false)
}

func (s *shell) settleRelayHistory(p *historyPress, final dictationFinal, allowDelivery, receiverStopped, unobserved bool) (outcome relayDeliveryOutcome) {
	var receipt textoutput.DictationRelayResult
	defer func() {
		traceDictationRelayDelivery(p.token, outcome, receipt.Delivery, receipt.Diagnostic, receipt.Suffix)
	}()
	current := s.relayPress == p && s.desktopAllowed(p)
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
		state := s.coordinator.core.SnapshotForDevice(p.token.Device().ID())
		current = state.Connected && state.Generation == p.token.Device().Generation() &&
			(!state.HasSession || state.Session.Token == p.token) &&
			s.currentVoiceTool == p.toolID && s.liveAudio.toolID == p.toolID
	}
	delivery := textoutput.DictationRelayDelivery{
		Allowed: current && allowDelivery, KeepClipboard: current && s.shouldKeepFinalOnClipboard(p),
		ReceiverStopped: receiverStopped,
	}
	// Native slot text is resolved inside settle, even with no fallback.
	if (p.capture != nil || final.text != "") && p.clipboardGuard != nil {
		delivery.Recovery = p.clipboardGuard.Recovery()
		if !delivery.Recovery.Unchanged() {
			delivery.Allowed, delivery.KeepClipboard = false, false
			if s.clipboardPress == p {
				s.clipboardPress = nil
			}
		}
	}
	var accepted bool
	if p.capture != nil {
		receipt, accepted = p.capture.settle(final.text, final.suffixAnchor, delivery)
	} else {
		// A compatibility observer may need to reconcile its receipt with
		// editor evidence before the workflow can publish the text.
		_, accepted = p.middleSession().Settle(context.Background(), dictation.OwnedText{
			Token: p.token, Text: final.text, OwnedByMiMac: final.text != "", AllowFinalFocus: delivery.Allowed,
		}, dictation.DeliveryFunc(func(_ context.Context, request dictation.OwnedText) dictation.DeliveryResult {
			receipt = p.relay.Settle(request.Text, delivery)
			return dictation.DeliveryResult{Status: dictation.DeliveryStatus(receipt.Delivery), ClipboardHandled: receipt.ClipboardHandled}
		}))
	}
	if !accepted {
		return relaySuperseded
	}
	// Capture before compatibility defaults. An empty slot or missing sink
	// is not a blocked direct write. A verified native commit wins over fallback.
	// Observed on a capture slot refers to the slot itself. Only a readback
	// from the original editor confirms a native commit there.
	originalObserved := receipt.Observed
	if p.capture != nil {
		originalObserved = p.capture.originalCommit != ""
	}
	if !originalObserved {
		var o dictationhistory.Outcome
		switch {
		case receipt.Delivery == textoutput.DeliverySentUnverified || receipt.Delivery == textoutput.DeliveryClipboardRestoreFailed:
			o.Delivery = string(receipt.Delivery)
		case unobserved || receipt.HistoryOnly:
			o.Delivery = dictationhistory.DeliveryIMEUnobserved
		case p.capture == nil && !delivery.Allowed && final.text != "" && !receipt.Delivered && receipt.Text != "":
			o.Delivery = dictationhistory.DeliveryAvailable
		}
		defer s.recordHistoryOutcome(p, o)
	}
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
	if p.capture != nil && p.capture.originalCommit == "" && result.Observed {
		final = dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceIMECapture, pluginID: "ime-capture"}
	} else if result.Observed {
		final = dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceObservedEditor, pluginID: "external-ime-observer"}
	}
	final.text = result.Text
	if p.capture == nil && result.HistoryOnly && result.Observed {
		s.publishClaimedDictationFinal(p.token, p, final, false)
		if current {
			s.finishVoiceOverlay(p.token, false)
		}
		return relayHistoryObserved
	}
	if p.capture != nil {
		s.publishClaimedDictationFinal(p.token, p, final, current)
	} else {
		s.publishClaimedDictationFinal(p.token, p, final, current && p.toolID != "voice-doubao")
	}
	if !current || !s.desktopAllowed(p) {
		return relaySuperseded
	}
	if (p.capture == nil && allowDelivery) || result.Delivered {
		s.keepFinalOnClipboard(p, final.text)
	}
	if result.Delivery == textoutput.DeliverySentUnverified || result.Delivery == textoutput.DeliveryClipboardRestoreFailed {
		s.finishVoiceOverlay(p.token, false)
		s.rememberDictationCopy(p.token, "", dictationNoDelivery)
		if result.Suffix == textoutput.SuffixDeliveryUnconfirmed {
			s.rememberDictationCopy(p.token, result.Text, dictationSentUnverified)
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
		s.rememberDictationCopy(p.token, result.Text, dictationNoDelivery)
		return relayAvailableToCopy
	}
	s.finishVoiceOverlay(p.token, false)
	s.rememberDictationCopy(p.token, "", dictationNoDelivery)
	if s.voiceStartBlocked == interruptedRecordingAvailable {
		s.voiceStartBlocked = ""
	}
	return relayDelivered
}
