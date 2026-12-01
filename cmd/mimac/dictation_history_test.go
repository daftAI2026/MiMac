package main

import (
	"context"
	"encoding/binary"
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
	s.finishDictationOutput(bridge.SessionToken{}, first, audiosession.Completion{Recording: &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{3, 7, 9}}}, nil)
	run()
	rec, err := store.Get(first.id)
	if err != nil || rec.Transcript != "" || !rec.HasAudio || rec.ToolID != "voice-doubao" {
		t.Fatalf("external result before commit: %+v %v", rec, err)
	}
	s.updateHistoryTranscript(first, "合成一", dictationhistory.TranscriptSourceEditorCommit)
	run()
	s.finishDictationOutput(bridge.SessionToken{}, second, audiosession.Completion{Transcript: &audiosession.Transcript{Text: "合成二"}}, nil)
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
	s.finishDictationOutput(bridge.SessionToken{}, p, audiosession.Completion{Transcript: &audiosession.Transcript{Text: "不可回填"}}, nil)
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
			s.finishDictationOutput(bridge.SessionToken{}, p, audiosession.Completion{
				Transcript: &audiosession.Transcript{Text: "合成验收"},
				Recording:  &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: pcm},
			}, nil)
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

func TestTextRetentionTogglePreservesActiveCaptionObservation(t *testing.T) {
	s := &shell{}
	s.preferencesState.path = filepath.Join(t.TempDir(), "preferences.json")
	s.preferencesState.value = defaultHostPreferences()
	s.preferencesState.value.KeepDictationText = true
	s.voiceOverlay.interim.SetEnabled(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &historyPress{text: true, finalText: "合成", observed: ctx, cancel: cancel}
	s.historyObserved = p
	s.setHistoryRetention(false, false)
	if ctx.Err() != nil || s.historyObserved != p || p.text || p.finalText != "" {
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

func TestEditorReceiptCannotReplaceRecoveredSentenceAcrossPresses(t *testing.T) {
	root := t.TempDir()
	store, err := dictationhistory.Open(root, dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s := &shell{}
	s.preferencesState.value.KeepDictationText = true
	s.preferencesState.value.KeepDictationAudio = true
	s.audioPost = func(f func()) { f() }
	s.historyJobs = make(chan func(*dictationhistory.Store, error), 4)
	drain := func() {
		for len(s.historyJobs) > 0 {
			(<-s.historyJobs)(store, nil)
		}
	}
	first := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	const head = "第一段"
	const whole = "第一段和后一段"
	s.acceptDictationFinal(first.token, first, head, dictationhistory.TranscriptSourceEditorCommit)
	pcm := &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{100, -335, 668}}
	s.finishDictationOutput(first.token, first, audiosession.Completion{Recording: pcm}, nil)
	next := s.beginHistoryPress(xiaomiRouteSessionToken(t, 2))
	s.acceptDictationFinal(next.token, first, "错误归属", dictationhistory.TranscriptSourceProvider)
	s.finishDictationOutput(next.token, next, audiosession.Completion{Transcript: &audiosession.Transcript{Token: next.token, Text: "另一句"}}, nil)
	s.acceptDictationFinal(first.token, first, whole, dictationhistory.TranscriptSourceUserLocal)
	s.acceptDictationFinal(first.token, first, head, dictationhistory.TranscriptSourceEditorCommit)
	drain()
	// A transcription initiated in the panel may have updated the store
	// independently of the live press before a late observation arrives.
	if err := store.UpdateTranscript(first.id, head, dictationhistory.TranscriptSourceEditorCommit); err != nil {
		t.Fatal(err)
	}
	reopened, err := dictationhistory.Open(root, dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.List()
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows: %d, error: %v", len(rows), err)
	}
	record, err := reopened.Get(first.id)
	if err != nil || record.Transcript != whole || record.TranscriptSource != dictationhistory.TranscriptSourceUserLocal || !historyRow(record).RecordingAvailable {
		t.Fatal("missing recovered text or attached recording after reopening", err)
	}
	wav, rate, err := reopened.ReadWAV(first.id)
	if err != nil || rate != 16000 || len(wav) != pcmWAVHeaderSize+6 || binary.LittleEndian.Uint16(wav[len(wav)-2:]) != 668 {
		t.Fatal("source audio not preserved")
	}
	record, err = reopened.Get(next.id)
	if err != nil || record.Transcript != "另一句" || record.HasAudio {
		t.Fatal("second press contaminated", err)
	}
}
