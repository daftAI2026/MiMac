package main

import (
	"errors"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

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
	text       string
	source     dictationhistory.TranscriptSource
	recognizer string
}

func (s *shell) acceptDictationFinal(token bridge.SessionToken, press *historyPress, text string, source dictationhistory.TranscriptSource) {
	if s.publishDictationFinal(token, press, dictationFinal{text: text, source: source}) {
		s.keepFinalOnClipboard(press, text)
	}
}

// Claim on the host owner before invoking an adapter that might edit a field.
func (p *historyPress) claimFinal(token bridge.SessionToken) bool {
	if p == nil {
		return true
	}
	if p.token != token || p.finalClaimed {
		return false
	}
	p.finalClaimed = true
	return true
}

func (s *shell) publishDictationFinal(token bridge.SessionToken, press *historyPress, final dictationFinal) bool {
	if strings.TrimSpace(final.text) == "" || final.source == "" || !press.claimFinal(token) {
		return false
	}
	s.publishClaimedDictationFinal(token, press, final, true)
	return true
}

// An external IME claims the terminal before asking its adapter for the
// result because obtaining that receipt may require migrating an edit.
func (s *shell) publishClaimedDictationFinal(token bridge.SessionToken, press *historyPress, final dictationFinal, showCaption bool) {
	if showCaption {
		s.presentDictationFinal(token, final.text)
	}
	if press == nil || press.id == "" || !press.text || !s.preferencesState.value.KeepDictationText || s.historyTextEpoch != press.textEpoch {
		return
	}
	if press.saved {
		s.updateHistoryTranscript(press, final)
	} else {
		press.pendingFinal = final
	}
}

func (s *shell) keepFinalOnClipboard(press *historyPress, text string) {
	if s.shouldKeepFinalOnClipboard(press) {
		s.clipboardPress = nil
		if err := s.writeDictationClipboard(text); err != nil {
			s.setHistoryError("听写文字未能复制到剪贴板")
		}
	}
}

func (s *shell) shouldKeepFinalOnClipboard(press *historyPress) bool {
	return press != nil && s.clipboardPress == press && press.released.Load() && s.preferencesState.value.CopyDictationToClipboard
}

func (s *shell) finalTranscriptDelivery(deliver func(bridge.SessionToken, string, bool) (bool, error)) func(bridge.SessionToken, string) error {
	return func(token bridge.SessionToken, text string) error {
		press := s.clipboardPress
		keep := s.shouldKeepFinalOnClipboard(press) && press.token == token
		handled, err := deliver(token, text, keep)
		if handled && press != nil && s.clipboardPress == press && press.token == token {
			// The paste transaction already decided whether it still owned
			// the clipboard. A separate copy could overwrite a newer owner.
			s.clipboardPress = nil
		}
		return err
	}
}

// The route bound its input target when the final text arrived. Publish that
// result before attempting the write, even if the target has since disappeared.
func (s *shell) finishDictationOutput(token bridge.SessionToken, history *historyPress, c audiosession.Completion, deliver func(bridge.SessionToken, string) error) (dictationDelivery, error) {
	result := c.Transcript
	hasFinal := c.Err == nil && !c.CleanupFailed && result != nil && result.Token == token && strings.TrimSpace(result.Text) != ""
	if hasFinal {
		final := dictationFinal{text: result.Text, source: dictationhistory.TranscriptSourceProvider}
		if !s.publishDictationFinal(token, history, final) {
			return dictationNoDelivery, nil
		}
		defer s.keepFinalOnClipboard(history, result.Text)
	}
	s.storeHistoryCompletion(history, c)
	if !hasFinal || deliver == nil {
		return dictationNoDelivery, nil
	}
	err := deliver(token, result.Text)
	switch {
	case errors.Is(err, textoutput.ErrClipboardRestoreFailed):
		s.uninsertedDictation = ""
		s.setHistoryError("听写后未能恢复剪贴板")
		return dictationClipboardRestoreFailed, nil
	case errors.Is(err, textoutput.ErrSentUnverified):
		s.uninsertedDictation = ""
		return dictationSentUnverified, nil
	case errors.Is(err, textoutput.ErrNoInsertionTarget), errors.Is(err, textoutput.ErrSecureInput):
		s.uninsertedDictation = result.Text
		return dictationAvailableToCopy, nil
	case err != nil:
		if errors.Is(err, textoutput.ErrInsertionUnconfirmed) {
			s.uninsertedDictation = result.Text
		}
		s.outputNeedsPermission = errors.Is(err, textoutput.ErrPermissionDenied)
		s.voiceStartBlocked = directTextDeliveryPrompt(err)
		return dictationDeliveryFailed, err
	default:
		s.uninsertedDictation = ""
		return dictationInserted, nil
	}
}

// Only the current draining press may insert text. A terminal receipt still
// belongs to its original history until an explicit cancellation retires it.
// Taking the map entry once also prevents a duplicate receipt from saving it.
func (s *shell) finishAudioPress(host *audioSessionHost, current bridge.Snapshot, token bridge.SessionToken, c audiosession.Completion) (*historyPress, dictationDelivery, error) {
	var press *historyPress
	if value, ok := host.historyPresses.LoadAndDelete(token); ok {
		press = value.(*historyPress)
	}
	active := current.HasSession && current.Session.Token == token
	if !active && press == nil {
		if c.Recording != nil {
			clear(c.Recording.Samples)
			c.Recording.Samples = nil
		}
		return nil, dictationNoDelivery, nil
	}
	if press != nil && press.relay != nil {
		s.settleAudioRelay(press, c, s.audioPost)
		s.storeHistoryCompletion(press, c)
		return press, dictationNoDelivery, nil
	}
	var deliver func(bridge.SessionToken, string) error
	if active && current.Session.Phase == bridge.PhaseDraining && current.Session.Binding.Policy() == bridge.PolicyAudio {
		deliver = host.deliver
	}
	outcome, err := s.finishDictationOutput(token, press, c, deliver)
	return press, outcome, err
}

func (s *shell) writeDictationClipboard(text string) error {
	if s.clipboardWrite != nil {
		return s.clipboardWrite(text)
	}
	return mygo.Clipboard.Write(transfer.TextData(text))
}
