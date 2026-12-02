package main

import (
	"context"
	"errors"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const (
	appleFallbackRecognizerName  = "Apple 本机"
	openAIFallbackRecognizerName = "OpenAI 兼容转写"
)

type dictationFallbackRecognizer func(context.Context, int, []int16) (text, recognizer string, err error)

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
