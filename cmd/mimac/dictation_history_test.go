// [INPUT] Synthetic press receipts and stored dictation records.
// [OUTPUT] Regression coverage for per-press concrete tool names and history presentation.
// [POS] Dictation history capture tests. Update CLAUDE.md with this contract.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

func popHistoryJobForTest(queue *historyJobQueue) (historyJob, bool) {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if len(queue.jobs) == 0 {
		return historyJob{}, false
	}
	job := queue.jobs[0]
	queue.jobs[0] = historyJob{}
	queue.jobs = queue.jobs[1:]
	return job, true
}

func runHistoryJobForTest(t *testing.T, queue *historyJobQueue, store *dictationhistory.Store) {
	t.Helper()
	job, ok := popHistoryJobForTest(queue)
	if !ok {
		t.Fatal("missing history job")
	}
	job.run(store, nil)
	queue.finish(job)
}

func historyJobCountForTest(queue *historyJobQueue) int {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	return len(queue.jobs)
}

func fillHistoryQueueForTest(t *testing.T, queue *historyJobQueue, count int, audioBytes int) {
	t.Helper()
	for i := 0; i < count; i++ {
		if !queue.enqueue(func(*dictationhistory.Store, error) {}, audioBytes) {
			t.Fatalf("failed to enqueue test history job %d", i)
		}
	}
}

// Exercise the same completion and update functions used by the live audio
// host. Run storage jobs synchronously against the test's private directory.
func TestHistoryPressOwnsOneRecordingAndOneFinal(t *testing.T) {
	s := &shell{}
	s.audioPost = func(f func()) { f() }
	s.historyJobs = newHistoryJobQueue()
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	if !s.preferencesState.value.KeepDictationText || !s.preferencesState.value.KeepDictationAudio {
		t.Fatal("fresh install must enable both history options")
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	run := func() {
		t.Helper()
		runHistoryJobForTest(t, s.historyJobs, store)
	}
	s.tools = builtInVoiceTools()
	s.currentVoiceTool = "voice-doubao"
	s.setHistoryRetention(true, true)
	s.setHistoryRetention(false, true)
	s.liveAudio.toolID = "" // No external observer or focus in this fixture.
	first := s.beginHistoryPress(bridge.SessionToken{})
	second := s.beginHistoryPress(bridge.SessionToken{})
	if first.id == second.id {
		t.Fatal("two presses shared an id")
	}
	s.finishDictationOutput(bridge.SessionToken{}, first, audiosession.Completion{Recording: &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{3, 7, 9}}}, nil)
	run()
	rec, err := store.Get(first.id)
	if err != nil || rec.Transcript != "" || !rec.HasAudio() || rec.ToolID != "voice-doubao" {
		t.Fatalf("external result before commit: %+v %v", rec, err)
	}
	s.updateHistoryTranscript(first, dictationFinal{text: "合成一", source: dictationhistory.TranscriptSourceEditorCommit})
	run()
	s.finishDictationOutput(bridge.SessionToken{}, second, audiosession.Completion{Transcript: &audiosession.Transcript{Text: "合成二"}}, nil)
	run()
	run() // Separate copy-only receipt.
	records, err := store.List()
	if err != nil || len(records) != 2 {
		t.Fatal("two presses must remain separate", err)
	}
	rec, err = store.Get(first.id)
	if err != nil || rec.Transcript != "合成一" || !rec.HasAudio() || rec.TranscriptSource != dictationhistory.TranscriptSourceEditorCommit {
		t.Fatal("late commit lost or moved")
	}
	rec, err = store.Get(second.id)
	if err != nil || rec.Transcript != "合成二" || rec.HasAudio() {
		t.Fatal("prior audio attached to next press")
	}
	if err = store.Delete(first.id); err != nil {
		t.Fatal(err)
	}
	s.updateHistoryTranscript(first, dictationFinal{text: "迟到", source: dictationhistory.TranscriptSourceUserLocal})
	run()
	if _, err = store.Get(first.id); err == nil {
		t.Fatal("deleted record resurrected")
	}
	p := s.beginHistoryPress(bridge.SessionToken{})
	s.setHistoryRetention(true, false)
	s.setHistoryRetention(false, false)
	s.setHistoryRetention(false, true)
	s.finishDictationOutput(bridge.SessionToken{}, p, audiosession.Completion{Transcript: &audiosession.Transcript{Text: "不可回填"}}, nil)
	if historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("reactivation retained an earlier press")
	}
}

func TestHistoryPressPersistsConcreteLocalRecognizerCapturedAtPressStart(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	tool := &voiceTool{
		id: localASRToolID, name: "本机离线语音识别", active: true, directText: true,
		snapshot: voicetools.Snapshot{
			State: voicetools.Ready, ModelID: "whisper-large-v3", Source: "Imported Whisper Name",
			Models: []voicetools.ModelChoice{{ID: "whisper-large-v3", Name: "Fixture Catalog Name", Ready: true, Imported: true}},
		},
	}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	s.audioPost = func(post func()) { post() }
	s.historyJobs = newHistoryJobQueue()
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(bridge.SessionToken{})
	if p == nil {
		t.Fatal("history was not captured for the press")
	}
	if p.toolName != "Imported Whisper Name" {
		t.Fatalf("press captured tool name %q, want the ready recognizer source", p.toolName)
	}
	tool.snapshot.ModelID, tool.snapshot.Source = "other-model", "Later selection"
	s.finishDictationOutput(bridge.SessionToken{}, p, audiosession.Completion{
		Transcript: &audiosession.Transcript{Text: "本次本机听写"},
	}, nil)
	runHistoryJobForTest(t, s.historyJobs, store)
	record, err := store.Get(p.id)
	if err != nil || record.ToolID != localASRToolID || record.ToolName != "Imported Whisper Name" || record.TranscriptRecognizer != record.ToolName {
		t.Fatalf("saved history target = %q / %q, err=%v", record.ToolID, record.ToolName, err)
	}
}

func TestHistoryPressPersistsConcreteCloudProviderCapturedAtPressStart(t *testing.T) {
	root := t.TempDir()
	mygo.App.SetPath(mygo.PathUserData, root)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	settingsPath := filepath.Join(root, cloudSpeechSettingsFilename)
	cfg := siliconProvider.batchConfig(openaispeech.Config{})
	cfg.Model = "TeleAI/TeleSpeechASR"
	settings := cloudSpeechSettings{Provider: siliconProvider.key, Batch: map[string]openaispeech.Config{siliconProvider.key: cfg}}
	testutil.NoError(t, settings.save(settingsPath))
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	tool := &voiceTool{id: openAISpeechToolID, name: "云端语音供应商", active: true, directText: true}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}, currentVoiceTool: tool.id}}
	s.audioPost = func(post func()) { post() }
	s.historyJobs = newHistoryJobQueue()
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(bridge.SessionToken{})
	if p == nil {
		t.Fatal("history was not captured for the cloud press")
	}
	if p.toolName != "TeleSpeechASR · 硅基流动" {
		t.Fatalf("press captured provider name %q, want the selected model", p.toolName)
	}
	settings.Batch[siliconProvider.key] = siliconProvider.batchConfig(openaispeech.Config{})
	testutil.NoError(t, settings.save(settingsPath))
	tool.sequence++
	if got := s.voiceToolSelectionName(tool); got != "SenseVoice Small · 硅基流动" {
		t.Fatalf("new selection = %q", got)
	}
	s.finishDictationOutput(bridge.SessionToken{}, p, audiosession.Completion{
		Transcript: &audiosession.Transcript{Text: "本次云端听写"},
	}, nil)
	runHistoryJobForTest(t, s.historyJobs, store)
	record, err := store.Get(p.id)
	if err != nil || record.ToolID != openAISpeechToolID || record.ToolName != "TeleSpeechASR · 硅基流动" || record.TranscriptRecognizer != record.ToolName {
		t.Fatalf("saved history target = %q / %q, err=%v", record.ToolID, record.ToolName, err)
	}
}

func TestHistoryRowRecoversLegacyConcreteNamesOnlyFromProviderReceipts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		record dictationhistory.Record
		want   string
	}{
		{
			name: "stored model survives later retranscription",
			record: dictationhistory.Record{
				ToolID: openAISpeechToolID, ToolName: "阿里云百炼 · Qwen3-ASR-Flash", TranscriptSource: dictationhistory.TranscriptSourceManual,
				TranscriptRecognizer: "TeleSpeechASR · 硅基流动", TranscriptPluginID: siliconProvider.key,
			}, want: "阿里云百炼 · Qwen3-ASR-Flash",
		},
		{
			name: "cloud provider",
			record: dictationhistory.Record{
				ToolID: openAISpeechToolID, ToolName: "云端语音供应商", TranscriptSource: dictationhistory.TranscriptSourceProvider,
				TranscriptRecognizer: "Groq", TranscriptPluginID: openAISpeechToolID,
			}, want: "Groq",
		},
		{
			name: "local model",
			record: dictationhistory.Record{
				ToolID: localASRToolID, ToolName: "本机离线语音识别", TranscriptSource: dictationhistory.TranscriptSourceProvider,
				TranscriptRecognizer: "Imported Whisper Name", TranscriptPluginID: "localasr/fixture",
			}, want: "Imported Whisper Name",
		},
		{
			name: "fallback recognizer stays secondary",
			record: dictationhistory.Record{
				ToolID: wetypeVoiceToolID, ToolName: "微信输入法", TranscriptSource: dictationhistory.TranscriptSourceFallback,
				TranscriptRecognizer: "Apple 语音识别", TranscriptPluginID: appleSpeechToolID,
			}, want: "微信输入法",
		},
		{
			name: "manual recognizer stays secondary",
			record: dictationhistory.Record{
				ToolID: openAISpeechToolID, ToolName: "云端语音供应商", TranscriptSource: dictationhistory.TranscriptSourceManual,
				TranscriptRecognizer: "Apple 语音识别", TranscriptPluginID: appleSpeechToolID,
			}, want: "云端语音供应商",
		},
		{
			name: "unproven provider metadata",
			record: dictationhistory.Record{
				ToolID: openAISpeechToolID, ToolName: "云端语音供应商", TranscriptSource: dictationhistory.TranscriptSourceProvider,
				TranscriptRecognizer: "Groq", TranscriptPluginID: appleSpeechToolID,
			}, want: "云端语音供应商",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storedName := tc.record.ToolName
			got := historyRow(tc.record).ToolName
			if got != tc.want {
				t.Fatalf("history tool display name = %q, want %q", got, tc.want)
			}
			if tc.record.ToolName != storedName {
				t.Fatal("display recovery changed the stored record")
			}
		})
	}
}

func TestHistoryRetentionChoicesAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  bool
		audio bool
	}{
		{name: "off"},
		{name: "text only", text: true},
		{name: "audio only", audio: true},
		{name: "both", text: true, audio: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{}
			s.audioPost = func(f func()) { f() }
			s.historyJobs = newHistoryJobQueue()
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.KeepDictationText = tc.text
			s.preferencesState.value.KeepDictationAudio = tc.audio
			p := s.beginHistoryPress(bridge.SessionToken{})
			if !tc.text && !tc.audio {
				if p != nil || historyJobCountForTest(s.historyJobs) != 0 {
					t.Fatal("retention disabled but started a history job")
				}
				return
			}
			root := t.TempDir()
			store, err := dictationhistory.Open(root, dictationhistory.Options{})
			testutil.NoError(t, err)
			pcm := []int16{211, -400, 300}
			s.finishDictationOutput(bridge.SessionToken{}, p, audiosession.Completion{
				Transcript: &audiosession.Transcript{Text: "合成验收"},
				Recording:  &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: pcm},
			}, nil)
			if historyJobCountForTest(s.historyJobs) != 1+boolNumber(tc.text) {
				t.Fatal("missing completion")
			}
			runHistoryJobForTest(t, s.historyJobs, store)
			if tc.text {
				runHistoryJobForTest(t, s.historyJobs, store)
			}
			reopened, err := dictationhistory.Open(root, dictationhistory.Options{})
			testutil.NoError(t, err)
			record, err := reopened.Get(p.id)
			if err != nil || record.HasAudio() != tc.audio || (record.Transcript == "合成验收") != tc.text {
				t.Fatalf("unexpected persisted choices: text=%t audio=%t err=%v", record.Transcript != "", record.HasAudio(), err)
			}
			if (record.Outcome.Delivery == dictationhistory.DeliveryAvailable) != tc.text || (record.Outcome.Reason == dictationhistory.ReasonTextNotRetained) != (!tc.text && tc.audio) {
				t.Fatal(record.Outcome)
			}
			if !tc.text && record.Transcript != "" {
				t.Fatal("text saved after opting out")
			}
			for _, sample := range pcm {
				if sample != 0 {
					t.Fatal("finished PCM still held")
				}
			}
		})
	}
}

func TestFailedPressPersistsCapturedIncompleteAudioWithoutInventingFinal(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{}
	s.audioPost = func(f func()) { f() }
	s.historyJobs = newHistoryJobQueue()
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	pcm := &audiosession.ReceiverPCM{
		Token: p.token, SampleRate: 16000, Status: audiosession.PCMHistorySourceIncomplete,
		Samples: []int16{144, -301, 778},
	}
	cause := errors.New("sink failed after source PCM was read")
	s.finishDictationOutput(p.token, p, audiosession.Completion{
		Event: bridge.SourceFailed(p.token), Err: cause, SourcePCMRead: true,
		PCMReceipt: audiosession.PCMReceipt{SampleRate: 16000, SourceSamples: 3, Cutoff: true},
		Recording:  pcm,
	}, nil)
	if historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("failed press with retained source PCM was not queued")
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	record, err := store.Get(p.id)
	if err != nil || record.Transcript != "" || record.TranscriptState != dictationhistory.TranscriptUnavailable || !record.HasAudio() || !record.AudioIncomplete {
		t.Fatalf("failed press history = %+v, %v; want unavailable text and retained source audio", record, err)
	}
	wav, rate, err := store.ReadWAV(p.id)
	if err != nil || rate != 16000 || len(wav) != pcmWAVHeaderSize+6 ||
		int16(binary.LittleEndian.Uint16(wav[pcmWAVHeaderSize:])) != 144 ||
		int16(binary.LittleEndian.Uint16(wav[pcmWAVHeaderSize+2:])) != -301 ||
		int16(binary.LittleEndian.Uint16(wav[pcmWAVHeaderSize+4:])) != 778 {
		t.Fatalf("retained incomplete WAV = %v, %d Hz, %v", wav, rate, err)
	}
	for _, sample := range pcm.Samples {
		if sample != 0 {
			t.Fatalf("completion retained samples after history transfer: %v", pcm.Samples)
		}
	}
}

func TestHistoryCopiesReceiverOwnedPCMBeforeAsyncPersistence(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{}
	s.audioPost = func(f func()) { f() }
	s.historyJobs = newHistoryJobQueue()
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	receiver := &audiosession.ReceiverPCM{
		Token: p.token, SampleRate: 16000, Status: audiosession.PCMHistorySourceIncomplete,
		Samples: []int16{55, -89, 144},
	}
	s.finishDictationOutput(p.token, p, audiosession.Completion{
		Event: bridge.SourceFailed(p.token), Err: errors.New("receiver ended before EOF"),
		SourcePCMRead: true, ReceiverPCM: receiver,
	}, nil)
	if !p.saved || historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("receiver-owned PCM did not produce a history save")
	}
	if want := []int16{55, -89, 144}; len(receiver.Samples) != len(want) || receiver.Samples[0] != want[0] || receiver.Samples[1] != want[1] || receiver.Samples[2] != want[2] {
		t.Fatalf("history queue mutated the recovery owner's samples: %v", receiver.Samples)
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	record, err := store.Get(p.id)
	if err != nil || !record.HasAudio() || !record.AudioIncomplete {
		t.Fatalf("receiver failure audio state = %+v, %v", record, err)
	}
	if want := []int16{55, -89, 144}; len(receiver.Samples) != len(want) || receiver.Samples[0] != want[0] || receiver.Samples[1] != want[1] || receiver.Samples[2] != want[2] {
		t.Fatalf("asynchronous persistence mutated the recovery owner's samples: %v", receiver.Samples)
	}
}

func TestCompletedPressIsNotDroppedBehindHistoryBacklog(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{}
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	s.preferencesState.value = defaultHostPreferences()
	fillHistoryQueueForTest(t, s.historyJobs, 4, 0)
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	s.finishDictationOutput(p.token, p, audiosession.Completion{
		Transcript: &audiosession.Transcript{Token: p.token, Text: "完整记录"},
	}, nil)
	if !p.saved {
		t.Fatal("full UI/read backlog rejected this completed press's history save")
	}
	if got := historyJobCountForTest(s.historyJobs); got != 6 {
		t.Fatalf("queued jobs = %d, want four old jobs, save and receipt", got)
	}
	for historyJobCountForTest(s.historyJobs) > 0 {
		runHistoryJobForTest(t, s.historyJobs, store)
	}
	if record, err := store.Get(p.id); err != nil || record.Transcript != "完整记录" || record.Outcome.Delivery != dictationhistory.DeliveryAvailable {
		t.Fatalf("backlogged press was not persisted: %+v, %v", record, err)
	}
}

func TestTranscriptUpdateQueuesBehindHistoryBacklog(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{}
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	s.storeHistoryCompletion(p, audiosession.Completion{})
	if !p.saved {
		t.Fatal("initial press record was not accepted")
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	fillHistoryQueueForTest(t, s.historyJobs, 4, 0)
	s.updateHistoryTranscript(p, dictationFinal{text: "已核实的迟到 final", source: dictationhistory.TranscriptSourceEditorCommit})
	if got := historyJobCountForTest(s.historyJobs); got != 5 {
		t.Fatalf("transcript update jobs = %d, want four old jobs plus the final update", got)
	}
	for historyJobCountForTest(s.historyJobs) > 0 {
		runHistoryJobForTest(t, s.historyJobs, store)
	}
	record, err := store.Get(p.id)
	if err != nil || record.Transcript != "已核实的迟到 final" || record.TranscriptSource != dictationhistory.TranscriptSourceEditorCommit {
		t.Fatalf("backlogged same-token final update = %+v, %v", record, err)
	}
}

func TestHistoryAudioQueueIsBoundedAndStillPersistsThePress(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{}
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	s.preferencesState.value = defaultHostPreferences()
	fillHistoryQueueForTest(t, s.historyJobs, 1, maxQueuedHistoryAudioBytes)
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	pcm := &audiosession.ReceiverPCM{
		Token: p.token, SampleRate: 16000, Status: audiosession.PCMHistoryComplete,
		Samples: []int16{17, 29, 43},
	}
	s.finishDictationOutput(p.token, p, audiosession.Completion{
		Transcript: &audiosession.Transcript{Token: p.token, Text: "按键记录保留"}, Recording: pcm,
	}, nil)
	if !p.saved || historyJobCountForTest(s.historyJobs) != 3 {
		t.Fatal("audio backpressure dropped the press metadata")
	}
	if s.historyError == "" {
		t.Fatal("audio backpressure was not surfaced")
	}
	for _, sample := range pcm.Samples {
		if sample != 0 {
			t.Fatalf("rejected audio remained retained: %v", pcm.Samples)
		}
	}
	runHistoryJobForTest(t, s.historyJobs, store) // Release the prior audio reservation.
	runHistoryJobForTest(t, s.historyJobs, store) // Persist the row without the attachment.
	runHistoryJobForTest(t, s.historyJobs, store) // Copy-only receipt.
	record, err := store.Get(p.id)
	if err != nil || record.Transcript != "按键记录保留" || record.HasAudio() {
		t.Fatalf("audio backpressure row = %+v, %v", record, err)
	}
}

func TestHistoryQueueCloseDrainsAcceptedJobs(t *testing.T) {
	queue := newHistoryJobQueue()
	finished := 0
	for range 3 {
		if !queue.enqueue(func(*dictationhistory.Store, error) { finished++ }, 0) {
			t.Fatal("failed to accept history job before close")
		}
	}
	queue.close()
	if queue.enqueue(func(*dictationhistory.Store, error) {}, 0) {
		t.Fatal("accepted new work after close")
	}
	for {
		job, ok := queue.next()
		if !ok {
			break
		}
		job.run(nil, nil)
		queue.finish(job)
	}
	if finished != 3 || historyJobCountForTest(queue) != 0 {
		t.Fatalf("queue closed with unfinished work: finished=%d pending=%d", finished, historyJobCountForTest(queue))
	}
}

func TestHistoryMutationDoesNotPostAfterQueueClose(t *testing.T) {
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	id, err := dictationhistory.NewID()
	testutil.NoError(t, err)
	testutil.NoError(t, store.Save(dictationhistory.Record{ID: id, TranscriptState: dictationhistory.TranscriptUnavailable}, nil))
	posts := 0
	s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(func()) { posts++ }}
	s.historyJobs.close()
	s.historyMutationFinished(store, id, false, nil)
	if posts != 0 {
		t.Fatalf("history UI notification posted after queue close: %d", posts)
	}
}

func TestTextRetentionTogglePreservesActiveCaptionObservation(t *testing.T) {
	s := &shell{}
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.KeepDictationText = true
	s.voiceOverlay.interim.SetEnabled(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &historyPress{text: true, pendingFinal: dictationFinal{text: "合成"}, observed: ctx, cancel: cancel}
	s.historyObserved = p
	s.setHistoryRetention(false, false)
	if ctx.Err() != nil || s.historyObserved != p || p.text || p.pendingFinal.text != "" {
		t.Fatal("disabling storage either interrupted the caption or retained text")
	}
	s.setHistoryRetention(false, true)
	if p.text || ctx.Err() != nil {
		t.Fatal("enabling history mid-press changed the ongoing press")
	}
	if before := s.historyTextEpoch; before != 2 {
		t.Fatalf("retention changes = %d", before)
	}
	s.setHistoryRetention(false, true)
	if s.historyTextEpoch != 2 {
		t.Fatal("unchanged preference invalidated the press")
	}
	s.configureVoiceInterim()
	if ctx.Err() == nil || s.historyObserved != nil {
		t.Fatal("observation remained after both consumers stopped")
	}
}

func TestReleasedHistoryObserverSurvivesSuccessfulGateClose(t *testing.T) {
	host, _, _, _, _ := newTranscriptAudioHost(t, nil)
	audioHost := host.audioSession
	token := xiaomiRouteSessionToken(t, 1)
	observed, cancel := context.WithCancel(context.Background())
	defer cancel()
	press := &historyPress{token: token, observed: observed, cancel: cancel}
	audioHost.historyPresses.Store(token, press)

	testutil.NoError(t, audioHost.Submit(bridge.StopSourceEffect{Token: token}))
	if !press.released.Load() {
		t.Fatal("stop source did not mark the press released")
	}
	host.storeHistoryCompletion(press, audiosession.Completion{})
	if !press.awaitingCommit.Load() {
		t.Fatal("successful completion did not open the editor-commit settlement window")
	}
	testutil.NoError(t, audioHost.Submit(bridge.CloseGateEffect{Token: token}))
	if observed.Err() != nil {
		t.Fatal("successful gate close canceled the released press before its editor commit could settle")
	}
}

func TestReleasedHistoryObserverIsCanceledWithoutSuccessfulCompletion(t *testing.T) {
	host, _, _, _, _ := newTranscriptAudioHost(t, nil)
	audioHost := host.audioSession
	token := xiaomiRouteSessionToken(t, 1)
	observed, cancel := context.WithCancel(context.Background())
	defer cancel()
	press := &historyPress{token: token, observed: observed, cancel: cancel}
	audioHost.historyPresses.Store(token, press)

	testutil.NoError(t, audioHost.Submit(bridge.StopSourceEffect{Token: token}))
	testutil.NoError(t, audioHost.Submit(bridge.CloseGateEffect{Token: token}))
	if observed.Err() == nil {
		t.Fatal("gate close without a successful completion retained the observer")
	}
}

func TestDoubaoEditorReceiptUpdatesAudioHistoryWithoutLocalCaptions(t *testing.T) {
	s, _, _, _, _ := newTranscriptAudioHost(t, nil)
	s.audioPost = func(fn func()) { fn() }
	s.preferencesState.value = defaultHostPreferences()
	s.historyJobs = newHistoryJobQueue()
	s.tools = builtInVoiceTools()
	s.currentVoiceTool = "voice-doubao"
	token := xiaomiRouteSessionToken(t, 1)
	s.liveAudio.toolID = "voice-doubao"
	s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
	if s.voiceOverlay.interim.PartialsEnabled() {
		t.Fatal("fixture unexpectedly enabled local caption fallback")
	}

	var received func()
	s.audioPost = func(fn func()) { received = fn }
	var watchCalls int
	var commit func(string)
	press := s.beginHistoryPressWithObserver(token, func(ctx context.Context, released func() bool, _ func(string), committed func(string), eligible func(bool)) {
		watchCalls++
		if ctx == nil || released == nil || committed == nil || eligible != nil {
			t.Fatal("Doubao observer did not receive the isolated press without a local-caption consumer")
		}
		commit = committed
	})
	if press == nil || !press.text || watchCalls != 1 || commit == nil || s.audioSession.localCaptionFor(token) != nil {
		t.Fatal("text retention did not start the native editor observer without local captions")
	}

	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	runJobs := func() {
		t.Helper()
		for historyJobCountForTest(s.historyJobs) > 0 {
			runHistoryJobForTest(t, s.historyJobs, store)
		}
	}

	audioHost := s.audioSession
	var redeliveries int
	audioHost.deliver = func(bridge.SessionToken, string) (bool, error) {
		redeliveries++
		return false, nil
	}
	audioHost.historyPresses.Store(token, press)
	testutil.NoError(t, audioHost.Submit(bridge.StopSourceEffect{Token: token}))
	if !press.released.Load() {
		t.Fatal("synthetic source release was not recorded")
	}
	s.storeHistoryCompletion(press, audiosession.Completion{Recording: &audiosession.ReceiverPCM{
		Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{12, -34, 56},
	}})
	runJobs()
	record, err := store.Get(press.id)
	if err != nil || !record.HasAudio() || record.TranscriptState != dictationhistory.TranscriptUnobservedInputMethod {
		t.Fatalf("audio-only first save = %+v, %v", record, err)
	}

	testutil.NoError(t, audioHost.Submit(bridge.CloseGateEffect{Token: token}))
	if press.observed.Err() != nil {
		t.Fatal("successful drain canceled the session observer before editor receipt")
	}
	commit("合成输入法提交结果")
	if received == nil {
		t.Fatal("observer failed to hand over verified commit")
	}
	s.stopHistoryObservation()
	received()
	runJobs()
	record, err = store.Get(press.id)
	if err != nil || record.Transcript != "合成输入法提交结果" || record.TranscriptSource != dictationhistory.TranscriptSourceObservedEditor || !record.HasAudio() {
		t.Fatalf("late editor receipt not attached to its audio: %+v, %v", record, err)
	}
	if redeliveries != 0 {
		t.Fatalf("observed editor receipt was replayed through provider delivery %d times", redeliveries)
	}
}

func TestEditorReceiptCannotReplaceRecoveredSentenceAcrossPresses(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{}
	s.preferencesState.value.KeepDictationText = true
	s.preferencesState.value.KeepDictationAudio = true
	s.audioPost = func(f func()) { f() }
	s.historyJobs = newHistoryJobQueue()
	drain := func() {
		for historyJobCountForTest(s.historyJobs) > 0 {
			runHistoryJobForTest(t, s.historyJobs, store)
		}
	}
	first := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	const head = "第一段"
	const whole = "第一段和后一段"
	s.acceptDictationFinal(first.token, first, head, dictationhistory.TranscriptSourceEditorCommit)
	pcm := &audiosession.ReceiverPCM{Token: first.token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{100, -335, 668}}
	s.finishDictationOutput(first.token, first, audiosession.Completion{Recording: pcm}, nil)
	next := s.beginHistoryPress(xiaomiRouteSessionToken(t, 2))
	s.acceptDictationFinal(next.token, first, "错误归属", dictationhistory.TranscriptSourceProvider)
	s.finishDictationOutput(next.token, next, audiosession.Completion{Transcript: &audiosession.Transcript{Token: next.token, Text: "另一句"}}, nil)
	s.acceptDictationFinal(first.token, first, head, dictationhistory.TranscriptSourceEditorCommit)
	drain()
	// A transcription initiated in the panel may have updated the store
	// independently of the live press before a late observation arrives.
	testutil.NoError(t, store.UpdateTranscriptWithRecognizer(first.id, whole, dictationhistory.TranscriptSourceManual, appleFallbackRecognizerName))
	if err := store.UpdateTranscript(first.id, head, dictationhistory.TranscriptSourceEditorCommit); !errors.Is(err, dictationhistory.ErrTranscriptConflict) {
		t.Fatal(err)
	}
	reopened, err := dictationhistory.Open(root, dictationhistory.Options{})
	testutil.NoError(t, err)
	rows, err := reopened.List()
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows: %d, error: %v", len(rows), err)
	}
	record, err := reopened.Get(first.id)
	if err != nil || record.Transcript != whole || record.TranscriptSource != dictationhistory.TranscriptSourceManual || record.TranscriptRecognizer != appleFallbackRecognizerName || !historyRow(record).RecordingAvailable {
		t.Fatal("missing recovered text or attached recording after reopening", err)
	}
	wav, rate, err := reopened.ReadWAV(first.id)
	if err != nil || rate != 16000 || len(wav) != pcmWAVHeaderSize+6 || binary.LittleEndian.Uint16(wav[len(wav)-2:]) != 668 {
		t.Fatal("source audio not preserved")
	}
	record, err = reopened.Get(next.id)
	if err != nil || record.Transcript != "另一句" || record.HasAudio() {
		t.Fatal("second press contaminated", err)
	}
}

// Compare steady-state host work before the history worker sees a press.
// The recovery owner keeps its original PCM in both the full and empty case.
func BenchmarkHistoryReceiverHandoff(b *testing.B) {
	for _, tc := range []struct {
		name    string
		pending int
	}{
		{"available", 0}, {"full", maxQueuedHistoryAudioBytes},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := &shell{historyJobs: newHistoryJobQueue()}
			s.preferencesState.value = defaultHostPreferences()
			token := xiaomiRouteSessionToken(b, 1)
			pcm := &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Status: audiosession.PCMHistorySourceIncomplete, Samples: make([]int16, 16000*30)}
			pcm.Samples[0] = 1
			s.historyJobs.pendingAudioBytes = tc.pending
			b.ReportAllocs()
			for b.Loop() {
				p := &historyPress{token: token, id: "press", audio: true, text: true}
				s.storeHistoryCompletion(p, audiosession.Completion{ReceiverPCM: pcm, SourcePCMRead: true})
				job, ok := s.historyJobs.next()
				if !ok || !p.saved || (job.audioBytes == 0) != (tc.pending > 0) || pcm.Samples[0] != 1 {
					b.Fatal("unexpected history handoff")
				}
				s.historyJobs.finish(job)
			}
		})
	}
}

func TestHistoryAudioHandoffBudget(t *testing.T) {
	for _, owned := range []bool{false, true} {
		for _, room := range []int{0, 1, 5, 6, 7, maxQueuedHistoryAudioBytes} {
			s := &shell{historyJobs: newHistoryJobQueue()}
			s.audioPost = func(f func()) { f() }
			s.preferencesState.value = defaultHostPreferences()
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			pending := maxQueuedHistoryAudioBytes - room
			s.historyJobs.pendingAudioBytes = pending
			p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
			samples := []int16{7, -8, 9}
			pcm := &audiosession.ReceiverPCM{Token: p.token, SampleRate: 16000, Status: audiosession.PCMHistoryComplete, Samples: samples}
			c := audiosession.Completion{SourcePCMRead: true}
			if owned {
				c.Recording = pcm
			} else {
				c.ReceiverPCM = pcm
			}
			s.storeHistoryCompletion(p, c)
			job, ok := popHistoryJobForTest(s.historyJobs)
			want := 0
			if room >= 6 {
				want = 6
			}
			if !ok || !p.saved || job.audioBytes != want || s.historyJobs.pendingAudioBytes != pending+want || (s.historyError != "") != (want == 0) {
				t.Fatalf("owned=%t room=%d saved=%t queued=%d error=%q", owned, room, p.saved, job.audioBytes, s.historyError)
			}
			if owned && pcm.Samples != nil {
				t.Fatal("recording retained after handoff")
			}
			job.run(store, nil)
			s.historyJobs.finish(job)
			row, err := store.Get(p.id)
			if err != nil || row.HasAudio() != (want != 0) || s.historyJobs.pendingAudioBytes != pending || historyJobCountForTest(s.historyJobs) != 0 {
				t.Fatalf("owned=%t room=%d row=%+v err=%v", owned, room, row, err)
			}
			for i, v := range []int16{7, -8, 9} {
				if owned {
					v = 0
				}
				if samples[i] != v || !owned && pcm.Samples[i] != v {
					t.Fatalf("owned=%t room=%d samples=%v", owned, room, samples)
				}
			}
		}
	}
}

func TestSparseIMEHistoryPreservesAllAudioAndRequiresFragmentConfirmation(t *testing.T) {
	checkRemoteHistoryRecording(t, false, 236, 5750*time.Millisecond, 5592*time.Millisecond, true)
}

func TestDirectHistoryWarnsOnlyForSparseRemoteAudio(t *testing.T) {
	t.Run("sparse", func(t *testing.T) {
		checkRemoteHistoryRecording(t, true, 245, 5439*time.Millisecond, 5242*time.Millisecond, true)
	})
	t.Run("complete", func(t *testing.T) {
		checkRemoteHistoryRecording(t, true, 460, 7048*time.Millisecond, 6886*time.Millisecond, false)
	})
}

func checkRemoteHistoryRecording(t *testing.T, direct bool, packets int, held, span time.Duration, incomplete bool) {
	t.Helper()
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(f func()) { f() }}
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	p.direct = direct
	source := dictationhistory.TranscriptSourceObservedEditor
	if direct {
		source = dictationhistory.TranscriptSourceProvider
	}
	p.pendingFinal = dictationFinal{text: "已观察", source: source}
	n := packets * 240
	pcm := &audiosession.ReceiverPCM{Token: p.token, SampleRate: 16000, Status: audiosession.PCMHistoryComplete, Samples: make([]int16, n)}
	pcm.Samples[n-1] = 1234
	at := time.Now()
	s.storeHistoryCompletion(p, audiosession.Completion{Recording: pcm, SourceFinished: true, PCMReceipt: audiosession.PCMReceipt{
		SourceEOF: true, SourceSamples: uint64(n), SinkSamples: uint64(n), SampleRate: 16000, HeldFor: held,
		SourceMetrics: audiosession.SourceMetrics{Known: true, ConnectionID: 1, Packets: uint64(packets), DecodedSamples: uint64(n), StreamStartedAt: at, FirstPacketAt: at, LastPacketAt: at.Add(span)},
	}})
	runHistoryJobForTest(t, s.historyJobs, store)
	record, err := store.Get(p.id)
	testutil.NoError(t, err)
	row := historyRow(record)
	if row.RecordingIncomplete != incomplete || !row.RecordingAvailable || row.Text != "已观察" || record.TranscriptSource != source {
		t.Fatalf("fragment receipt=%+v", row)
	}
	wav, rate, err := store.ReadWAV(p.id)
	testutil.NoError(t, err)
	if len(wav) != pcmWAVHeaderSize+2*n || rate != 16000 || binary.LittleEndian.Uint16(wav[len(wav)-2:]) != 1234 {
		t.Fatal("truncated sparse PCM")
	}
}

func TestHistoryReasonsRequireEvidence(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	p := &historyPress{direct: true, token: token}
	c := audiosession.Completion{Event: bridge.SourceDrained(token), SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: " "}}
	if historyReason(p, c, true) != dictationhistory.ReasonEmptyFinal || historyReason(p, c, false) != dictationhistory.ReasonTextNotRetained {
		t.Fatal("empty result or retention")
	}
	c.Transcript.Token = xiaomiRouteSessionToken(t, 2)
	if historyReason(p, c, true) != "" {
		t.Fatal("used another token")
	}
	c.Transcript = nil
	c.Event, c.Err = bridge.SourceFailed(token), context.Canceled
	if historyReason(p, c, true) != "" {
		t.Fatal("inferred explicit cancellation")
	}
	c.PCMReceipt.ReceiverStoppedEarly = true
	if historyReason(p, c, true) != dictationhistory.ReasonInterrupted {
		t.Fatal("receiver stop")
	}
	c.CleanupFailed = true
	if historyReason(p, c, true) != "" {
		t.Fatal("cleanup")
	}
	for _, tc := range []struct {
		stage string
		err   error
		want  string
	}{
		{"sink_drain", context.DeadlineExceeded, dictationhistory.ReasonTimeout},
		{"sink_write", context.Canceled, dictationhistory.ReasonInterrupted},
		{"transcript", hex.ErrStreamCancelled, dictationhistory.ReasonCancelled},
		{"transcript", errors.New("internal"), dictationhistory.ReasonFailed},
		{"prepare", errors.New("internal"), ""},
		{"stop_deadline", context.DeadlineExceeded, ""},
	} {
		if got := recognitionFailureReason(tc.stage, tc.err, audiosession.PCMReceipt{}); got != tc.want {
			t.Errorf("%s: %s", tc.stage, got)
		}
	}
}

func TestHistoryOutcomeRetiredBeforePatch(t *testing.T) {
	s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(f func()) { f() }}
	s.preferencesState.value = defaultHostPreferences()
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	s.storeHistoryCompletion(p, audiosession.Completion{})
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	runHistoryJobForTest(t, s.historyJobs, store)
	testutil.NoError(t, store.Delete(p.id))
	o := dictationhistory.Outcome{Delivery: dictationhistory.DeliveryBlocked}
	s.recordHistoryOutcome(p, o)
	runHistoryJobForTest(t, s.historyJobs, store)
	if _, err := store.Get(p.id); !errors.Is(err, dictationhistory.ErrRecordNotFound) || s.historyError != "" {
		t.Fatal(err, s.historyError)
	}
	s.historyTextEpoch++
	s.historyAudioEpoch++
	s.recordHistoryOutcome(p, o)
	if historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatal("posted for expired generations")
	}
}

func TestHistoryOverflowNoticeFollowsRetainedPress(t *testing.T) {
	const notice = "录音超出保存上限，本次录音未保存"
	for _, tc := range []struct {
		name                        string
		recording, receiver         audiosession.PCMHistoryStatus
		audioOnly, foreign, revoked bool
		warn, attachment            bool
	}{
		{name: "recording", recording: audiosession.PCMHistoryOverflow, warn: true},
		{name: "receiver only", receiver: audiosession.PCMHistoryOverflow, warn: true},
		{name: "audio only no empty record", recording: audiosession.PCMHistoryOverflow, audioOnly: true, warn: true},
		{name: "foreign", recording: audiosession.PCMHistoryOverflow, foreign: true},
		{name: "revoked", receiver: audiosession.PCMHistoryOverflow, revoked: true},
		{name: "valid recovery", recording: audiosession.PCMHistoryOverflow, receiver: audiosession.PCMHistoryComplete, attachment: true},
		{name: "valid recording", recording: audiosession.PCMHistoryComplete, receiver: audiosession.PCMHistoryOverflow, attachment: true},
		{name: "missing data", recording: audiosession.PCMHistorySourceIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{audioPost: func(f func()) { f() }}
			s.historyJobs = newHistoryJobQueue()
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.KeepDictationAudio = true
			s.preferencesState.value.KeepDictationText = !tc.audioOnly
			p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
			p.pendingFinal = dictationFinal{text: "正文", source: dictationhistory.TranscriptSourceEditorCommit}
			if tc.revoked {
				s.historyAudioEpoch++
			}
			pcm := func(status audiosession.PCMHistoryStatus) *audiosession.ReceiverPCM {
				if status == "" {
					return nil
				}
				rec := &audiosession.ReceiverPCM{Status: status, Token: p.token, SampleRate: 16000}
				if tc.foreign {
					rec.Token = xiaomiRouteSessionToken(t, 2)
				}
				if status == audiosession.PCMHistoryComplete {
					rec.Samples = []int16{1, 2, 3}
				}
				return rec
			}
			s.storeHistoryCompletion(p, audiosession.Completion{SourcePCMRead: true, Recording: pcm(tc.recording), ReceiverPCM: pcm(tc.receiver)})
			msg := s.historyPanelActions().Snapshot().Error
			if (tc.warn && msg != notice) || (!tc.warn && msg != "") {
				t.Fatalf("notice=%q want overflow=%v", msg, tc.warn)
			}
			if tc.audioOnly {
				if p.saved || historyJobCountForTest(s.historyJobs) != 0 {
					t.Fatal("queued empty audio-only row")
				}
				return
			}
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			if !p.saved || historyJobCountForTest(s.historyJobs) != 1 {
				t.Fatal("expected one text row")
			}
			runHistoryJobForTest(t, s.historyJobs, store)
			row, err := store.Get(p.id)
			if err != nil || row.Transcript != "正文" || row.HasAudio() != tc.attachment {
				t.Fatalf("row mismatch: audio=%v err=%v", row.HasAudio(), err)
			}
		})
	}
}
