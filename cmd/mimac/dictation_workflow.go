// [INPUT] 原框观测和完整句
// [OUTPUT] 交付前原框未写入复核与取回路径
// [POS] 接收槽与文本投递的交接。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"

	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/dictationhistory"
)

func (p *historyPress) middleSession() *dictation.MiddleLayerSession {
	if p.capture != nil {
		return p.capture.middle
	}
	if p.middle == nil {
		p.middle = dictation.NewSession(p.token)
	}
	return p.middle
}

func deliveryResult(handled bool, err error) dictation.DeliveryResult {
	return dictation.DeliveryResult{
		Status:           dictation.DeliveryStatus(textoutput.DictationDeliveryStatus(err)),
		ClipboardHandled: handled, Err: err,
	}
}

type finalDictationTarget interface {
	InsertFinal(string, bool) (bool, error)
	Close() error
}

func captureRecoveryDictationTarget() (finalDictationTarget, error) {
	return textoutput.CaptureOwnedDeliveryTarget()
}

// Bind Layer 4 after the panel has returned the keyboard to the original
// field. Layer 4 rechecks its own focus and selection at the actual write.
func (s *shell) ownedDictationDelivery(r *imeCaptureRelay, capture func() (finalDictationTarget, error)) dictation.DeliverySink {
	return dictation.DeliveryFunc(func(ctx context.Context, req dictation.OwnedText) dictation.DeliveryResult {
		press := s.relayPress
		if !req.OwnedByMiMac || !req.AllowFinalFocus || press == nil || press.capture != r ||
			press.token != req.Token || !s.desktopAllowed(press) || ctx.Err() != nil {
			return dictation.DeliveryResult{Status: dictation.BlockedBeforeSend}
		}
		origin, ok := req.OriginalTarget.(imeCaptureTarget)
		if !ok || !r.valid() {
			return deliveryResult(false, textoutput.ErrTargetChanged)
		}
		if err := origin.CheckFocus(); err != nil {
			return deliveryResult(false, err)
		}
		target, err := capture()
		if err != nil {
			return deliveryResult(false, err)
		}
		defer target.Close()
		if err := origin.CheckFocus(); err != nil {
			return deliveryResult(false, err)
		}
		if !origin.OriginalUnchanged() || !s.desktopAllowed(press) || press.clipboardGuard != nil && !press.clipboardGuard.Unchanged() {
			return deliveryResult(false, context.Canceled)
		}
		if native, ok := target.(*textoutput.DictationTarget); ok {
			handled, err := native.InsertFinalWithClipboardGuard(req.Text, s.shouldKeepFinalOnClipboard(press), press.clipboardGuard.Recovery())
			return deliveryResult(handled, err)
		}
		handled, err := target.InsertFinal(req.Text, s.shouldKeepFinalOnClipboard(press))
		return deliveryResult(handled, err)
	})
}

func recordedRecognitionPlugin(gate chan struct{}, transcribe dictationFallbackRecognizer) dictation.RecognitionPlugin {
	return func(ctx context.Context, capture dictation.CaptureSnapshot, emit func(dictation.Event)) {
		final, err := transcribeRecordedDictation(ctx, gate,
			&interruptedRecordingSnapshot{sampleRate: capture.SampleRate, samples: capture.PCM},
			dictationhistory.TranscriptSourceFallback, transcribe)
		if err != nil {
			emit(dictation.Event{Token: capture.Token, Kind: dictation.EventFailed, Err: err})
			return
		}
		emit(dictation.Event{Token: capture.Token, Kind: dictation.EventFinal, Text: final.text,
			PluginID: final.pluginID, Recognizer: final.recognizer, Source: string(final.source)})
	}
}

func recognitionEvent(token bridge.SessionToken, final dictationFinal) dictation.Event {
	return dictation.Event{Token: token, Kind: dictation.EventFinal, Text: final.text,
		PluginID: final.pluginID, Recognizer: final.recognizer, Source: string(final.source)}
}
