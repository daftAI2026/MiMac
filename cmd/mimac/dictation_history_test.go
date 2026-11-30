package main

import (
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

// Exercise the same completion and update functions used by the live audio
// host. Run storage jobs synchronously against the test's private directory.
func TestHistoryPressOwnsOneRecordingAndOneFinal(t *testing.T) {
	s := &shell{}
	s.audioPost = func(f func()) { f() }
	s.historyJobs = make(chan func(*dictationhistory.Store, error), 4)
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	if s.beginHistoryPress(bridge.SessionToken{}) != nil {
		t.Fatal("fresh install retained history")
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		select {
		case job := <-s.historyJobs:
			job(store, nil)
		default:
			t.Fatal("missing storage job")
		}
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
	s.storeHistoryCompletion(first, audiosession.Completion{Recording: &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{3, 7, 9}}})
	run()
	rec, err := store.Get(first.id)
	if err != nil || rec.Transcript != "" || !rec.HasAudio || rec.ToolID != "voice-doubao" {
		t.Fatalf("external result before commit: %+v %v", rec, err)
	}
	s.updateHistoryTranscript(first, "合成一", dictationhistory.TranscriptSourceEditorCommit)
	run()
	s.storeHistoryCompletion(second, audiosession.Completion{Transcript: &audiosession.Transcript{Text: "合成二"}})
	run()
	records, err := store.List()
	if err != nil || len(records) != 2 {
		t.Fatal("two presses must remain separate", err)
	}
	rec, err = store.Get(first.id)
	if err != nil || rec.Transcript != "合成一" || !rec.HasAudio || rec.TranscriptSource != dictationhistory.TranscriptSourceEditorCommit {
		t.Fatal("late commit lost or moved")
	}
	rec, err = store.Get(second.id)
	if err != nil || rec.Transcript != "合成二" || rec.HasAudio {
		t.Fatal("prior audio attached to next press")
	}
	if err = store.Delete(first.id); err != nil {
		t.Fatal(err)
	}
	s.updateHistoryTranscript(first, "迟到", dictationhistory.TranscriptSourceUserLocal)
	run()
	if _, err = store.Get(first.id); err == nil {
		t.Fatal("deleted record resurrected")
	}
	p := s.beginHistoryPress(bridge.SessionToken{})
	s.setHistoryRetention(true, false)
	s.setHistoryRetention(false, false)
	s.setHistoryRetention(false, true)
	s.storeHistoryCompletion(p, audiosession.Completion{Transcript: &audiosession.Transcript{Text: "不可回填"}})
	if len(s.historyJobs) != 0 {
		t.Fatal("reactivation retained an earlier press")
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
			s.historyJobs = make(chan func(*dictationhistory.Store, error), 1)
			s.preferencesState.value = defaultHostPreferences()
			s.preferencesState.value.KeepDictationText = tc.text
			s.preferencesState.value.KeepDictationAudio = tc.audio
			p := s.beginHistoryPress(bridge.SessionToken{})
			if !tc.text && !tc.audio {
				if p != nil || len(s.historyJobs) != 0 {
					t.Fatal("retention disabled but started a history job")
				}
				return
			}
			root := t.TempDir()
			store, err := dictationhistory.Open(root, dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			pcm := []int16{211, -400, 300}
			s.storeHistoryCompletion(p, audiosession.Completion{
				Transcript: &audiosession.Transcript{Text: "合成验收"},
				Recording:  &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: pcm},
			})
			if len(s.historyJobs) != 1 {
				t.Fatal("missing completion")
			}
			job := <-s.historyJobs
			job(store, nil)
			reopened, err := dictationhistory.Open(root, dictationhistory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			record, err := reopened.Get(p.id)
			if err != nil || record.HasAudio != tc.audio || (record.Transcript == "合成验收") != tc.text {
				t.Fatalf("unexpected persisted choices: text=%t audio=%t err=%v", record.Transcript != "", record.HasAudio, err)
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
