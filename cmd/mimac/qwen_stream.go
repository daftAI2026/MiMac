// [INPUT] Frozen provider and approved per-press vocabulary.
// [OUTPUT] One live ASR stream, without recording replay or a batch fallback.
// [POS] Cloud host routing. The adapter owns ASR protocol events and transport.
package main

import (
	"context"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/qwenlive"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
)

func (s cloudSpeechSelection) openQwenStream(ctx context.Context, store secretstore.Store, v *compiledVocabulary) (localRecognizer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.provider.qwenStream() || s.batch.Protocol != s.provider.protocol {
		return nil, openaispeech.ErrInvalidConfig
	}
	if err := privacy.CurrentPolicy(nil).Check(privacy.PurposeCloudASR, privacy.PhasePreStop); err != nil {
		return nil, err
	}
	cfg, err := withProviderCredential(store, s.batch, s.provider)
	if err != nil {
		return nil, err
	}
	stream := cfg.QwenStreamConfig()
	if v != nil && qwenHotwordTarget(cfg) {
		ctx, stream.Hotwords = v.beginSend(ctx, qwenLiveProvider.key)
	}
	sink, err := qwenlive.Open(ctx, stream, qwenlive.Credentials{APIKey: cfg.APIKey})
	if err != nil {
		return nil, err
	}
	return sink, nil
}

// A grant covers only the two built-in streaming models at the Beijing
// preset. A workspace, region or custom gateway never inherits this grant.
func qwenHotwordTarget(cfg openaispeech.Config) bool {
	if cfg.Protocol != qwenLiveProvider.protocol || cfg.BaseURL != qwenLiveProvider.endpoint {
		return false
	}
	for _, opt := range qwenLiveProvider.models() {
		if cfg.Model == opt.id {
			return true
		}
	}
	return false
}
