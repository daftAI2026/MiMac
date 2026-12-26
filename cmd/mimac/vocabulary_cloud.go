// [INPUT] Per-press terms and the active destination approval.
// [OUTPUT] At most one authorized recording handoff.
// [POS] Host-side revocation boundary for live direct recognition only.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/vocabulary"
)

func (v *compiledVocabulary) allowed(key string) *vocabulary.PressView {
	current := v.host.current.Load()
	if current == nil || v.store != current.store {
		return nil
	}
	return vocabulary.FilterCloudAllowed(v.view, current.store.Freeze(), key)
}

func (v *compiledVocabulary) words(key string) []string {
	words, _ := vocabulary.CompileOpenAIKeywords(v.allowed(key), key, 4096)
	return words
}

// A send owns a cancellable child of the Runtime context. Register before
// handing fields to an adapter so revocation can also interrupt dialing or
// multipart encoding. Never hold a configuration lock during network I/O.
type vocabularySend struct {
	vocab  *compiledVocabulary
	key    string
	words  []string
	cancel context.CancelFunc
}

func (v *compiledVocabulary) beginSend(parent context.Context, key string) (context.Context, []string) {
	h := v.host
	h.egress.Lock()
	defer h.egress.Unlock()
	words := v.words(key)
	if len(words) == 0 || parent.Err() != nil {
		return parent, nil
	}
	ctx, cancel := context.WithCancel(parent)
	send := &vocabularySend{v, key, words, cancel}
	if h.sending == nil {
		h.sending = make(map[*vocabularySend]struct{})
	}
	h.sending[send] = struct{}{}
	context.AfterFunc(ctx, func() {
		h.egress.Lock()
		delete(h.sending, send)
		h.egress.Unlock()
	})
	return ctx, words
}

func (h *vocabularyHost) revokeChangedSends() {
	h.egress.Lock()
	defer h.egress.Unlock()
	for send := range h.sending {
		if !slices.Equal(send.words, send.vocab.words(send.key)) {
			send.cancel()
		}
	}
}

// Only a pinned preset may use a short channel name. Custom approvals
// identify one normalized HTTPS base (including its path) and model.
func batchDestination(provider speechProvider, cfg openaispeech.Config) (string, openaispeech.HotwordOptions) {
	var opts openaispeech.HotwordOptions
	if cfg.Protocol != "" || !strings.HasPrefix(cfg.BaseURL, "https://") {
		return "", opts
	}
	if provider == openAIProvider && cfg.BaseURL == openaispeech.DefaultBaseURL && cfg.Model == openaispeech.DefaultModel {
		return provider.key, opts
	}
	if provider == customProvider {
		digest := sha256.Sum256([]byte(cfg.BaseURL + "\x00" + cfg.Model))
		opts.PromptBaseURL, opts.PromptModel = cfg.BaseURL, cfg.Model
		return "custom-" + hex.EncodeToString(digest[:16]), opts
	}
	if (provider == groqProvider || provider == siliconProvider) && cfg.BaseURL == provider.endpoint && cfg.Model == provider.model {
		opts.PromptBaseURL, opts.PromptModel = cfg.BaseURL, cfg.Model
		return provider.key, opts
	}
	return "", opts
}

type batchSinkFactory interface {
	NewSink() *openaispeech.Sink
	NewSinkWithHotwords(openaispeech.HotwordOptions) *openaispeech.Sink
}

// NewSinkWithHotwords freezes its fields at construction. For approved
// batches only, defer that choice to Drain. Runtime serializes writes,
// drain and close and supplies the cancellation context for the one upload.
type vocabularyBatch struct {
	client  batchSinkFactory
	vocab   *compiledVocabulary
	key     string
	options openaispeech.HotwordOptions
	limit   int
	samples []int16
	sink    *openaispeech.Sink
	sealed  bool
}

func (b *vocabularyBatch) TryWrite(pcm []int16) error {
	if b.sealed {
		return openaispeech.ErrSessionEnded
	}
	if len(pcm) > b.limit-len(b.samples) {
		b.samples = nil
		b.sealed = true
		return openaispeech.ErrAudioTooLong
	}
	b.samples = append(b.samples, pcm...)
	return nil
}

func (b *vocabularyBatch) Drain(ctx context.Context) error {
	if b.sealed {
		return openaispeech.ErrSessionEnded
	}
	b.sealed = true
	defer func() { b.samples = nil }()
	if err := ctx.Err(); err != nil {
		return err
	}
	opts := b.options
	ctx, opts.Words = b.vocab.beginSend(ctx, b.key)
	if len(opts.Words) > 0 {
		b.sink = b.client.NewSinkWithHotwords(opts)
	} else {
		b.sink = b.client.NewSink()
	}
	if err := b.sink.TryWrite(b.samples); err != nil {
		return err
	}
	b.samples = nil
	return b.sink.Drain(ctx)
}

func (b *vocabularyBatch) FinalText() (string, error) {
	if b.sink == nil {
		return "", openaispeech.ErrSessionEnded
	}
	return b.sink.FinalText()
}

func (b *vocabularyBatch) Close() error {
	b.samples = nil
	b.sealed = true
	if b.sink != nil {
		return b.sink.Close()
	}
	return nil
}
