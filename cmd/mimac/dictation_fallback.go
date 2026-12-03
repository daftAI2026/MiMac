package main

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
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
	if final.pluginID == "" {
		final.pluginID = "recorded-pcm"
	}
	final.source = source
	return final, nil
}

// Take eligibility on the owner thread. Read the endpoint and credentials only
// when a proven fault actually needs recognition.
func (s *shell) dictationFallback() dictationFallbackRecognizer {
	if transcribe := s.relayTranscriber; transcribe != nil {
		return transcribe
	}
	for _, tool := range s.tools {
		if tool.id == openAISpeechToolID && tool.active && !tool.busy && tool.snapshot.State == voicetools.Ready {
			return transcribeDictationFallback
		}
	}
	return transcribeAppleFallback
}

func transcribeAppleFallback(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
	text, err := transcribeWithInstalledModel(ctx, rate, samples)
	return dictationFinal{text: text, recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, err
}

func transcribeDictationFallback(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
	selection, err := currentCloudSpeechSelection()
	if err != nil || !selection.batch.UseForDictationFallback || rate != openaispeech.SampleRate {
		return transcribeAppleFallback(ctx, rate, samples)
	}
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	store, err := openAISpeechSecretStore()
	if err != nil {
		return dictationFinal{}, errOpenAISpeechKeychain
	}
	return transcribeWithOpenAISpeech(ctx, store, selection, samples)
}

func transcribeWithOpenAISpeech(ctx context.Context, store secretstore.Store, selection cloudSpeechSelection, samples []int16) (dictationFinal, error) {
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
	return dictationFinal{text: text, recognizer: selection.provider.name, pluginID: openAISpeechToolID}, err
}
