package main

import (
	"context"
	"errors"
	"strings"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
)

const appleFallbackRecognizerName = "Apple 本机"

type dictationFallbackRecognizer func(context.Context, int, []int16) (dictationFinal, error)

// Recorded-PCM work shares one recognizer slot. Capture and its live
// provider streams keep their own lifetimes.
func (s *shell) dictationRecoveryGate() chan struct{} {
	if s.interruptedRecognizer == nil {
		s.interruptedRecognizer = make(chan struct{}, 1)
	}
	return s.interruptedRecognizer
}

func transcribeRecordedDictation(ctx context.Context, gate chan struct{}, audio *interruptedRecordingSnapshot,
	source dictationhistory.TranscriptSource, transcribe dictationFallbackRecognizer) (dictationFinal, error) {
	if source == dictationhistory.TranscriptSourceFallback {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, automaticRecordedTimeout)
		defer cancel()
	}
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return dictationFinal{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	final, err := transcribe(ctx, audio.sampleRate, audio.samples)
	if err != nil {
		return dictationFinal{}, err
	}
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	if final.pluginID == "" {
		final.pluginID = "recorded-pcm"
	}
	final.source = source
	return final, nil
}

// Take eligibility on the owner thread. A ready enabled cloud recognizer can
// back up an external or other current tool. Read endpoint and credentials only
// when a proven fault actually needs recognition.
func (s *shell) automaticDictationFallback() (context.Context, dictationFallbackRecognizer) {
	if s.closing || s.audioQuitPending || s.installQuitPending || s.preferencesState.value.DisableDictationFallback {
		return nil, nil
	}
	if s.automaticFallbackContext == nil {
		s.automaticFallbackContext, s.cancelAutomaticFallback = context.WithCancel(context.Background())
	}
	if transcribe := s.relayTranscriber; transcribe != nil {
		return s.automaticFallbackContext, transcribe
	}
	for _, tool := range s.tools {
		if tool.id == openAISpeechToolID && tool.active && !tool.busy && !s.cloudSpeechSaving {
			if admitted, selected := currentCloudSpeechFallbackSelection(openaispeech.SampleRate); selected {
				// Waiting for the gate must never redirect this recording.
				return s.automaticFallbackContext, func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
					if err := ctx.Err(); err != nil {
						return dictationFinal{}, err
					}
					current, ok := currentCloudSpeechFallbackSelection(openaispeech.SampleRate)
					if !ok || current != admitted {
						return dictationFinal{}, errProviderChanged
					}
					return transcribeDictationFallbackWithSelection(ctx, rate, samples, current, true, transcribeAppleFallback, transcribeCloudFallback)
				}
			}
		}
	}
	return s.automaticFallbackContext, transcribeAppleFallback
}

func transcribeAppleFallback(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
	text, err := transcribeWithInstalledModel(ctx, rate, samples)
	return dictationFinal{text: text, recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, err
}

func transcribeCloudFallback(ctx context.Context, selection cloudSpeechSelection, samples []int16) (dictationFinal, error) {
	if selection.provider == seedProvider {
		store, err := volcASRSecretStore()
		if err != nil {
			return dictationFinal{}, errVolcASRKeychain
		}
		return transcribeRecordedSeed(ctx, openaispeech.SampleRate, samples, selection, store)
	}
	store, err := openAISpeechSecretStore()
	if err != nil {
		return dictationFinal{}, errOpenAISpeechKeychain
	}
	return transcribeWithOpenAISpeech(ctx, store, selection, samples)
}

func transcribeDictationFallbackUsing(ctx context.Context, rate int, samples []int16,
	appleFallback dictationFallbackRecognizer,
	cloudFallback func(context.Context, cloudSpeechSelection, []int16) (dictationFinal, error),
) (dictationFinal, error) {
	selection, ok := currentCloudSpeechFallbackSelection(rate)
	return transcribeDictationFallbackWithSelection(ctx, rate, samples, selection, ok, appleFallback, cloudFallback)
}

func transcribeDictationFallbackWithSelection(
	ctx context.Context,
	rate int,
	samples []int16,
	selection cloudSpeechSelection,
	selected bool,
	appleFallback dictationFallbackRecognizer,
	cloudFallback func(context.Context, cloudSpeechSelection, []int16) (dictationFinal, error),
) (dictationFinal, error) {
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	if rate != openaispeech.SampleRate || !selected {
		return appleFallback(ctx, rate, samples)
	}
	if err := recordedCloudCapability(selection).checkPCM(fallbackMode, samples); err != nil {
		return dictationFinal{}, err
	}
	final, err := cloudFallback(ctx, selection, samples)
	if ctx.Err() != nil {
		return dictationFinal{}, ctx.Err()
	}
	if err != nil {
		return dictationFinal{}, err
	}
	if strings.TrimSpace(final.text) == "" {
		return dictationFinal{}, errInterruptedTranscriptionNoText
	}
	return final, nil
}

func transcribeWithOpenAISpeech(ctx context.Context, store secretstore.Store, selection cloudSpeechSelection, samples []int16) (dictationFinal, error) {
	if err := recordedCloudCapability(selection).checkPCM(manualMode, samples); err != nil {
		return dictationFinal{}, err
	}
	recognizer, err := openBatchSpeechRecognizer(ctx, store, selection.batch, selection.provider)
	if err != nil {
		return dictationFinal{}, err
	}
	defer recognizer.Close()
	if err := recognizer.TryWrite(samples); err != nil {
		return dictationFinal{}, err
	}
	if err := recognizer.Drain(ctx); err != nil {
		return dictationFinal{}, err
	}
	text, final, err := recognizer.Transcript()
	if !final {
		return dictationFinal{}, errors.Join(openaispeech.ErrResponse, err)
	}
	return dictationFinal{text: text, recognizer: selection.modelLabels().sourced, pluginID: openAISpeechToolID}, err
}
