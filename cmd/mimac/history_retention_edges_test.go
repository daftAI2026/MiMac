// [INPUT] Synthetic press-time retention grants and delayed editor receipts.
// [OUTPUT] Regression coverage for independent channels and original backfill eligibility.
// [POS] Dictation history retention boundary tests.
package main

import (
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/dictationhistory"
)

func drainHistoryJobsForRetentionTest(t *testing.T, s *shell, store *dictationhistory.Store) {
	t.Helper()
	for historyJobCountForTest(s.historyJobs) > 0 {
		runHistoryJobForTest(t, s.historyJobs, store)
	}
}

func TestHistoryRetentionToggleDoesNotCrossAuthorizeChannels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		voice    bool
		wantText bool
	}{
		{name: "text revoked, audio retained"},
		{name: "audio revoked, text retained", voice: true, wantText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(run func()) { run() }}
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
			p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
			if p == nil || !p.text || !p.audio {
				t.Fatal("fixture did not capture both press-time grants")
			}
			s.setHistoryRetention(tc.voice, false)
			p.pendingFinal = dictationFinal{text: "按压时冻结的正文", source: dictationhistory.TranscriptSourceProvider}
			pcm := []int16{17, -29, 43}
			s.storeHistoryCompletion(p, audiosession.Completion{
				SourceFinished: true,
				Recording: &audiosession.ReceiverPCM{
					Token: p.token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: pcm,
				},
			})
			drainHistoryJobsForRetentionTest(t, s, store)

			record, err := store.Get(p.id)
			if err != nil || (record.Transcript != "") != tc.wantText || record.HasAudio() != !tc.voice {
				t.Fatalf("record crossed retention channels: %+v, err=%v", record, err)
			}
			if !tc.wantText && record.Outcome.Reason != dictationhistory.ReasonTextNotRetained {
				t.Fatalf("audio-only record reason = %q", record.Outcome.Reason)
			}
			for _, sample := range pcm {
				if sample != 0 {
					t.Fatalf("completion retained transferred samples: %v", pcm)
				}
			}
		})
	}
}

func TestHistoryOriginalEditorBackfillHonorsPressRetentionGeneration(t *testing.T) {
	for _, mode := range []string{"eligible", "revoked-before-save", "revoked-after-save"} {
		t.Run(mode, func(t *testing.T) {
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(run func()) { run() }}
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
			p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 2))
			if p == nil {
				t.Fatal("fixture did not create the native press history")
			}
			completion := audiosession.Completion{
				SourceFinished: true,
				Recording: &audiosession.ReceiverPCM{
					Token: p.token, Status: audiosession.PCMHistoryComplete,
					SampleRate: 16000, Samples: []int16{71, -83, 97},
				},
			}
			if mode == "revoked-before-save" {
				s.setHistoryRetention(false, false)
			}
			s.storeHistoryCompletion(p, completion)
			drainHistoryJobsForRetentionTest(t, s, store)

			if mode == "eligible" {
				record, err := store.Get(p.id)
				if err != nil || !record.HasAudio() || record.TranscriptState != dictationhistory.TranscriptUnobservedInputMethod {
					t.Fatalf("original editor receipt lost its deferred eligibility: %+v, err=%v", record, err)
				}
			}
			if mode == "revoked-after-save" {
				s.setHistoryRetention(false, false)
			}
			s.acceptDictationFinal(p.token, p, "合成原厂迟到定稿", dictationhistory.TranscriptSourceObservedEditor)
			drainHistoryJobsForRetentionTest(t, s, store)

			record, err := store.Get(p.id)
			if err != nil || !record.HasAudio() {
				t.Fatalf("original recording changed during late receipt: %+v, err=%v", record, err)
			}
			if mode == "eligible" {
				if record.Transcript != "合成原厂迟到定稿" || record.TranscriptSource != dictationhistory.TranscriptSourceObservedEditor {
					t.Fatalf("eligible original editor receipt was not retained: %+v", record)
				}
			} else if record.Transcript != "" {
				t.Fatalf("revoked original editor receipt was retained in %s: %+v", mode, record)
			}
		})
	}
}
