// [INPUT] A synthetic saved connection, one history row or one settings example.
// [OUTPUT] One post-stop authorization per explicit action; no request is sent.
// [POS] Language plugin route authorization regression; no network or Keychain.
package main

import (
	"context"
	"strings"
	"testing"

	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/textpolish"
)

const languageChainRaw = "我周一下午开会，更正，是周二下午开会。"

func languageChainProvider() languageProvider {
	return (languageConnection{
		ID:       "connection-" + strings.Repeat("A", 26),
		Name:     "Memory Chain",
		Protocol: "chat",
		BaseURL:  "https://language.chain.test/v1",
	}).provider()
}

func languagePostStopOptions(t *testing.T, ctx context.Context, probe bool) (*shell, textpolish.PostStopOptions) {
	t.Helper()
	const model = "synthetic-chain-model"
	const apiKey = "synthetic-chain-key"
	host := demoHost(t)
	provider := languageChainProvider()
	if provider.id == "" || !provider.accepts(model) {
		t.Fatal("synthetic saved language connection was rejected")
	}
	secrets := speechTestSecrets{provider.account(): apiKey}
	host.languageModels.openStore = func() (secretstore.Store, error) { return secrets, nil }
	route := &languageRoute{
		scope:     host.languageModels.scope,
		model:     model,
		provider:  provider,
		probe:     probe,
		openStore: host.languageModels.openStore,
	}

	preview := ManualPolishPreview{
		State:      ManualPolishAwaitingConfirm,
		ReqSeq:     41,
		TargetHost: provider.target(),
		Model:      model,
		EntryID:    "",
		RawText:    languageChainRaw,
	}
	if probe {
		preview.EntryID, preview.RawText = demoEntry, demoText
	} else {
		store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
		if err != nil {
			t.Fatal(err)
		}
		id, err := dictationhistory.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Save(dictationhistory.Record{
			ID:               id,
			Transcript:       languageChainRaw,
			TranscriptSource: dictationhistory.TranscriptSourceProvider,
		}, nil); err != nil {
			t.Fatal(err)
		}
		record, err := store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		entry := historyRow(record)
		preview.EntryID, preview.storeRevision = entry.ID, entry.storeRevision
	}

	opts, err := route.options(ctx, preview)
	if err != nil {
		t.Fatalf("build options through language plugin route: %v", err)
	}
	if opts.Client == nil || opts.Original != preview.RawText || !opts.ReceiverStopped || opts.Generation != preview.ReqSeq {
		t.Fatal("language plugin did not bind the explicitly selected stopped-text request")
	}
	if len(opts.Prefixes) != 0 || opts.Client.Forwarded() != 0 || opts.Client.Blocked() != 0 {
		t.Fatal("single-use authorization fixture unexpectedly has a chain or request")
	}
	return host, opts
}

func TestLanguagePostStopHistoryAndSettingsAuthorizeOneFinalTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		probe bool
	}{
		{name: "history row"},
		{name: "settings example", probe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			host, opts := languagePostStopOptions(t, ctx, tc.probe)
			wantText := languageChainRaw
			if tc.probe {
				wantText = demoText
			}
			if opts.Original != wantText {
				t.Fatalf("authorized body changed: got %q, want %q", opts.Original, wantText)
			}

			for _, turn := range []textpolish.PostStopTurn{
				{Round: 1},
				{Round: 2, Final: true},
			} {
				if _, err := opts.Authorize(ctx, turn); err == nil {
					t.Fatalf("authorized extra post-stop round: %+v", turn)
				}
			}

			grant, err := opts.Authorize(ctx, textpolish.PostStopTurn{Round: 1, Final: true})
			if err != nil || !grant.ExplicitlyAuthorized || grant.Phase != privacy.PhasePostStop || grant.Mode != textpolish.ModeManualConfirmOnly {
				t.Fatalf("one explicit final grant=%+v err=%v", grant, err)
			}
			if _, err := opts.Authorize(ctx, textpolish.PostStopTurn{Round: 1, Final: true}); err == nil {
				t.Fatal("replayed a consumed history or settings authorization")
			}
			if opts.Client.Forwarded() != 0 || opts.Client.Blocked() != 0 || host.manualPolish() != nil {
				t.Fatal("authorization check sent a request or bound a history controller")
			}
		})
	}
}
