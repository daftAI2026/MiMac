package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"mimac.local/mimac/internal/adapters/applespeech"
)

const (
	interruptedTranscriptionMaxSamples = (16 << 20) / 2
	interruptedTranscriptionBlockSize  = applespeech.MaxBlockSamples
	interruptedTranscriptionRetry      = time.Millisecond
)

var (
	errInterruptedTranscriptionEmpty    = errors.New("interrupted transcription: recording is empty")
	errInterruptedTranscriptionTooLarge = errors.New("interrupted transcription: recording exceeds retained PCM limit")
	errInterruptedTranscriptionNoText   = errors.New("interrupted transcription: no final text")
	errInterruptedTranscriptionSilent   = fmt.Errorf("%w: recorded PCM is all zero", errInterruptedTranscriptionNoText)
)

type interruptedSpeechSession interface {
	TryWrite([]int16) error
	Drain(context.Context) error
	FinalText() (string, error)
	Close() error
}

type interruptedSpeechOpener func(context.Context, applespeech.Config) (interruptedSpeechSession, error)

type recordedRecognitionFailure struct {
	stage string
	cause error
}

func (e *recordedRecognitionFailure) Error() string {
	return fmt.Sprintf("interrupted transcription: %s: %v", e.stage, e.cause)
}

func (e *recordedRecognitionFailure) Unwrap() error { return e.cause }

// transcribeInterruptedLocally replays a complete 16 kHz mono ReceiverPCM
// snapshot through the selected, already-installed Apple Speech locale. It
// never requests model installation, selects another locale, captures audio,
// or logs audio or transcript content. runtimePath is the absolute path to the
// host's libMiMacSpeech.dylib, normally inside MiMac.app/Contents/Resources.
// The caller must pass an immutable sample snapshot and owns clearing it after
// this synchronous call. The recognizer does not retain the caller's slice.
func transcribeInterruptedLocally(ctx context.Context, runtimePath string, locale string, sampleRate int, samples []int16) (string, error) {
	cfg := applespeech.Config{
		LibraryPath:   runtimePath,
		Locale:        locale,
		SampleRate:    sampleRate,
		InstallAssets: false,
	}
	return transcribeInterruptedWithSession(ctx, cfg, samples, func(ctx context.Context, cfg applespeech.Config) (interruptedSpeechSession, error) {
		locales, err := applespeech.SupportedLocales(runtimePath)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err != nil {
			return nil, fmt.Errorf("interrupted transcription: inspect installed Apple Speech locales: %w", err)
		}
		installed := false
		supported := false
		for _, candidate := range locales {
			if candidate.Identifier != locale {
				continue
			}
			supported = true
			installed = candidate.Installed
			break
		}
		if !supported {
			return nil, fmt.Errorf("interrupted transcription: requested Apple Speech locale is unsupported: %w", applespeech.ErrInvalidLocale)
		}
		if !installed {
			return nil, fmt.Errorf("interrupted transcription: requested Apple Speech locale is not installed: %w", applespeech.ErrAssetsUnavailable)
		}
		sink, err := applespeech.Open(ctx, cfg)
		if sink == nil {
			return nil, err
		}
		return sink, err
	})
}

func validateInterruptedTranscription(ctx context.Context, cfg applespeech.Config, samples []int16) error {
	if ctx == nil {
		return errors.New("interrupted transcription: context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if cfg.SampleRate != applespeech.RequiredSampleRate {
		return fmt.Errorf("interrupted transcription: %w: got %d", applespeech.ErrSampleRate, cfg.SampleRate)
	}
	if strings.TrimSpace(cfg.Locale) == "" || strings.TrimSpace(cfg.Locale) != cfg.Locale || strings.ContainsRune(cfg.Locale, 0) || !utf8.ValidString(cfg.Locale) {
		return applespeech.ErrInvalidLocale
	}
	if len(samples) == 0 {
		return errInterruptedTranscriptionEmpty
	}
	if len(samples) > interruptedTranscriptionMaxSamples {
		return errInterruptedTranscriptionTooLarge
	}
	// Apple Speech can emit a token for an all-zero buffer. Stop at the
	// first nonzero sample so quiet speech still uses the normal recognizer.
	if !slices.ContainsFunc(samples, func(sample int16) bool { return sample != 0 }) {
		return errInterruptedTranscriptionSilent
	}
	return nil
}

func transcribeInterruptedWithSession(ctx context.Context, cfg applespeech.Config, samples []int16, open interruptedSpeechOpener) (text string, resultErr error) {
	if err := validateInterruptedTranscription(ctx, cfg, samples); err != nil {
		return "", err
	}
	if open == nil {
		return "", errors.New("interrupted transcription: Apple Speech opener is required")
	}

	session, openErr := open(ctx, cfg)
	if session == nil {
		if openErr == nil {
			openErr = errors.New("Apple Speech returned no session")
		}
		return "", &recordedRecognitionFailure{stage: "recognition_prepare", cause: openErr}
	}
	defer func() {
		closeErr := closeInterruptedSpeechSession(session)
		if closeErr != nil {
			resultErr = errors.Join(resultErr, &recordedRecognitionFailure{stage: "recognition_cleanup", cause: closeErr})
		}
		if resultErr != nil {
			text = ""
		}
	}()
	if openErr != nil {
		return "", &recordedRecognitionFailure{stage: "recognition_prepare", cause: openErr}
	}

	if err := writeInterruptedSamples(ctx, session, samples); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := session.Drain(ctx); err != nil {
		return "", &recordedRecognitionFailure{stage: "recognition_drain", cause: err}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	text, err := session.FinalText()
	if err != nil {
		return "", &recordedRecognitionFailure{stage: "recognition_final", cause: err}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", &recordedRecognitionFailure{stage: "recognition_final", cause: errInterruptedTranscriptionNoText}
	}
	return text, nil
}

func writeInterruptedSamples(ctx context.Context, session interruptedSpeechSession, samples []int16) error {
	ticker := time.NewTicker(interruptedTranscriptionRetry)
	defer ticker.Stop()
	for offset := 0; offset < len(samples); {
		end := min(offset+interruptedTranscriptionBlockSize, len(samples))
		block := samples[offset:end]
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := session.TryWrite(block)
			if err == nil {
				offset = end
				break
			}
			if !errors.Is(err, applespeech.ErrQueueFull) {
				return &recordedRecognitionFailure{stage: "recognition_write", cause: err}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
	return ctx.Err()
}

func closeInterruptedSpeechSession(session interruptedSpeechSession) error {
	if session == nil {
		return nil
	}
	delay := 50 * time.Millisecond
	for {
		err := session.Close()
		if !errors.Is(err, applespeech.ErrCleanupPending) {
			return err
		}
		timer := time.NewTimer(delay)
		<-timer.C
		if delay < time.Second {
			delay *= 2
			if delay > time.Second {
				delay = time.Second
			}
		}
	}
}
