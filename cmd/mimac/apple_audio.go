// [INPUT] Selected language, speech library and live caption subscription.
// [OUTPUT] A source-independent 16 kHz PCM recognition destination.
// [POS] Shared by the microphone and remote audio routes.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"fmt"
	"path/filepath"

	"mimac.local/mimac/internal/adapters/applespeech"
)

func appleRecognition(cfg audioRouteConfig, capture func() (transcriptTarget, error)) (*directRecognitionRoute, error) {
	locale, err := selectedAppleSpeechRouteLocale()
	if err != nil {
		return nil, fmt.Errorf("read Apple Speech language preference: %w", err)
	}
	speechLibrary := filepath.Join(cfg.ResourcesPath, "libMiMacSpeech.dylib")
	openSpeech := func(ctx context.Context, enablePartials bool) (localRecognizer, error) {
		sink, err := applespeech.Open(ctx, applespeech.Config{LibraryPath: speechLibrary, Locale: locale, SampleRate: 16000, EnablePartials: enablePartials})
		if sink == nil {
			return nil, err
		}
		return sink, err
	}
	return newDirectRecognitionRoute("apple", func(ctx context.Context) (localRecognizer, error) {
		return openSpeech(ctx, false)
	}, capture, directRecognitionPartials{onPartial: cfg.OnPartial, enabled: cfg.PartialsEnabled, openWithPartials: openSpeech})
}
