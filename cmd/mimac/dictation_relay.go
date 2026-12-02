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

// The source adapter owns stop and EOF. This interface only relates that
// press's final text to editable fields and permits one settlement.
type dictationRelayObserver interface {
	Stop()
	Done() <-chan struct{}
	Observed() bool
	Settle(string, bool, bool) textoutput.DictationRelayResult
	Close()
}

type dictationRelayTranscriber func(context.Context, int, []int16) (string, error)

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
		p.retireRelay()
		return
	}
	completePCM := c.SourceFinished && !c.CleanupFailed && (c.Err == nil || retainSourceAfterReceiverLoss(c.Err))
	allowDelivery := completePCM && (c.Err == nil || errors.Is(c.Err, errCompatReceiverStopped))
	if !completePCM {
		p.relay.Stop()
	}
	pcm := c.Recording
	if pcm == nil {
		pcm = c.ReceiverPCM
	}
	var audio *interruptedRecordingSnapshot
	if completePCM && pcm != nil && pcm.Token == p.token {
		audio, _ = snapshotInterruptedRecording(pcm)
	}
	transcribe := s.relayTranscriber
	if transcribe == nil {
		transcribe = transcribeWithInstalledModel
	}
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
		text, err := transcribeRelayPCM(gate, p.relay, audio, transcribe)
		post(func() {
			defer p.relay.Close()
			if !s.closing {
				s.completeAudioRelay(p, text, err, allowDelivery)
			}
		})
	}()
}

func transcribeRelayPCM(gate chan struct{}, relay dictationRelayObserver, audio *interruptedRecordingSnapshot, transcribe dictationRelayTranscriber) (string, error) {
	if audio == nil {
		return "", nil
	}
	defer clear(audio.samples)
	if relay.Observed() {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	text, err := transcribe(ctx, audio.sampleRate, audio.samples)
	if err != nil {
		return "", err
	}
	return text, nil
}

func (s *shell) completeAudioRelay(p *historyPress, fallback string, err error, allowDelivery bool) {
	traceAudioSession(p.token.Device().Generation(), 0, p.token.ID(), "dictation_relay_transcription", err)
	current := s.relayPress == p
	if current {
		s.relayPress = nil
	}
	if current && s.coordinator != nil && s.coordinator.core != nil {
		state := s.coordinator.core.Snapshot()
		current = !state.HasSession || state.Session.Token == p.token
	}
	result := p.relay.Settle(fallback, current && allowDelivery, s.shouldKeepFinalOnClipboard(p))
	if result.ClipboardHandled && s.clipboardPress == p {
		s.clipboardPress = nil
	}
	if strings.TrimSpace(result.Text) == "" {
		return
	}
	source := dictationhistory.TranscriptSourceUserLocal
	if result.Observed {
		source = dictationhistory.TranscriptSourceObservedEditor
	}
	s.acceptDictationFinal(p.token, p, result.Text, source)
	if !p.saved && p.finalText != "" {
		s.storeHistoryCompletion(p, audiosession.Completion{})
	}
	if current {
		s.uninsertedDictation = result.Text
		if result.Delivered {
			s.uninsertedDictation = ""
			if s.voiceStartBlocked == interruptedRecordingAvailable {
				s.voiceStartBlocked = ""
			}
		}
		s.invalidateDeviceView()
	}
}
