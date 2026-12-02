package main

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const (
	appleFallbackRecognizerName  = "Apple 本机"
	openAIFallbackRecognizerName = "OpenAI 兼容转写"
)

type dictationFallbackRecognizer func(context.Context, int, []int16) (text, recognizer string, err error)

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
	text, recognizer, err := transcribe(ctx, audio.sampleRate, audio.samples)
	if err != nil {
		return dictationFinal{}, err
	}
	pluginID := "recorded-pcm"
	switch recognizer {
	case appleFallbackRecognizerName:
		pluginID = appleSpeechToolID
	case openAIFallbackRecognizerName:
		pluginID = openAISpeechToolID
	}
	return dictationFinal{text: text, source: source, recognizer: recognizer, pluginID: pluginID}, nil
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

func transcribeAppleFallback(ctx context.Context, rate int, samples []int16) (string, string, error) {
	text, err := transcribeWithInstalledModel(ctx, rate, samples)
	return text, appleFallbackRecognizerName, err
}

func transcribeDictationFallback(ctx context.Context, rate int, samples []int16) (string, string, error) {
	cfg, err := currentOpenAISpeechConfig()
	if err != nil || !cfg.UseForDictationFallback || rate != openaispeech.SampleRate {
		return transcribeAppleFallback(ctx, rate, samples)
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	store, err := openAISpeechSecretStore()
	if err != nil {
		return "", "", errOpenAISpeechKeychain
	}
	text, err := transcribeWithOpenAISpeech(ctx, store, cfg, samples)
	return text, openAIFallbackRecognizerName, err
}

func transcribeWithOpenAISpeech(ctx context.Context, store secretstore.Store, cfg openaispeech.Config, samples []int16) (string, error) {
	recognizer, err := openOpenAISpeechRecognizer(ctx, store, cfg)
	if err != nil {
		return "", err
	}
	defer recognizer.Close()
	if err := recognizer.TryWrite(samples); err != nil {
		return "", err
	}
	if err := recognizer.Drain(ctx); err != nil {
		return "", err
	}
	text, final, err := recognizer.Transcript()
	if !final {
		return "", errors.Join(openaispeech.ErrResponse, err)
	}
	return text, err
}
