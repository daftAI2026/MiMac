package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

func TestHistoryAllRecordingsPermitManualRetry(t *testing.T) {
	for _, fragment := range []bool{false, true} {
		row := historyPanelEntry{Text: "已有正文", RecordingAvailable: true, RecordingIncomplete: fragment}
		if !row.permitsRetranscription() {
			t.Errorf("blocked recording fragment=%v", fragment)
		}
		row.RecordingAvailable = false
		if row.permitsRetranscription() {
			t.Fatal("missing WAV")
		}
	}
}

func TestHistoryRecordedPCMRateAndLimit(t *testing.T) {
	p := recordedProvider{recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode, maxSamples: 4}, recognize: func(_ context.Context, rate int, s []int16) (dictationFinal, error) {
		if rate != 16000 || !slices.Equal(s, []int16{-2, 0, 2, 2}) {
			t.Errorf("pcm %d %v", rate, s)
		}
		return dictationFinal{text: "识别"}, nil
	}}
	b := append(make([]byte, pcmWAVHeaderSize), 254, 255, 2, 0)
	gate := make(chan struct{}, 1)
	if _, err := transcribeHistoryWAV(t.Context(), gate, 8000, b, p); err != nil {
		t.Fatal(err)
	}
	if _, err := transcribeHistoryWAV(t.Context(), gate, 8000, append(b, 0, 0), p); !errors.Is(err, errRecordingTooLong) {
		t.Fatal(err)
	}
}

func TestHistoryBodySelectionRevision(t *testing.T) {
	s := &shell{page: pageHistory}
	body := "中文🙂跨行正文" + " 软换行中文🙂软换行中文🙂软换行中文🙂软换行中文🙂软换行中文🙂软换行中文🙂软换行中文🙂软换行中文🙂"
	row := historyPanelEntry{ID: "a", Text: body}
	s.mergeHistoryRow(row)
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 500, 500)
	box, ok := v.Find(body)
	if !ok {
		t.Fatal(v.Texts())
	}
	v.Press(box.X+1, box.Y+5)
	v.Move(box.X+box.W, box.Y+box.H+40)
	v.Release(box.X+box.W, box.Y+box.H+40)
	v.Key(ui.Cmd, ui.KeyC)
	if v.Clipboard() != body {
		t.Fatalf("selection %q", v.Clipboard())
	}
	v.SetClipboard("untouched")
	row.Text += "新稿"
	s.mergeHistoryRow(row)
	v.Frame()
	v.Key(ui.Cmd, ui.KeyC)
	if v.Clipboard() != "untouched" {
		t.Fatal("stale selection")
	}
}

func TestHistoryManualCommitsOnlyCurrentJob(t *testing.T) {
	for _, outcome := range []string{"success", "cancel", "stale", "generation", "empty", "delete", "failure", "limited", "silent"} {
		t.Run(outcome, func(t *testing.T) {
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			pcm := []int16{1, 2}
			if outcome == "silent" {
				clear(pcm)
			}
			if err = store.Save(dictationhistory.Record{ID: "one", ToolName: "原始", Transcript: "原稿"}, &dictationhistory.WAV{SampleRate: 8000, Samples: pcm, Incomplete: true}); err != nil {
				t.Fatal(err)
			}
			r, _ := store.Get("one")
			s := &shell{page: pageHistory}
			s.preferencesState.value.KeepDictationText = true
			s.historyRows = []historyPanelEntry{historyRow(r)}
			s.historyJobs = newHistoryJobQueue()
			tasks := make(chan func(), 10)
			s.audioPost = func(f func()) { tasks <- f }
			s.clipboardWrite = func(string) error { t.Fatal("unexpected clipboard"); return nil }
			var inventory cloudProviderInventory
			inventory.add(cloudSpeechSelection{provider: openAIProvider, batch: openaispeech.Config{Model: "whisper-1"}}, "test-key")
			p := inventory.recorded[0]
			p.recognize = func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
				if outcome == "silent" {
					t.Error("sent silence")
				}
				if outcome == "limited" {
					return dictationFinal{}, openaispeech.ErrRateLimited
				}
				if outcome == "generation" {
					t.Error("stale configuration sent audio")
				}
				if outcome == "empty" {
					return dictationFinal{text: "  "}, nil
				}
				if outcome == "failure" {
					return dictationFinal{}, errors.New("failed")
				}
				return dictationFinal{text: "新版"}, nil
			}
			s.recordedProviders = []recordedProvider{p}
			s.resolveRecorded = func(context.Context, recordedProvider) (recordedProvider, error) {
				q := p
				if outcome == "generation" {
					q.generation = "v2"
				}
				return q, nil
			}
			s.startManualHistory("one", p.key, p.generation)
			runHistoryJobForTest(t, s.historyJobs, store)
			runHostTask(t, tasks)
			want := "原稿"
			if outcome == "silent" && s.historyError != "录音为静音，未发送" {
				t.Fatal(s.historyError)
			}
			if outcome == "limited" && s.historyError != "服务请求过于频繁，已保留原稿。" {
				t.Fatal(s.historyError)
			}
			if !slices.Contains([]string{"generation", "empty", "failure", "limited", "silent"}, outcome) {
				if !s.historyTranscribing() {
					t.Fatal("became idle before store ack")
				}
				switch outcome {
				case "cancel":
					s.closeHistoryPage()
				case "delete":
					s.historyPanelActions().DeleteEntry("one")
				case "stale":
					if err = store.UpdateTranscript("one", "更新", dictationhistory.TranscriptSourceProvider); err != nil {
						t.Fatal(err)
					}
					want = "更新"
				case "success":
					want = "新版"
				}
				runHistoryJobForTest(t, s.historyJobs, store)
				runHostTask(t, tasks)
			}
			if s.historyTranscribing() {
				t.Fatal("stuck busy")
			}
			got, err := store.Get("one")
			if err != nil || got.Transcript != want || !got.AudioIncomplete || got.ToolName != "原始" {
				t.Fatalf("%+v %v", got, err)
			}
			if outcome == "success" && (got.TranscriptSource != dictationhistory.TranscriptSourceManual || got.TranscriptRecognizer != "Whisper · OpenAI" || got.TranscriptPluginID != p.key) {
				t.Fatal(got)
			}
		})
	}
}

func TestRecordedLocalChoiceDistinguishesManagedAndImportedNames(t *testing.T) {
	model, ok := localasr.RecommendedModel("whisper-large-v3-turbo")
	if !ok {
		t.Fatal("missing Whisper model")
	}
	managed := recordedLocalChoice(&localasr.Plugin{Manifest: model.ManagedManifest()})
	imported := model.ManifestTemplate()
	imported.DisplayName = "我的离线听写"
	custom := recordedLocalChoice(&localasr.Plugin{Manifest: imported})
	if managed.name != "Whisper Large V3 Turbo · 本机" || custom.name != imported.DisplayName || managed.generation == custom.generation {
		t.Fatalf("managed = %+v, imported = %+v", managed, custom)
	}
}

func TestHistoryRecordedLocalNoRouteAndMultipleModels(t *testing.T) {
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("model") != "second" {
			t.Error("wrong model")
		}
		_, _ = w.Write([]byte(`{"text":"回环结果"}`))
	}))
	defer server.Close()
	for _, id := range []string{"first", "second"} {
		dir := filepath.Join(root, id)
		testutil.NoError(t, os.Mkdir(dir, 0700))
		b, _ := json.Marshal(localasr.Manifest{ID: id, DisplayName: id, Transport: "local_http", Endpoint: server.URL + "/v1/audio/transcriptions", Model: id, SampleRate: 16000})
		testutil.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0600))
	}
	path := filepath.Join(root, "selected")
	testutil.NoError(t, os.WriteFile(path, []byte("first"), 0600))
	t.Setenv("MIMAC_LOCAL_ASR_DIR", root)
	providers := recordedLocalProviders(t.Context(), root, nil)
	if len(providers) != 2 || providers[1].key != "localasr/second" || providers[1].maxSamples != 120*16000 {
		t.Fatalf("providers %+v", providers)
	}
	p, err := resolveRecordedProvider(t.Context(), providers[1])
	testutil.NoError(t, err)
	final, err := p.recognize(t.Context(), 16000, []int16{1, 2})
	if err != nil || final.text != "回环结果" {
		t.Fatal(err, final.text)
	}
	if selected, err := os.ReadFile(path); err != nil || string(selected) != "first" {
		t.Fatal("changed global model")
	}
	testutil.NoError(t, os.Remove(filepath.Join(root, "second", "plugin.json")))
	if _, err = p.recognize(t.Context(), 16000, []int16{1}); err == nil {
		t.Fatal("accepted missing manifest")
	}
}

func TestHistorySelectionTracksRecordOnHeaderAndInsertion(t *testing.T) {
	s := &shell{page: pageHistory}
	row := historyPanelEntry{ID: "b", Text: "选择这一行🙂"}
	s.mergeHistoryRow(row)
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 720, 600)
	testutil.NoError(t, v.Click(row.Text))
	v.Key(ui.Cmd, ui.KeyA)
	s.historyError = "提示"
	s.mergeHistoryRow(historyPanelEntry{ID: "z", Text: "新记录"})
	v.Frame()
	v.Key(ui.Cmd, ui.KeyC)
	if v.Clipboard() != row.Text {
		t.Fatalf("changed selection after insertion %q", v.Clipboard())
	}
	s.historyRows = s.historyRows[:1]
	v.SetClipboard("unchanged")
	v.Frame()
	v.Key(ui.Cmd, ui.KeyC)
	if v.Clipboard() != "unchanged" {
		t.Fatal("selection moved to another row")
	}
}

func TestHistoryActionLabels(t *testing.T) {
	local := recordedProvider{recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}, kind: "local", name: "模型一"}
	cloud := recordedProvider{recordedCapability: recordedCapability{protocol: multipartWAV, modes: manualMode}, kind: "cloud", name: "云端二"}
	for _, tc := range []struct {
		providers []recordedProvider
		want      string
	}{
		{nil, "配置转写引擎"}, {[]recordedProvider{local}, "重新转写"}, {[]recordedProvider{cloud}, "重新转写"}, {[]recordedProvider{local, cloud}, "重新转写"},
	} {
		v := ui.NewTester(func(c *ui.Context) {
			historyEntryCard(c, appAppearance(false, 0), nil, historyPanelActions{Providers: tc.providers, Retranscribe: func(string, string, string) {}}, historyPanelEntry{ID: "test", RecordingAvailable: true, Text: "已识别"}, false, false)
		}, 700, 300)
		if !v.HasText(tc.want) {
			t.Error(v.Texts())
		}
	}
}

func TestHistoryLongDestinationKeepsOriginalModelVisible(t *testing.T) {
	var inventory cloudProviderInventory
	inventory.add(cloudSpeechSelection{provider: funASRProvider, batch: funASRProvider.batchConfig(openaispeech.Config{})}, "test-key")
	const original = "Whisper Large V3 Turbo · Groq"
	const send = "发送至Fun-ASR-Flash（2026-06-15） 阿里云百炼转写片段"
	for _, size := range []int{-1, 0, 1} {
		s := &shell{page: pageHistory}
		s.recordedProviders = inventory.recorded
		s.historyRows = []historyPanelEntry{{ID: "row", ToolName: original, Text: "正文", RecordingAvailable: true, RecordingIncomplete: true}}
		a := appAppearance(false, size)
		var scroll ui.ScrollState
		var originalWidth float32
		compact := historyModelName(original)
		v := ui.NewTester(func(c *ui.Context) {
			originalWidth, _ = c.MeasureText(0, ui.Span{Text: compact, Font: a.theme.Font, Size: a.fonts.caption})
			s.historySettings(c, a, &scroll)
		}, int(windowMinWidth-sidebarWidth), 400)
		body, ok := v.Find("正文")
		if !ok {
			t.Fatal(v.Texts())
		}
		if err := v.Click("转写片段"); err != nil || len(v.Menu()) != 1 || v.Menu()[0] != send {
			t.Fatal(err, v.Menu())
		}
		for label, width := range map[string]float32{compact: originalWidth, "转写片段": 26, "更多操作": 26} {
			box, ok := v.Find(label)
			if !ok || box.W+1 < width || box.X < body.X || box.X+box.W > body.X+body.W || box.Y < body.Y+body.H {
				t.Fatalf("size %d: %q needs %.1f, got %+v below %+v", size, label, width, box, body)
			}
		}
	}
}

func TestHistoryCanceledResultCannotClearNewBusy(t *testing.T) {
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	if err = store.Save(dictationhistory.Record{ID: "entry", Transcript: "旧稿"}, &dictationhistory.WAV{SampleRate: 16000, Samples: []int16{2}}); err != nil {
		t.Fatal(err)
	}
	r, _ := store.Get("entry")
	s := &shell{page: pageHistory}
	tasks := make(chan func(), 4)
	s.audioPost = func(f func()) { tasks <- f }
	s.historyRows = []historyPanelEntry{historyRow(r)}
	s.historyJobs = newHistoryJobQueue()
	entered, release := make(chan struct{}), make(chan struct{})
	p := recordedProvider{recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}, key: "local", generation: "1", name: "测试", kind: "local", recognize: func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
		close(entered)
		<-release
		return dictationFinal{text: "迟到"}, nil
	}}
	s.recordedProviders = []recordedProvider{p}
	s.resolveRecorded = func(context.Context, recordedProvider) (recordedProvider, error) { return p, nil }
	s.startManualHistory(r.ID, p.key, p.generation)
	runHistoryJobForTest(t, s.historyJobs, store)
	<-entered
	s.stopAutomaticDictationFallback()
	if s.manual == nil || s.manual.ctx.Err() != nil {
		t.Fatal("automatic toggle canceled a manual job")
	}
	s.cancelManualHistory()
	s.startManualHistory(r.ID, p.key, p.generation)
	current := s.manual
	close(release)
	runHostTask(t, tasks)
	if !s.historyTranscribing() || current == nil || s.manual != current || historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("old completion affected new job")
	}
	s.closeHistoryPage()
	runHistoryJobForTest(t, s.historyJobs, store)
	runHostTask(t, tasks)
	if s.recordedWorkers != 0 || s.historyTranscribing() || historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("unjoined canceled job")
	}
}

func TestHistoryBodyNativeMultiClickAndOffscreenDrag(t *testing.T) {
	body := "Hello 中文🙂\n第二行听写正文"
	for _, clicks := range []int{0, 2, 3} {
		v := ui.NewTester(func(c *ui.Context) {
			historyEntryCard(c, appAppearance(false, 0), nil, historyPanelActions{}, historyPanelEntry{ID: "a", Text: body}, false, false)
		}, 400, 240)
		b, ok := v.Find(body)
		if !ok {
			t.Fatal(v.Texts())
		}
		want := body
		if clicks == 0 {
			v.Press(b.X+1, b.Y+6)
			v.Move(440, 345)
			v.Release(440, 345)
		} else {
			for range clicks {
				v.ClickAt(b.X+9, b.Y+7)
			}
			want = "Hello"
			if clicks == 3 {
				want = "Hello 中文🙂\n"
			}
		}
		v.Key(ui.Cmd, ui.KeyC)
		if v.Clipboard() != want {
			t.Errorf("clicks %d copied %q", clicks, v.Clipboard())
		}
	}
}

func TestHistoryMenuChecksOnlySnapshotThenChecksGateAgain(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	pcm := make([]int16, 80)
	pcm[79] = 1
	testutil.NoError(t, store.Save(dictationhistory.Record{ID: "one", Transcript: "old"}, &dictationhistory.WAV{SampleRate: 8000, Samples: pcm}))
	r, err := store.Get("one")
	testutil.NoError(t, err)
	s := &shell{page: pageHistory}
	s.historyJobs = newHistoryJobQueue()
	row := historyRow(r)
	s.historyRows = []historyPanelEntry{row}
	for _, p := range []speechProvider{{}, elevenLabsProvider, groqProvider} {
		s.recordedProviders = append(s.recordedProviders, recordedProvider{kind: "cloud", key: p.key, name: p.name, recordedCapability: recordedCloudCapability(cloudSpeechSelection{provider: p, batch: p.batchConfig(openaispeech.Config{})})})
	}
	// An unsupported entry and a 100 ms minimum must both be excluded.
	providers, err := row.providersForRecording(s.recordedProviders)
	if err != nil || len(providers) != 1 || providers[0].key != groqProvider.key {
		t.Fatalf("providers %+v %v", providers, err)
	}
	s.startManualHistory("one", elevenLabsProvider.key, "")
	if s.manual != nil || historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("rejected choice queued")
	}
	testutil.NoError(t, os.Rename(filepath.Join(root, "one"), filepath.Join(root, "moved")))
	var scroll ui.ScrollState
	v := ui.NewTester(func(c *ui.Context) { s.historySettings(c, appAppearance(false, 0), &scroll) }, 900, 400)
	if err := v.Click("重新转写"); err != nil || len(v.Menu()) != 1 || v.Menu()[0] != "发送至Groq转写" {
		t.Fatal(v.Texts())
	}
	testutil.NoError(t, os.Rename(filepath.Join(root, "moved"), filepath.Join(root, "one")))
	posts := make(chan func(), 1)
	s.audioPost = func(f func()) { posts <- f }
	s.resolveRecorded = func(context.Context, recordedProvider) (recordedProvider, error) {
		p := providers[0]
		p.maxSamples = 159
		p.recognize = func(context.Context, int, []int16) (dictationFinal, error) {
			t.Error("sent after gate")
			return dictationFinal{}, nil
		}
		return p, nil
	}
	testutil.NoError(t, v.ChooseMenuItem("发送至Groq转写"))
	runHistoryJobForTest(t, s.historyJobs, store)
	runHostTask(t, posts)
	if s.manual != nil || s.historyError == "" || historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("gate failure was lost")
	}
}

func TestManualHistoryRejectsChangesBeforeWorkerAdmission(t *testing.T) {
	for _, change := range []string{"source", "new-press", "new-size", "new-rate", "same-size-file"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			store, err := dictationhistory.Open(root, dictationhistory.Options{})
			testutil.NoError(t, err)
			row := dictationhistory.Record{ID: "row", Transcript: "same"}
			wav := dictationhistory.WAV{SampleRate: 16000, Samples: []int16{1, 2}}
			testutil.NoError(t, store.Save(row, &wav))
			record, err := store.Get(row.ID)
			testutil.NoError(t, err)
			s := &shell{page: pageHistory}
			s.historyRows = []historyPanelEntry{historyRow(record)}
			s.historyJobs = newHistoryJobQueue()
			posts := make(chan func(), 1)
			s.audioPost = func(f func()) { posts <- f }
			p := recordedProvider{kind: "local", key: "test", generation: "1", recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode}}
			s.recordedProviders = []recordedProvider{p}
			s.resolveRecorded = func(context.Context, recordedProvider) (recordedProvider, error) {
				t.Error("a different row reached provider resolution")
				return recordedProvider{}, errProviderChanged
			}
			s.startManualHistory(row.ID, p.key, p.generation)
			if change == "same-size-file" {
				path := filepath.Join(root, row.ID, "audio.wav")
				info, err := os.Stat(path)
				testutil.NoError(t, err)
				data, err := os.ReadFile(path)
				testutil.NoError(t, err)
				data[len(data)-1] ^= 1
				testutil.NoError(t, os.WriteFile(path+".tmp", data, 0600))
				testutil.NoError(t, os.Chtimes(path+".tmp", info.ModTime(), info.ModTime()))
				testutil.NoError(t, os.Rename(path+".tmp", path))
			} else if change == "source" {
				testutil.NoError(t, store.UpdateTranscript(row.ID, row.Transcript, dictationhistory.TranscriptSourceManual))
			} else {
				testutil.NoError(t, store.Delete(row.ID))
				row.StartedAt = record.StartedAt
				switch change {
				case "new-press":
					row.StartedAt = record.StartedAt.Add(-1)
				case "new-rate":
					wav.SampleRate = 8000
				case "new-size":
					wav.Samples = append(wav.Samples, 3)
				}
				testutil.NoError(t, store.Save(row, &wav))
			}
			runHistoryJobForTest(t, s.historyJobs, store)
			runHostTask(t, posts)
			if s.manual != nil || s.recordedWorkers != 0 || s.historyError != "记录已更改，未替换文字。" {
				t.Fatalf("stale job: %q workers=%d", s.historyError, s.recordedWorkers)
			}
		})
	}
}
