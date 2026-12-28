// [INPUT] A saved connection and a delayed synthetic credential prompt.
// [OUTPUT] The sheet owns cancellation, the transport owns network time.
// [POS] No credentials, UI, sleeps on the real clock or external requests.
package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/textpolish"
)

func TestLanguageCredentialWait(t *testing.T) {
	for _, scenario := range []string{"catalog", "dismiss", "edit", "denied", "probeDenied"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := demoHost(t)
				s.page = pagePlugins
				d := s.languageModels
				d.selection, _ = d.selection.edit(languageProviderFor("deepseek"), deepSeekFlash, false, false)
				d.openStore = func() (secretstore.Store, error) {
					time.Sleep(9 * time.Second)
					if scenario == "denied" || scenario == "probeDenied" {
						return nil, errors.New("unavailable")
					}
					return speechTestSecrets{deepSeekHost: "synthetic"}, nil
				}
				s.openSettingsModal(deepSeekModal)
				defer s.dismissSettingsModal()
				if scenario == "probeDenied" {
					s.testLanguageConnection()
					time.Sleep(10 * time.Second)
					synctest.Wait()
					v := d.probe.Snapshot()
					if v.State != ManualPolishFailed || !strings.Contains(v.Reason, "钥匙串") {
						t.Fatalf("credential refusal shown as %q", v.Reason)
					}
					return
				}
				done := make(chan func(), 1)
				calls := 0
				s.loadLanguageCatalog(func(ctx context.Context, cfg textpolish.Config) ([]textpolish.ModelOption, error) {
					calls++
					return []textpolish.ModelOption{{ID: "synthetic-model"}}, ctx.Err()
				}, func(f func()) { done <- f })
				synctest.Wait()
				switch scenario {
				case "dismiss":
					s.dismissSettingsModal()
				case "edit":
					d.draft = "replacement"
					d.reconcileLanguageDraft()
				}
				time.Sleep(10 * time.Second)
				synctest.Wait()
				select {
				case finish := <-done:
					finish()
				default:
					t.Fatal("missing completion")
				}
				switch scenario {
				case "catalog":
					if calls != 1 || len(d.catalog.options) != 1 || d.catalog.message != "" {
						t.Fatalf("calls=%d, result=%q", calls, d.catalog.message)
					}
				case "denied":
					if calls != 0 || !strings.Contains(d.catalog.message, "钥匙串") {
						t.Fatalf("credential refusal shown as %q", d.catalog.message)
					}
				default:
					if calls != 0 || len(d.catalog.options) != 0 || d.catalog.message != "" {
						t.Fatal("cancelled credential lookup escaped its draft")
					}
				}
			})
		})
	}
}
