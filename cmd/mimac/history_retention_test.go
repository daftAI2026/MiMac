// [INPUT] Temporary recordings, a stub recognizer and real preference changes.
// [OUTPUT] Manual retry storage and audio-only backpressure regression tests.
// [POS] History host admission, cancellation and settlement.
package main

import (
	"context"
	"testing"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/dictationhistory"
)

func TestManualHistoryRetentionDuringRetry(t *testing.T) {
	for _, mode := range []string{"enabled", "off", "revoked", "revoked-then-enabled", "revoked-after-enqueue"} {
		t.Run(mode, func(t *testing.T) {
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Save(dictationhistory.Record{ID: "review", ToolName: "fixture"}, &dictationhistory.WAV{SampleRate: 8000, Samples: []int16{2, 1}}); err != nil {
				t.Fatal(err)
			}
			original, err := store.Get("review")
			if err != nil || !original.HasAudio() || original.Transcript != "" {
				t.Fatal("bad input")
			}
			s := &shell{page: pageHistory}
			s.preferencesState.path = t.TempDir() + "/preferences.json"
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.KeepDictationAudio = true
			s.preferencesState.value.KeepDictationText = mode != "off"
			s.historyRows = []historyPanelEntry{historyRow(original)}
			s.historyJobs = newHistoryJobQueue()
			tasks := make(chan func(), 10)
			s.audioPost = func(f func()) { tasks <- f }
			s.clipboardWrite = func(string) error { t.Fatal("unexpected desktop output"); return nil }
			var inv cloudProviderInventory
			inv.add(cloudSpeechSelection{provider: openAIProvider, batch: openaispeech.Config{Model: "whisper-1"}}, "fixture")
			p := inv.recorded[0]
			p.recognize = func(context.Context, int, []int16) (dictationFinal, error) {
				return dictationFinal{text: "fixture"}, nil
			}
			s.recordedProviders = []recordedProvider{p}
			s.resolveRecorded = func(context.Context, recordedProvider) (recordedProvider, error) { return p, nil }
			s.startManualHistory("review", p.key, p.generation)
			if historyJobCountForTest(s.historyJobs) > 0 {
				runHistoryJobForTest(t, s.historyJobs, store)
				if mode == "revoked" || mode == "revoked-then-enabled" {
					s.setHistoryRetention(false, false)
				}
				if mode == "revoked-then-enabled" {
					s.setHistoryRetention(false, true)
				}
				runHostTask(t, tasks)
				if mode == "revoked-after-enqueue" {
					s.setHistoryRetention(false, false)
				}
				if historyJobCountForTest(s.historyJobs) > 0 {
					runHistoryJobForTest(t, s.historyJobs, store)
					runHostTask(t, tasks)
				}
			}
			if mode == "off" {
				if len(s.historyRows) != 1 || s.historyRows[0].Text != "fixture" {
					t.Fatal("no temporary result")
				}
				s.startManualHistory("review", p.key, p.generation)
				runHistoryJobForTest(t, s.historyJobs, store)
				runHostTask(t, tasks)
				if historyJobCountForTest(s.historyJobs) == 0 {
					t.Fatal("second attempt rejected")
				}
				runHistoryJobForTest(t, s.historyJobs, store)
				runHostTask(t, tasks)
				if s.historyError != "" || s.historyRows[0].Text != "fixture" {
					t.Fatal("retry failed")
				}
				s.closeHistoryPage()
				if len(s.historyRows) != 0 {
					t.Fatal("temporary text survived page close")
				}
			}
			if s.manual != nil || s.recordedWorkers != 0 {
				t.Fatal("worker busy after settlement")
			}
			got, err := store.Get("review")
			if err != nil || !got.HasAudio() {
				t.Fatal("lost original")
			}
			if (got.Transcript != "") != (mode == "enabled") {
				t.Fatalf("retention mismatch, persisted=%t", got.Transcript != "")
			}
		})
	}
}

func TestHistoryAudioOnlyBackpressure(t *testing.T) {
	for _, mode := range []string{"normal", "full"} {
		t.Run(mode, func(t *testing.T) {
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			s := &shell{}
			s.preferencesState.path = t.TempDir() + "/preferences.json"
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.KeepDictationText = false
			s.preferencesState.value.KeepDictationAudio = true
			s.historyJobs = newHistoryJobQueue()
			s.audioPost = func(f func()) { f() }
			if mode == "full" {
				fillHistoryQueueForTest(t, s.historyJobs, 1, maxQueuedHistoryAudioBytes)
			}
			p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
			pcm := &audiosession.ReceiverPCM{Token: p.token, SampleRate: 16000, Status: audiosession.PCMHistoryComplete, Samples: []int16{17, 29, 43}}
			s.finishDictationOutput(p.token, p, audiosession.Completion{Transcript: &audiosession.Transcript{Token: p.token, Text: "fixture"}, Recording: pcm}, nil)
			for historyJobCountForTest(s.historyJobs) > 0 {
				runHistoryJobForTest(t, s.historyJobs, store)
			}
			row, err := store.Get(p.id)
			if mode == "normal" && (err != nil || !row.HasAudio() || row.Transcript != "") {
				t.Fatal("audio control failed")
			}
			if mode == "full" && s.historyError == "" {
				t.Error("missing pressure notification")
			}
			if err == nil && !row.HasAudio() && row.Transcript == "" {
				t.Fatalf("empty record persisted, reason=%q", row.Outcome.Reason)
			}
		})
	}
}
