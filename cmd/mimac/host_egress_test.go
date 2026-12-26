// [INPUT] Synthetic destination grants, payloads and egress policy snapshots.
// [OUTPUT] Host policy denial and preservation of existing scoped cloud routes.
// [POS] Main host egress regression tests.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/textpolish"
	"mimac.local/mimac/internal/vocabulary"
)

func TestHostEgressPolicyClosesCompatibilityPolishAndKeepsSpeech(t *testing.T) {
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	privacy.SetDefaultPolicy(nil)
	if err := privacy.CurrentPolicy(nil).Check(privacy.PurposeCloudTextPolish, privacy.PhasePostStop); err != nil {
		t.Fatalf("compatibility baseline should reproduce the unconfigured polish allowance: %v", err)
	}

	installHostEgressPolicy()
	policy := privacy.CurrentPolicy(nil)
	if err := policy.Check(privacy.PurposeCloudTextPolish, privacy.PhasePostStop); !errors.Is(err, privacy.ErrEgressDenied) {
		t.Fatalf("cloud polish with host policy: %v", err)
	}
	for _, phase := range []privacy.EgressPhase{privacy.PhaseWarmup, privacy.PhasePreStop, privacy.PhasePostStop} {
		if err := policy.Check(privacy.PurposeCloudASR, phase); err != nil {
			t.Fatalf("existing cloud ASR phase %v was blocked: %v", phase, err)
		}
	}
	if err := policy.Check(privacy.PurposeCatalogProbe, privacy.PhaseUserInitiated); err != nil {
		t.Fatalf("user-triggered catalog probe was blocked: %v", err)
	}
	if err := policy.Check(privacy.PurposeModelDownload, privacy.PhaseUserInitiated); !errors.Is(err, privacy.ErrEgressDenied) {
		t.Fatalf("unwired shared model-download purpose should stay denied by this policy: %v", err)
	}

	strictClient := privacy.CurrentPolicy(func() privacy.EgressPolicy {
		return privacy.EgressPolicy{StrictLocalOnly: true, AllowCloudASR: true}
	})
	if err := strictClient.Check(privacy.PurposeCloudASR, privacy.PhasePreStop); !errors.Is(err, privacy.ErrLocalOnlyBlocked) {
		t.Fatalf("client strict-local policy did not narrow host allowance: %v", err)
	}
}

func TestHostEgressBlocksSyntheticCloudPolishAndPreservesCloudASR(t *testing.T) {
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	installHostEgressPolicy()

	polisher, err := textpolish.NewClient(textpolish.Config{
		Endpoint: "https://worker.invalid/v1/chat/completions",
		Model:    "synthetic-model",
		Policy: func() privacy.EgressPolicy {
			return privacy.EgressPolicy{AllowCloudTextPolish: true, AllowCloudASR: true}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = polisher.Polish(context.Background(), textpolish.Request{
		RawText:              "synthetic sentence",
		Mode:                 textpolish.ModeAutoCloudExplicit,
		ExplicitlyAuthorized: true,
	})
	if !errors.Is(err, privacy.ErrEgressDenied) || polisher.Blocked() != 1 || polisher.Forwarded() != 0 {
		t.Fatalf("cloud polish escaped host ceiling: err=%v blocked=%d forwarded=%d", err, polisher.Blocked(), polisher.Forwarded())
	}

	var speechHits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		speechHits.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("unexpected synthetic ASR request: %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"text":"synthetic transcript"}`)
	}))
	defer server.Close()

	client, err := openaispeech.NewClient(openaispeech.Config{BaseURL: server.URL + "/v1", Model: "synthetic-model", Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	sink := client.NewSink()
	defer sink.Close()
	if err := sink.TryWrite([]int16{123, -45}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Drain(context.Background()); err != nil {
		t.Fatalf("existing synthetic ASR request was blocked: %v", err)
	}
	text, err := sink.FinalText()
	if err != nil || text != "synthetic transcript" || speechHits.Load() != 1 || client.Forwarded() != 1 {
		t.Fatalf("ASR result=%q err=%v hits=%d forwarded=%d", text, err, speechHits.Load(), client.Forwarded())
	}
}

func TestHostEgressDoesNotInventGlossaryDestinationAuthorization(t *testing.T) {
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	installHostEgressPolicy()
	if err := privacy.CurrentPolicy(nil).Check(privacy.PurposeCloudGlossaryHint, privacy.PhasePreStop); err != nil {
		t.Fatalf("the purpose ceiling must preserve explicitly approved glossary routes: %v", err)
	}

	approved := p0Vocabulary(t, true).current.Load()
	if got := approved.words(openAIProvider.key); !slices.Equal(got, []string{"Node.js"}) {
		t.Fatalf("approved OpenAI destination terms = %v", got)
	}
	if got := approved.words(vocabulary.DoubaoProvider); !slices.Equal(got, []string{"Node.js"}) {
		t.Fatalf("approved Doubao destination terms = %v", got)
	}
	if got := approved.words("unapproved-destination"); len(got) != 0 {
		t.Fatalf("host policy invented destination approval: %v", got)
	}
	if got := p0Vocabulary(t, false).current.Load(); got != nil {
		t.Fatalf("unapproved/fresh vocabulary should not become a cloud grant: %v", got.words(openAIProvider.key))
	}

	// Exercise the live batch handoff with only in-memory PCM and a fake sink:
	// authorized terms are frozen into the one request, while unknown targets
	// use the plain sink with no glossary fields.
	for _, tc := range []struct {
		key  string
		want []string
	}{
		{openAIProvider.key, []string{"Node.js"}},
		{"unapproved-destination", nil},
	} {
		factory := &p0BatchFactory{}
		batch := &vocabularyBatch{vocab: approved, client: factory, key: tc.key, limit: 2}
		if err := batch.TryWrite([]int16{1, -1}); err != nil {
			t.Fatal(err)
		}
		if err := batch.Drain(context.Background()); !errors.Is(err, openaispeech.ErrRequest) {
			t.Fatalf("synthetic batch result for %q = %v", tc.key, err)
		}
		_ = batch.Close()
		if !slices.Equal(factory.hints, tc.want) || factory.uploads != 1 {
			t.Fatalf("destination %q hints=%v uploads=%d, want %v and one upload", tc.key, factory.hints, factory.uploads, tc.want)
		}
	}
}
