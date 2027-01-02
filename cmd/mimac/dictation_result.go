// [INPUT] Owned ASR final results, history state and a delivery sink.
// [OUTPUT] One automatic settlement and a separate user action for unsent direct text.
// [POS] Host final transcript settlement.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"mimac.local/mimac/internal/adapters/keyboard"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/dictationhistory"
)

const dictationDeliveryNoticeDuration = 3 * time.Second

type dictationDeliveryNotice struct {
	token   bridge.SessionToken
	message string
	timer   *time.Timer
}

// Core admission, including deferred admission, ends the previous press's
// authority even if the new gesture ends before promotion. The original
// middle session and history epochs remain valid for a queued final.
func (s *shell) revokeVoiceDesktop() {
	// A new press retires the prior insertion action even if no new final arrives.
	s.uninsertedReceipt.canInsert = false
	if p := s.desktopPress; p != nil {
		p.revoked.Store(true)
		if p.stopPolish != nil {
			p.stopPolish()
		}
		if s.clipboardPress == p {
			s.clipboardPress = nil
		}
		if n := s.dictationDeliveryNotice; n != nil && n.token == p.token {
			s.clearDictationDeliveryNotice()
		}
		if s.voiceOverlay.captionToken == p.token {
			s.endVoiceInterim()
			s.clearVoiceCaptionState()
		}
	}
	s.supersedeInterruptedDictation()
}

// Called on the host thread. The native writer repeats this check at the
// clipboard and event boundaries. Losing a route never authorizes a retry.
func (s *shell) desktopAllowed(p *historyPress) bool {
	if s.closing {
		return false
	}
	if p == nil {
		return true
	}
	if p.revoked.Load() || s.desktopPress != nil && s.desktopPress != p {
		return false
	}
	if p.host != nil && !s.pressSourceCurrent(p) {
		p.revoked.Store(true)
		return false
	}
	return true
}

func (s *shell) pressSourceCurrent(p *historyPress) bool {
	h, src, d := p.host, p.source, p.token.Device()
	if s.audioSession != h || (src.system != nil || src.connection != nil || src.owner.Generation() != 0) && src.owner != d {
		return false
	}
	if src.system == nil && src.connection == nil {
		return h.owner == src.owner && h.connection == nil
	}
	if p.toolID != s.currentVoiceTool || s.liveAudio.toolID != p.toolID || h.toolID != "" && h.toolID != p.toolID {
		return false
	}
	if m := src.system; m != nil {
		// A released IME may settle after Core has retired the physical slot.
		// Only the original, still-current observer retains that desktop grant.
		settling := m.compat != nil && src.connection == m.compat && s.desktopPress == p && s.relayPress == p && p.awaitingCommit.Load() && s.keyboardInput.token.ID() == 0
		return h.system == m && s.liveAudio.system == m && m.device == d && m.identity == src.identity &&
			(d.ID() != keyboard.ProfileID || s.keyboardInput.device == d && (s.keyboardInput.token == p.token || settling))
	}
	return !s.liveAudio.retiring && h.owner == src.owner && s.remoteVoiceDeviceMatches(d) &&
		h.connection == src.connection && s.liveAudio.connection == src.connection &&
		h.identity == src.identity && s.liveAudio.identity == src.identity
}

func (s *shell) clearDictationDeliveryNotice() {
	if notice := s.dictationDeliveryNotice; notice != nil {
		if notice.timer != nil {
			notice.timer.Stop()
		}
		s.dictationDeliveryNotice = nil
	}
}

func (s *shell) showDictationDeliveryNotice(token bridge.SessionToken, message string) {
	s.clearDictationDeliveryNotice()
	notice := &dictationDeliveryNotice{token: token, message: message}
	s.dictationDeliveryNotice = notice
	if s.window == nil && s.tray == nil {
		return
	}
	notice.timer = time.AfterFunc(dictationDeliveryNoticeDuration, func() {
		mygo.RunOnMain(func() {
			if !s.closing && s.dictationDeliveryNotice == notice {
				s.clearDictationDeliveryNotice()
				s.invalidateDeviceView()
			}
		})
	})
}

// The notice may expire while the current copy slot still exists. Keep only
// the issuing press and disposition alongside that slot, never a second text.
type dictationCopyReceipt struct {
	token     bridge.SessionToken
	delivery  dictationDelivery
	canInsert bool
}

func (s *shell) rememberDictationCopy(token bridge.SessionToken, text string, delivery dictationDelivery) {
	s.uninsertedDictation = text
	s.uninsertedReceipt = dictationCopyReceipt{token: token, delivery: delivery}
	if text == "" {
		s.uninsertedReceipt = dictationCopyReceipt{}
	}
}

func (s *shell) copyUninsertedDictation() {
	receipt, text := s.uninsertedReceipt, s.uninsertedDictation
	if text != "" && s.writeDictationClipboard(text) == nil && receipt == s.uninsertedReceipt && text == s.uninsertedDictation {
		s.rememberDictationCopy(bridge.SessionToken{}, "", dictationNoDelivery)
		s.clearDictationDeliveryNotice()
		s.invalidateDeviceView()
	}
}

// An output receipt describes the write only. The Core still owns the
// lifetime of the press, and successful recognition can precede any write.
type dictationDelivery uint8

const (
	dictationNoDelivery dictationDelivery = iota
	dictationInserted
	dictationAvailableToCopy
	dictationSentUnverified
	dictationClipboardRestoreFailed
	dictationDeliveryFailed
)

// A settled final keeps its transcript provenance separate from the tool
// selected for the press. Only the matching press can claim the live final.
type dictationFinal struct {
	text         string
	source       dictationhistory.TranscriptSource
	recognizer   string
	pluginID     string
	suffixAnchor string
}

func (s *shell) acceptDictationFinal(token bridge.SessionToken, press *historyPress, text string, source dictationhistory.TranscriptSource) {
	if s.publishDictationFinal(token, press, dictationFinal{text: text, source: source}) {
		s.keepFinalOnClipboard(press, text)
	}
}

func (s *shell) publishDictationFinal(token bridge.SessionToken, press *historyPress, final dictationFinal) bool {
	if strings.TrimSpace(final.text) == "" || final.source == "" {
		return false
	}
	if final.pluginID == "" {
		if final.source == dictationhistory.TranscriptSourceObservedEditor {
			final.pluginID = "external-ime-observer"
		} else if press != nil {
			final.pluginID = press.toolID
		}
	}
	if press == nil {
		press = &historyPress{token: token}
	}
	middle := press.middleSession()
	if _, accepted := middle.Receive(recognitionEvent(token, final)); !accepted {
		return false
	}
	_, accepted := middle.Settle(context.Background(), dictation.OwnedText{Token: token, Text: final.text}, nil)
	if accepted {
		s.publishClaimedDictationFinal(token, press, final, true)
	}
	return accepted
}

func (s *shell) publishClaimedDictationFinal(token bridge.SessionToken, press *historyPress, final dictationFinal, showCaption bool) {
	press.middleSession().PublishFinal(recognitionEvent(token, final), func(event dictation.Event) {
		if showCaption && s.desktopAllowed(press) {
			s.presentDictationFinal(event.Token, event.Text)
		}
		if press.id == "" || !press.text || !s.preferencesState.value.KeepDictationText || s.historyTextEpoch != press.textEpoch {
			return
		}
		settled := dictationFinal{text: event.Text, source: dictationhistory.TranscriptSource(event.Source),
			recognizer: event.Recognizer, pluginID: event.PluginID}
		if press.saved {
			s.updateHistoryTranscript(press, settled)
		} else {
			press.pendingFinal = settled
		}
	})
}

// Automatic copies share the press-time pasteboard generation. Explicit
// menu copies are user actions and do not reuse the automatic grant.
func (s *shell) keepFinalOnClipboard(press *historyPress, text string) string {
	if !s.shouldKeepFinalOnClipboard(press) {
		return "none"
	}
	var err error
	switch {
	case s.clipboardWrite != nil:
		err = s.clipboardWrite(text)
	case press.clipboardGuard != nil:
		err = press.clipboardGuard.Copy(text)
	default:
		err = textoutput.ErrSecureInput
	}
	if s.clipboardPress == press {
		s.clipboardPress = nil
	}
	switch {
	case err == nil:
		return "retained"
	case errors.Is(err, textoutput.ErrClipboardChanged):
		return "changed"
	case errors.Is(err, textoutput.ErrProtectionUnknown), errors.Is(err, textoutput.ErrSecureInput), errors.Is(err, textoutput.ErrPermissionDenied), errors.Is(err, textoutput.ErrTargetChanged):
		return "blocked"
	default:
		if s.desktopAllowed(press) {
			s.setHistoryError("听写文字未能复制到剪贴板")
		}
		return "failed"
	}
}

func (s *shell) shouldKeepFinalOnClipboard(press *historyPress) bool {
	return press != nil && s.desktopAllowed(press) && s.clipboardPress == press && press.released.Load() && s.preferencesState.value.CopyDictationToClipboard
}

func (s *shell) finalTranscriptDelivery(deliver func(bridge.SessionToken, string, directFinalOptions) (bool, error)) func(bridge.SessionToken, string) (bool, error) {
	return func(token bridge.SessionToken, text string) (bool, error) {
		press := s.desktopPress
		var options directFinalOptions
		if press != nil {
			if press.token != token || !s.desktopAllowed(press) {
				return false, context.Canceled
			}
			options = directFinalOptions{keep: s.shouldKeepFinalOnClipboard(press), guard: press.clipboardGuard, diagnostic: &press.finalDiagnostic, timing: &press.finalTargetTiming}
		}
		handled, err := deliver(token, text, options)
		if handled && press != nil && s.clipboardPress == press && press.token == token {
			// The paste transaction already decided whether it still owned
			// the clipboard. A separate copy could overwrite a newer owner.
			s.clipboardPress = nil
		}
		return handled, err
	}
}

// BlockedBeforeSend is also the adapter default for unknown errors. Only
// persist a block when a known pre-send boundary actually rejected the write.
func directHistoryOutcome(r dictation.DeliveryResult, attempted bool) dictationhistory.Outcome {
	var o dictationhistory.Outcome
	if errors.Is(r.Err, textoutput.ErrAlreadySubmitted) {
		return o
	}
	switch r.Status {
	case dictation.AvailableToCopy:
		if !attempted {
			o.Delivery = dictationhistory.DeliveryAvailable
		}
	case dictation.SentUnverified, dictation.ClipboardRestoreFailed:
		if attempted {
			o.Delivery = string(r.Status)
		}
	case dictation.BlockedBeforeSend:
		diagnostic := textoutput.DeliveryDiagnostics(r.Err)
		if !attempted || errors.Is(r.Err, context.Canceled) || diagnostic.Sent {
			return o
		}
		if errors.Is(r.Err, textoutput.ErrSelectionChanged) {
			// The adapter also rejects an unreadable range. Missing evidence
			// cannot tell the user that their selection actually moved.
			o.Delivery = dictationhistory.DeliveryBlocked
			if diagnostic.Reason != "missing_selection" && (diagnostic.Reason != "marker_changed" || diagnostic.RetryReadResult == "changed") {
				o.Detail = dictationhistory.DetailSelectionChanged
			}
			return o
		}
		if diagnostic.PasteRejectedBeforeSend() {
			return dictationhistory.Outcome{Delivery: dictationhistory.DeliveryBlocked}
		}
		for _, cause := range []error{errDirectFocusUnavailable, textoutput.ErrNoInsertionTarget, textoutput.ErrSecureInput,
			textoutput.ErrPermissionDenied, textoutput.ErrTargetChanged, textoutput.ErrProtectionUnknown, textoutput.ErrNotEditable,
			textoutput.ErrNoFrontmostApp, textoutput.ErrNoFocusedElement, textoutput.ErrUnsupportedTarget,
			textoutput.ErrClipboardSnapshotUnavailable, textoutput.ErrClipboardUnavailable, textoutput.ErrClipboardChanged} {
			if errors.Is(r.Err, cause) {
				o.Delivery = dictationhistory.DeliveryBlocked
				break
			}
		}
	}
	return o
}

// The route bound its input target when the final text arrived. Publish that
// result before attempting the write, even if the target has since disappeared.
func (s *shell) finishDictationOutput(token bridge.SessionToken, history *historyPress, c audiosession.Completion, deliver func(bridge.SessionToken, string) (bool, error)) (dictationDelivery, error) {
	return s.finishDictationOutputWithTrace(token, history, c, deliver, traceDictationOutputDelivery)
}

func (s *shell) finishDictationOutputWithTrace(
	token bridge.SessionToken,
	history *historyPress,
	c audiosession.Completion,
	deliver func(bridge.SessionToken, string) (bool, error),
	trace func(bridge.SessionToken, dictationOutputTrace),
) (dictationDelivery, error) {
	var recoveryCopy string
	disposition := "none"
	menu := false
	recordTrace := func(result dictationOutputTraceResult, receipt dictation.DeliveryResult, attempted bool) {
		if trace != nil {
			diagnostic := textoutput.DeliveryDiagnostics(receipt.Err)
			var timing directTargetTiming
			if history != nil && attempted {
				timing = history.finalTargetTiming
				if receipt.Err == nil {
					diagnostic = history.finalDiagnostic
				}
				if history.clipboardGuard != nil && disposition == "none" {
					disposition = history.clipboardGuard.Disposition()
				}
			}
			trace(token, dictationOutputTrace{
				result: result, status: receipt.Status, attempted: attempted,
				clipboardHandled: receipt.ClipboardHandled, errorCode: dictationOutputErrorCode(receipt.Err),
				diagnostic: diagnostic, targetTiming: timing, recoveryCopy: recoveryCopy, menuAvailable: menu, clipboardDisposition: disposition,
			})
		}
	}
	result := c.Transcript
	hasFinal := c.Err == nil && !c.CleanupFailed && result != nil && result.Token == token && strings.TrimSpace(result.Text) != ""
	if !hasFinal {
		if notice := s.dictationDeliveryNotice; notice != nil && notice.token == token && s.desktopAllowed(history) && errors.Is(c.Err, context.Canceled) {
			s.clearDictationDeliveryNotice()
		}
		if history != nil && history.direct && (c.Err != nil || c.CleanupFailed) {
			history.middleSession().Receive(dictation.Event{Token: token, Kind: dictation.EventFailed, Err: c.Err})
		}
		s.storeHistoryCompletion(history, c)
		recordTrace(dictationOutputTraceNoFinal, dictation.DeliveryResult{}, false)
		return dictationNoDelivery, nil
	}
	final := dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceProvider}
	if history != nil {
		final.pluginID, final.recognizer = history.pluginID, history.recognizer
		if final.pluginID == "" {
			final.pluginID = history.toolID
		}
	}
	if history == nil {
		history = &historyPress{token: token}
	}
	middle := history.middleSession()
	event := recognitionEvent(token, final)
	if _, accepted := middle.Receive(event); !accepted {
		discardHistoryRecording(c.Recording)
		recordTrace(dictationOutputTraceNotClaimed, dictation.DeliveryResult{}, false)
		return dictationNoDelivery, nil
	}
	if !s.desktopAllowed(history) {
		deliver = nil
	}
	attempted := false
	receipt, accepted := middle.Settle(context.Background(), dictation.OwnedText{
		Token: event.Token, Text: event.Text, OwnedByMiMac: true, AllowFinalFocus: deliver != nil,
	}, dictation.DeliveryFunc(func(_ context.Context, req dictation.OwnedText) dictation.DeliveryResult {
		s.publishClaimedDictationFinal(req.Token, history, final, true)
		s.storeHistoryCompletion(history, c)
		if deliver == nil || !s.desktopAllowed(history) {
			return dictation.DeliveryResult{Status: dictation.AvailableToCopy}
		}
		attempted = true
		clipboardHandled, err := deliver(req.Token, req.Text)
		return deliveryResult(clipboardHandled, err)
	}))
	if !accepted {
		discardHistoryRecording(c.Recording)
		recordTrace(dictationOutputTraceNotClaimed, dictation.DeliveryResult{}, false)
		return dictationNoDelivery, nil
	}
	evidence := directHistoryOutcome(receipt, attempted)
	if history.token == token && history.saved {
		s.recordHistoryOutcome(history, evidence)
	}
	if !s.desktopAllowed(history) {
		recordTrace(dictationOutputTraceSuperseded, receipt, attempted)
		return dictationNoDelivery, nil
	}
	if deliver == nil {
		disposition = s.keepFinalOnClipboard(history, final.text)
		recordTrace(dictationOutputTraceAvailableToCopy, receipt, false)
		return dictationNoDelivery, nil
	}
	err := receipt.Err
	// A consumed target cannot provide a new receipt. Keep the first
	// outcome (or a later press's prompt) intact, including permission UI.
	if errors.Is(err, textoutput.ErrAlreadySubmitted) {
		recordTrace(dictationOutputTraceNotClaimed, receipt, true)
		return dictationNoDelivery, err
	}
	s.clearDictationDeliveryNotice()
	if errors.Is(err, context.Canceled) && receipt.Status == dictation.BlockedBeforeSend {
		if s.clipboardPress == history {
			s.clipboardPress = nil
		}
		recordTrace(dictationOutputTraceFailed, receipt, true)
		return dictationNoDelivery, nil
	}
	if receipt.ClipboardHandled {
		if s.clipboardPress == history {
			s.clipboardPress = nil
		}
		if history.clipboardGuard != nil {
			disposition = history.clipboardGuard.Disposition()
		}
	}
	s.outputNeedsPermission = errors.Is(err, textoutput.ErrPermissionDenied)
	var outcome dictationDelivery
	switch {
	case errors.Is(err, textoutput.ErrClipboardRestoreFailed):
		s.setHistoryError("听写后未能恢复剪贴板")
		outcome = dictationClipboardRestoreFailed
	case receipt.Status == dictation.SentUnverified:
		s.showDictationDeliveryNotice(token, "已发送，请先核对原窗口")
		outcome = dictationSentUnverified
	case errors.Is(err, errDirectFocusUnavailable), errors.Is(err, textoutput.ErrSelectionChanged), errors.Is(err, textoutput.ErrNoInsertionTarget), errors.Is(err, textoutput.ErrSecureInput):
		message := "本次未写入，可从菜单栏复制"
		// A failed capture has no paste lease. Honor an opt-in for this
		// released press only, without replacing any subsequent user copy.
		if errors.Is(err, errDirectFocusUnavailable) && !receipt.ClipboardHandled && !s.outputNeedsPermission &&
			!errors.Is(err, textoutput.ErrSecureInput) && !errors.Is(err, textoutput.ErrProtectionUnknown) &&
			history.token == token && s.shouldKeepFinalOnClipboard(history) {
			disposition = s.keepFinalOnClipboard(history, result.Text)
			recoveryCopy = disposition
			if disposition == "retained" {
				recoveryCopy = "copied"
			}
		}
		if disposition == "retained" {
			message = "本次未写入，已复制到剪贴板"
		}
		s.showDictationDeliveryNotice(token, message)
		outcome = dictationAvailableToCopy
	case err != nil:
		s.showDictationDeliveryNotice(token, "本次未写入，可从菜单栏复制")
		outcome = dictationDeliveryFailed
	default:
		s.rememberDictationCopy(bridge.SessionToken{}, "", dictationNoDelivery)
		outcome = dictationInserted
		if !receipt.ClipboardHandled {
			disposition = s.keepFinalOnClipboard(history, final.text)
		}
	}
	if outcome != dictationInserted {
		kind := outcome
		if evidence.Delivery == dictationhistory.DeliveryBlocked {
			kind = dictationAvailableToCopy
		}
		s.rememberDictationCopy(token, result.Text, kind)
		// An unknown error can also have a blocked status. Offer insertion only
		// after positive proof of a pre-send selection or editor rejection.
		s.uninsertedReceipt.canInsert = history.direct && evidence.Delivery == dictationhistory.DeliveryBlocked &&
			(errors.Is(err, textoutput.ErrSelectionChanged) || errors.Is(err, textoutput.ErrFocusedElementChanged)) &&
			!errors.Is(err, textoutput.ErrSecureInput) && !errors.Is(err, textoutput.ErrProtectionUnknown) && !errors.Is(err, textoutput.ErrPermissionDenied)
		if s.clipboardPress == history {
			s.clipboardPress = nil
		}
	}
	menu = outcome != dictationInserted
	recordTrace(dictationOutputTraceForOutcome(outcome), receipt, true)
	if outcome == dictationDeliveryFailed {
		return outcome, err
	}
	return outcome, nil
}

// Only the current draining press may insert text. A terminal receipt still
// belongs to its original history until an explicit cancellation retires it.
// Taking the map entry once also prevents a duplicate receipt from saving it.
func (s *shell) finishAudioPress(host *audioSessionHost, current bridge.Snapshot, token bridge.SessionToken, c audiosession.Completion) (*historyPress, dictationDelivery, error) {
	return s.finishAudioPressWithDrain(host, current, token, c, nil)
}

func (s *shell) finishAudioPressWithDrain(host *audioSessionHost, current bridge.Snapshot, token bridge.SessionToken, c audiosession.Completion, writeDrain func()) (*historyPress, dictationDelivery, error) {
	// Keep the completion record ahead of the delivery record, but do
	// neither file write between binding the target and attempting delivery.
	trace := traceDictationOutputDelivery
	if writeDrain != nil {
		defer func() {
			if writeDrain != nil {
				writeDrain()
			} // no settlement callback
		}()
		trace = func(t bridge.SessionToken, receipt dictationOutputTrace) {
			writeDrain()
			writeDrain = nil
			traceDictationOutputDelivery(t, receipt)
		}
	}
	var press *historyPress
	if value, ok := host.historyPresses.LoadAndDelete(token); ok {
		press = value.(*historyPress)
		if press.stopPolish != nil {
			press.stopPolish()
		}
	}
	active := current.HasSession && current.Session.Token == token
	if !active && press == nil {
		discardHistoryRecording(c.Recording)
		return nil, dictationNoDelivery, nil
	}
	if press != nil && !active {
		press.revoked.Store(true)
	}
	if press != nil && press.relay != nil {
		s.settleAudioRelay(press, c, s.audioPost)
		s.storeHistoryCompletion(press, c)
		return press, dictationNoDelivery, nil
	}
	var deliver func(bridge.SessionToken, string) (bool, error)
	if active && current.Session.Phase == bridge.PhaseDraining && current.Session.Binding.Policy() == bridge.PolicyAudio {
		if plan, ok := host.planFor(token); ok {
			if plan.press == current.Session.Press && plan.binding.Policy() == bridge.PolicyAudio {
				deliver = plan.deliver
				if plan.pipeline != nil && deliver != nil {
					cleaned, status, changed := s.cleanupDirectFinal(host, plan, token, press, c)
					if status != "" {
						c = cleaned
						defer traceCleanup(token, plan, status, changed)
					}
				}
			}
		} else if host.runtime == nil {
			deliver = host.deliver
		}
	}
	outcome, err := s.finishDictationOutputWithTrace(token, press, c, deliver, trace)
	return press, outcome, err
}

func (s *shell) writeDictationClipboard(text string) error {
	if s.clipboardWrite != nil {
		return s.clipboardWrite(text)
	}
	return mygo.Clipboard.Write(transfer.TextData(text))
}
