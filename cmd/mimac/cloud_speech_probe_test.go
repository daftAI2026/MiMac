// [INPUT] Cloud modal drafts and controlled connection probe completions.
// [OUTPUT] Coverage for unsaved settings, repeated clicks, cancellation and safe status.
// [POS] Host-only cloud probe tests. Update CLAUDE.md with this contract.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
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
	if _, ok := render().AccessByRole(ui.RoleButton, "测试中…"); !ok || s.openAISpeechSettingsFooter(tool, &openAIProvider).primaryDisabled == false {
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
	s.closeSettingsModal()
	(<-dispatch)()
	if second.ctx.Err() != context.Canceled || s.openAISpeechDraft != nil || draft.key != "" {
		t.Fatal("closed modal retained an active connection test or credential")
	}
}
