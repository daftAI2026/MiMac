package main

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/voicetools"
)

func TestHistoryMenuSlowAppleDoesNotBlockReadyActions(t *testing.T) {
	_, library := prepareAppleSpeechSettingsTest(t, "en-US")
	appleSpeechLocaleCache.Delete(library)
	var calls atomic.Int32
	started, release := make(chan struct{}, 1), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	apple := func(context.Context) error {
		calls.Add(1)
		started <- struct{}{}
		<-release
		appleSpeechLocaleCache.Store(library, appleSpeechLocaleCacheEntry{locales: []applespeech.Locale{{Identifier: "en-US", Installed: true}}})
		return nil
	}
	posts := make(chan func(), 4)
	post := func(f func()) { posts <- f }
	s := &shell{page: pageHistory}
	s.currentVoiceTool = "unchanged"
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = post
	s.tools = []*voiceTool{{id: localASRToolID, snapshot: voicetools.Snapshot{Models: []voicetools.ModelChoice{{ID: "missing"}}}}}
	s.cloudProviderStatusesLoaded = true
	p := recordedProvider{kind: "cloud", name: "目标", key: "cloud", generation: "v1", recordedCapability: recordedCapability{modes: manualMode, protocol: multipartWAV}}
	s.recordedCloudChoices = []recordedProvider{p}
	row := historyPanelEntry{ID: "row", RecordingAvailable: true, Text: "原稿"}
	s.historyRows = []historyPanelEntry{row}
	var scroll ui.ScrollState
	shown := false
	v := ui.NewTester(func(c *ui.Context) {
		if shown {
			s.historySettings(c, appAppearance(false, 0), &scroll)
		} else {
			ui.Text(c, "已打开主窗")
		}
	}, 900, 560)
	start := time.Now()
	s.prepareRecordedChoices(apple, post)
	entered := time.Since(start)
	shown = true
	v.Frame()
	frame := time.Since(start)
	<-started
	if !v.HasText("原稿") || v.HasText("配置转写引擎") || v.HasText("发送至目标转写") {
		t.Fatal(v.Texts())
	}
	open := func() time.Duration {
		t.Helper()
		start := time.Now()
		if err := v.Click("重新转写"); err != nil {
			t.Fatal(err, v.Texts())
		}
		if s.manual != nil || !slices.Contains(v.Menu(), "发送至目标转写") {
			t.Fatal("implicit send or missing destination", v.Menu())
		}
		return time.Since(start)
	}
	click := open()
	// The same label and position cannot authorize a rotated credential.
	s.recordedCloudChoices[0].generation = "v2"
	s.publishRecordedProviders()
	if err := v.ChooseMenuItem("发送至目标转写"); err != nil {
		t.Fatal(err)
	}
	if s.manual != nil {
		t.Fatal("stale generation sent")
	}
	s.closeHistoryPage()
	s.historyRows = []historyPanelEntry{row}
	start = time.Now()
	s.prepareRecordedChoices(apple, post)
	reentry := time.Since(start)
	v.Frame()
	again := open()
	if calls.Load() != 1 || s.recordedWorkers != 1 {
		t.Fatalf("repeated discovery: calls %d workers %d", calls.Load(), s.recordedWorkers)
	}
	close(release)
	runHostTask(t, posts)
	if s.recordedWorkers != 0 || s.recordedStatus != "" || len(s.recordedProviders) != 2 {
		t.Fatal("missing merged inventory", s.recordedProviders)
	}
	// Inserting Apple ahead of the cloud entry must not redirect the choice.
	if err := v.ChooseMenuItem("发送至目标转写"); err != nil {
		t.Fatal(err)
	}
	if s.manual == nil || s.manual.kind != "cloud" || s.currentVoiceTool != "unchanged" || historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("wrong destination or live tool changed")
	}
	s.closeHistoryPage()
	runHistoryJobForTest(t, s.historyJobs, nil)
	runHostTask(t, posts)
	s.historyRows = []historyPanelEntry{row}
	start = time.Now()
	s.prepareRecordedChoices(apple, post)
	warm := time.Since(start)
	v.Frame()
	hotClick := open()
	if calls.Load() != 1 || s.recordedWorkers != 0 {
		t.Fatal("repeated Apple inventory")
	}
	t.Logf("MyGo prepared window, synthetic row: prepare=%v through_first_frame=%v menu=%v pending_reentry=%v pending_menu=%v warm_prepare=%v warm_menu=%v Apple_calls=%d", entered, frame, click, reentry, again, warm, hotClick, calls.Load())
}

func TestHistoryMenuFragmentAndPendingEmpty(t *testing.T) {
	entry := historyPanelEntry{ID: "clip", RecordingAvailable: true, RecordingIncomplete: true}
	var picked, gen string
	var settings int
	icon := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	actions := historyPanelActions{ProviderStatus: "正在检查其他引擎…", Configure: func() { settings++ }, Retranscribe: func(id, key, generation string) {
		if id != "clip" {
			t.Error("wrong row")
		}
		picked, gen = key, generation
	}, MenuIndicator: func(bool) *ui.Bitmap { return icon }}
	v := ui.NewTester(func(c *ui.Context) { historyEntryCard(c, appAppearance(false, 0), nil, actions, entry, false, false) }, 900, 300)
	if err := v.Click("转写片段"); err != nil || v.HasText("配置转写引擎") || picked != "" || settings != 0 {
		t.Fatal(err, v.Texts())
	}
	if err := v.ChooseMenuItem("管理转写引擎"); err != nil || settings != 1 {
		t.Fatal(err)
	}
	actions.ProviderStatus = ""
	v.Frame()
	if err := v.Click("配置转写引擎"); err != nil || settings != 2 {
		t.Fatal(err)
	}
	actions.Providers = []recordedProvider{
		{key: "local", name: "离线", generation: "a", recordedCapability: recordedCapability{modes: manualMode, protocol: localPCM}},
		{key: "cloud", kind: "cloud", name: "云端", generation: "b", recordedCapability: recordedCapability{modes: manualMode, protocol: multipartWAV}},
	}
	v.Frame()
	if err := v.Click("转写片段"); err != nil || !slices.Equal(v.Menu(), []string{"离线", "发送至云端转写片段"}) {
		t.Fatal(err, v.Menu())
	}
	if err := v.ChooseMenuItem("离线"); err != nil || picked != "local" || gen != "a" {
		t.Fatal(err, picked, gen)
	}
}

type historyCountingStore struct {
	speechTestSecrets
	calls map[string]int
}

func (s historyCountingStore) Get(a string) (string, error) {
	s.calls[a]++
	return s.speechTestSecrets.Get(a)
}

func TestHistoryCloudInventoryCountsAndSelectedOnly(t *testing.T) {
	dir := t.TempDir()
	q := qwenProvider.batchConfig(openaispeech.Config{})
	seed := volcasr.Config{Endpoint: "wss://example.test/asr", ResourceID: "test", AuthMode: volcasr.AuthAPIKey}
	cfg := cloudSpeechSettings{Provider: seedProvider.key, Seed: &seed, Batch: map[string]openaispeech.Config{qwenProvider.key: q}}
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	if err := cfg.save(path); err != nil {
		t.Fatal(err)
	}
	account := openAISpeechAccount(q)
	batch := historyCountingStore{speechTestSecrets{account: "fixture-key"}, map[string]int{}}
	stream := historyCountingStore{speechTestSecrets{volcASRAccount(seed): "fixture-key"}, map[string]int{}}
	inv := cloudInventory(dir, cfg, batch, stream)
	if len(inv.recorded) != 2 || !slices.Equal(inv.configured, []speechProvider{seedProvider, qwenProvider}) {
		t.Fatal(inv)
	}
	for _, store := range []historyCountingStore{batch, stream} {
		for _, n := range store.calls {
			if n != 1 {
				t.Fatalf("duplicate credential reads: %d", n)
			}
		}
	}
	t.Logf("cold shared settings inventory: batch accounts=%d seed accounts=%d reads per account=1", len(batch.calls), len(stream.calls))
	clear(batch.calls)
	clear(stream.calls)
	delete(batch.speechTestSecrets, account)
	recognize := recordedCloudRecognizer(path, inv.recorded[1], batch)
	_, err := recognize(t.Context(), 16000, []int16{1, 2})
	if !errors.Is(err, errProviderChanged) || len(batch.calls) != 1 || batch.calls[account] != 1 || len(stream.calls) != 0 {
		t.Fatal("credential removal", err, batch.calls, stream.calls)
	}
	t.Logf("admission after removal: selected reads=%d unrelated=0", batch.calls[account])
	clear(batch.calls)
	fresh := cloudInventoryFor(dir, cfg, batch, stream, qwenProvider.key)
	next := inv.replacing(qwenProvider.key, fresh)
	if !slices.Equal(next.configured, []speechProvider{seedProvider}) || len(next.recorded) != 1 || next.recorded[0].key != seedProvider.key || len(batch.calls) != 1 || batch.calls[account] != 1 || len(stream.calls) != 0 {
		t.Fatal("targeted refresh after removal", next, batch.calls, stream.calls)
	}
	t.Log("refresh after removal: selected reads=1 unrelated=0, retained Seed")
	stream.speechTestSecrets[volcASRAccount(seed)] = "invalid\nkey"
	if got := cloudInventory(dir, cfg, batch, stream).recorded; len(got) != 0 {
		t.Fatal("invalid credentials listed", got)
	}
}

func TestHistoryLocalManifestDefersAssetHashAndRejectsReplacement(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	dir := filepath.Join(root, "sample")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	m := localasr.Manifest{ID: "sample", DisplayName: "离线", Transport: "local_http", Endpoint: "http://127.0.0.1:1/v1/audio/transcriptions", Model: "first", SampleRate: 16000, ModelFiles: []localasr.ModelFile{{Path: "model", Bytes: 4, SHA256: strings.Repeat("0", 64)}}}
	write := func() {
		b, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	models := []voicetools.ModelChoice{{ID: "sample", Ready: true}}
	list := recordedLocalProviders(t.Context(), root, models)
	if len(list) != 1 || list[0].recognize != nil {
		t.Fatal("listing hashed assets or held a recognizer", list)
	}
	p, err := resolveRecordedProvider(t.Context(), list[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.recognize(t.Context(), 16000, []int16{1}); !errors.Is(err, localasr.ErrAssets) {
		t.Fatal("corrupt asset passed admission", err)
	}
	m.Model = "second"
	write()
	next, err := resolveRecordedProvider(t.Context(), list[0])
	if err != nil || next.generation == p.generation {
		t.Fatal("manifest replacement missed", err)
	}
	if _, err := p.recognize(t.Context(), 16000, []int16{1}); !errors.Is(err, localasr.ErrManifest) {
		t.Fatal("stale manifest accepted", err)
	}
}

func TestHistoryMenuUnavailableAndLateInventory(t *testing.T) {
	_, library := prepareAppleSpeechSettingsTest(t, "en-US")
	appleSpeechLocaleCache.Store(library, appleSpeechLocaleCacheEntry{err: errors.New("inventory failed")})
	s := &shell{page: pageHistory}
	s.cloudProviderStatusesLoaded = true
	s.historyRows = []historyPanelEntry{{ID: "row", RecordingAvailable: true}}
	s.publishRecordedProviders()
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 900, 450)
	if err := v.Click("重新转写"); err != nil || v.HasText("配置转写引擎") || !slices.Contains(v.Menu(), "部分引擎状态暂时不可用") {
		t.Fatal(err, v.Texts(), v.Menu())
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.manual = &manualHistoryJob{recordID: "row", ctx: ctx, cancel: cancel}
	s.historyTranscribing = true
	v.Frame()
	before, ok := v.AccessByRole(ui.RoleButton, "正在转写…")
	if !ok {
		t.Fatal(v.Texts())
	}
	appleSpeechLocaleCache.Store(library, appleSpeechLocaleCacheEntry{locales: []applespeech.Locale{{Identifier: "en-US", Installed: true}}})
	s.publishRecordedProviders()
	v.Frame()
	if after, ok := v.AccessByRole(ui.RoleButton, "正在转写…"); !ok || after.Bounds != before.Bounds {
		t.Fatal("late inventory moved progress")
	}
	s.cancelManualHistory()
	if len(s.recordedProviders) != 1 || s.recordedStatus != "" {
		t.Fatal("deferred inventory lost")
	}
	p, err := resolveRecordedProvider(t.Context(), s.recordedProviders[0])
	if err != nil || p.recognize == nil {
		t.Fatal("Apple admission should leave the installed check to the opener", err)
	}
	s.closeHistoryPage()
	s.page = pagePlugins
	s.publishRecordedProviders()
	if len(s.recordedProviders) != 0 {
		t.Fatal("late result reopened history")
	}
}

func TestHistoryLocalInventoryReuseAndInvalidation(t *testing.T) {
	prepareAppleSpeechSettingsTest(t, "de-DE")
	root := t.TempDir()
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	model := voicetools.ModelChoice{ID: "fixture", Ready: true}
	local := &voiceTool{id: localASRToolID, sequence: 1, snapshot: voicetools.Snapshot{Models: []voicetools.ModelChoice{model}}}
	s := &shell{page: pageHistory}
	s.cloudProviderStatusesLoaded = true
	s.tools = []*voiceTool{local}
	dir := filepath.Join(root, model.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(localasr.Manifest{ID: model.ID, DisplayName: "模型", Transport: "local_http", Endpoint: "http://127.0.0.1:1/v1/audio/transcriptions", Model: "test", SampleRate: 16000})
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	posts := make(chan func(), 4)
	prepare := func() {
		s.prepareRecordedChoices(func(context.Context) error { t.Error("warm Apple inventory queried"); return nil }, func(f func()) { posts <- f })
	}
	prepare()
	prepare()
	if s.recordedWorkers != 1 {
		t.Fatal("repeated local lookup")
	}
	runHostTask(t, posts)
	if len(s.recordedProviders) != 1 || s.recordedProviders[0].key != "localasr/fixture" {
		t.Fatal("missing model", s.recordedProviders)
	}
	s.closeHistoryPage()
	prepare()
	if s.recordedWorkers != 0 || len(s.recordedProviders) != 1 {
		t.Fatal("warm inventory rescanned")
	}
	local.sequence++
	local.snapshot.Models[0].Ready = false
	prepare()
	if s.recordedWorkers != 0 || len(s.recordedProviders) != 0 {
		t.Fatal("stale local inventory")
	}
}

func TestHistoryCloudSelectedOnlyAndNoAnonymousCustom(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Error("missing authorization")
		}
		_, _ = w.Write([]byte(`{"text":"完成"}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	cfg := openaispeech.Config{BaseURL: srv.URL + "/v1", Model: "example"}
	settings := cloudSpeechSettings{Provider: customProvider.key, Batch: map[string]openaispeech.Config{customProvider.key: cfg}}
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	account := openAISpeechAccount(cfg)
	store := historyCountingStore{speechTestSecrets{account: "fixture-key"}, map[string]int{}}
	list := cloudInventory(dir, settings, store, nil).recorded
	if len(list) != 1 || list[0].key != customProvider.key {
		t.Fatal(list)
	}
	clear(store.calls)
	recognize := recordedCloudRecognizer(path, list[0], store)
	result, err := recognize(t.Context(), 16000, []int16{1, 2})
	if err != nil || result.text != "完成" || requests.Load() != 1 || len(store.calls) != 1 || store.calls[account] != 1 {
		t.Fatal("custom admission", err, requests.Load(), store.calls)
	}
	delete(store.speechTestSecrets, account)
	if _, err := recognize(t.Context(), 16000, []int16{1}); !errors.Is(err, errProviderChanged) || requests.Load() != 1 {
		t.Fatal("anonymous upload", err, requests.Load())
	}
}

func TestHistoryCloudLegacySeedUsesOneFreshRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, cloudSpeechSettingsFilename)
	settings := cloudSpeechSettings{Provider: seedProvider.key}
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	cfg, _ := (volcasr.Config{}).Normalize()
	account := volcASRAccount(cfg)
	store := historyCountingStore{speechTestSecrets{account: "app\ntoken"}, map[string]int{}}
	list := cloudInventory(dir, settings, nil, store).recorded
	if len(list) != 1 || store.calls[account] != 1 {
		t.Fatal("legacy lookup", list, store.calls)
	}
	recognize := recordedCloudRecognizer(path, list[0], store)
	store.speechTestSecrets[account] = "app\nrotated"
	_, err := recognize(t.Context(), 16000, []int16{1, 2})
	if !errors.Is(err, errProviderChanged) || len(store.calls) != 1 || store.calls[account] != 2 {
		t.Fatal("legacy rotation", err, store.calls)
	}
}
