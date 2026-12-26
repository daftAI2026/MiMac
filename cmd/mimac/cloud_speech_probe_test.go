// [INPUT] Cloud modal drafts and controlled connection probe completions.
// [OUTPUT] Coverage for footer feedback, repeated clicks, edit cancellation and safe errors.
// [POS] Host-only cloud probe tests. Update CLAUDE.md with this contract.
package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/privacy"
)

func TestCloudSettingsConnectionTestOwnsDraftAndCancelsOnClose(t *testing.T) {
	dir := t.TempDir()
	selection, err := (cloudSpeechSettings{}).selection(dir, openAIProvider)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	draft := &openAISpeechSettingsDraft{path: path, original: selection, editing: selection, providerLocked: true, key: "unsaved-secret"}
	draft.editing.batch.BaseURL = "https://draft.example.test/v1"
	draft.editing.batch.Model = "unsaved-model"
	tool := &voiceTool{id: openAISpeechToolID}
	s := &shell{
		voiceToolsState:   voiceToolsState{tools: []*voiceTool{tool}},
		settingsState:     settingsState{settingsModalID: "cloud/" + openAIProvider.key},
		openAISpeechDraft: draft,
	}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	render := func() *ui.Tester {
		return ui.NewTester(func(c *ui.Context) { s.renderSettingsModal(c, a) }, 700, 600)
	}
	if _, ok := render().AccessByRole(ui.RoleButton, "测试连接"); !ok {
		t.Fatal("cloud configuration modal lacks a Test Connection action")
	}

	type call struct {
		ctx     context.Context
		address string
		model   string
		secret  string
	}
	calls := make(chan call, 2)
	release := make(chan error, 1)
	dispatch := make(chan func(), 2)
	probe := func(ctx context.Context, selection cloudSpeechSelection, value string) error {
		calls <- call{ctx, selection.batch.BaseURL, selection.batch.Model, value}
		select {
		case err := <-release:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	post := func(done func()) { dispatch <- done }

	s.startCloudSpeechProbe(draft, probe, post)
	first := <-calls
	if first.address != draft.editing.batch.BaseURL || first.model != "unsaved-model" || first.secret != "unsaved-secret" {
		t.Fatal("probe used saved settings instead of the draft")
	}
	running := render()
	if button, ok := running.AccessByRole(ui.RoleButton, "测试连接"); !ok || !button.Disabled ||
		!running.HasText("正在测试…") || !s.openAISpeechSettingsFooter(tool, &openAIProvider).primaryDisabled {
		t.Fatal("active probe did not disable test and save")
	}
	active := draft.probe
	s.startCloudSpeechProbe(draft, probe, post)
	if active == nil || draft.probe != active {
		t.Fatal("a second click replaced the in-flight probe")
	}
	release <- errors.New("remote payload: unsaved-secret")
	(<-dispatch)()
	if draft.probeStatus == "" || strings.Contains(draft.probeStatus, "unsaved-secret") {
		t.Fatal("probe status missing or exposed the remote response")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("connection test wrote configuration: %v", err)
	}

	s.startCloudSpeechProbe(draft, probe, post)
	second := <-calls
	editing := render()
	field, ok := editing.AccessByRole(ui.RoleTextField, "API 密钥")
	if !ok || field.Disabled {
		t.Fatal("credential field is unavailable during a probe")
	}
	editing.ClickAt(field.Bounds.X+field.Bounds.W/2, field.Bounds.Y+field.Bounds.H/2)
	editing.Type("x")
	(<-dispatch)()
	if second.ctx.Err() != context.Canceled || draft.probe != nil || draft.probeStatus != "" ||
		draft.key == "unsaved-secret" || editing.HasText("正在测试…") {
		t.Fatal("editing the draft did not cancel and clear its in-flight result")
	}

	s.startCloudSpeechProbe(draft, probe, post)
	third := <-calls
	s.closeSettingsModal()
	(<-dispatch)()
	if third.ctx.Err() != context.Canceled || s.openAISpeechDraft != nil || draft.key != "" {
		t.Fatal("closed modal retained an active connection test or credential")
	}
}

func TestCloudSpeechProbeEgress(t *testing.T) {
	var hits atomic.Uint64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer server.Close()
	t.Cleanup(func() { privacy.SetDefaultPolicy(nil) })
	for _, selection := range []cloudSpeechSelection{
		{provider: openAIProvider, batch: openaispeech.Config{BaseURL: server.URL}},
		{provider: seedProvider, seed: volcasr.Config{Endpoint: strings.Replace(server.URL, "http", "ws", 1), AuthMode: volcasr.AuthAPIKey}},
	} {
		for _, allowFirst := range []bool{false, true} {
			reads := 0
			privacy.SetDefaultPolicy(func() privacy.EgressPolicy {
				reads++
				return privacy.EgressPolicy{AllowCatalogProbe: true, StrictLocalOnly: !allowFirst || reads > 1}
			})
			err := runCloudSpeechProbe(t.Context(), selection, "test-key")
			draft := new(openAISpeechSettingsDraft)
			draft.setProbeResult(err, 0)
			if !errors.Is(err, privacy.ErrLocalOnlyBlocked) || !draft.probeFailed || !strings.Contains(draft.probeStatus, "严格本地") || hits.Load() != 0 {
				t.Fatalf("allowFirst=%v err=%v status=%q hits=%d", allowFirst, err, draft.probeStatus, hits.Load())
			}
		}
	}
}
