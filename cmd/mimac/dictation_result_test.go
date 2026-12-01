package main

import (
	"context"
	"errors"
	"testing"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
)

func TestLateAudioReceiptSettlesOnlyItsOriginalHistory(t *testing.T) {
	s := &shell{}
	s.preferencesState.value = defaultHostPreferences()
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	previous, current := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	p := s.beginHistoryPress(previous)
	host := &audioSessionHost{deliver: func(bridge.SessionToken, string) error {
		t.Fatal("late press attempted to type into the current field")
		return nil
	}}
	host.historyPresses.Store(previous, p)
	state := bridge.Snapshot{HasSession: true, Session: bridge.SessionSnapshot{Token: current, Phase: bridge.PhaseDraining}}
	r := audiosession.Completion{Event: bridge.SourceDrained(previous), SourceFinished: true,
		Transcript: &audiosession.Transcript{Token: previous, Text: "上一次的整句"}}
	for range 2 {
		s.finishAudioPress(host, state, previous, r)
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("receipt did not settle exactly once")
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	row, err := store.Get(p.id)
	if err != nil || row.Transcript != r.Transcript.Text {
		t.Fatalf("previous history = %+v, %v", row, err)
	}
}

func TestEditorSettlesAgainstSourceBoundaryIndependentlyOfReceiver(t *testing.T) {
	for _, sourceFinished := range []bool{false, true} {
		s := &shell{}
		ctx, cancel := context.WithCancel(context.Background())
		p := &historyPress{observed: ctx, cancel: cancel}
		p.released.Store(true)
		s.storeHistoryCompletion(p, audiosession.Completion{Err: errors.New("receiver gone"), SourceFinished: sourceFinished})
		if p.awaitingCommit.Load() != sourceFinished || (ctx.Err() == nil) != sourceFinished {
			t.Fatalf("finished=%t settlement=%t ctx=%v", sourceFinished, p.awaitingCommit.Load(), ctx.Err())
		}
		cancel()
	}
}

func TestDictationKeepsClipboardOnlyWhenEnabledAndStillInsertsOnce(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		s := &shell{}
		s.preferencesState.value.CopyDictationToClipboard = enabled
		clipboard := "之前复制的内容"
		writes, insertions := 0, 0
		s.clipboardWrite = func(text string) error {
			clipboard = text
			writes++
			return nil
		}
		token := xiaomiRouteSessionToken(t, 1)
		press := s.beginHistoryPress(token)
		if press != nil {
			press.released.Store(true)
		}
		r := audiosession.Completion{Event: bridge.SourceDrained(token), SourceFinished: true,
			Transcript: &audiosession.Transcript{Token: token, Text: "本次整句"}}
		outcome, err := s.finishDictationOutput(token, press, r, func(tk bridge.SessionToken, text string) error {
			if clipboard != "之前复制的内容" {
				t.Fatal("clipboard changed before editor delivery")
			}
			if tk != token || text != "本次整句" {
				t.Fatal("wrong delivery")
			}
			insertions++
			return nil
		})
		s.acceptDictationFinal(token, press, r.Transcript.Text, dictationhistory.TranscriptSourceProvider)
		if err != nil || outcome != dictationInserted || insertions != 1 || s.historyJobs != nil {
			t.Fatalf("enabled=%v outcome=%v err=%v insertions=%d", enabled, outcome, err, insertions)
		}
		if (enabled && (clipboard != "本次整句" || writes != 1)) || (!enabled && (clipboard != "之前复制的内容" || writes != 0)) {
			t.Fatalf("enabled=%v clipboard=%q writes=%d", enabled, clipboard, writes)
		}
	}
}

func TestClipboardErrorLeavesSuccessfulInputIntact(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.CopyDictationToClipboard = true
	s.clipboardWrite = func(string) error { return errors.New("pasteboard unavailable") }
	token := xiaomiRouteSessionToken(t, 1)
	press := s.beginHistoryPress(token)
	press.released.Store(true)
	r := audiosession.Completion{SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: "本次整句"}}
	var editor string
	outcome, err := s.finishDictationOutput(token, press, r, func(_ bridge.SessionToken, text string) error {
		editor += text
		return nil
	})
	if err != nil || outcome != dictationInserted || editor != r.Transcript.Text || s.historyError == "" {
		t.Fatalf("delivery=%v err=%v editor=%q clipboard error=%q", outcome, err, editor, s.historyError)
	}
}

func TestOnlyTheLatestReleasedPressCanChangeClipboard(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.CopyDictationToClipboard = true
	var writes []string
	s.clipboardWrite = func(text string) error { writes = append(writes, text); return nil }
	first, second := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	p1 := s.beginHistoryPress(first)
	s.acceptDictationFinal(first, p1, "early", dictationhistory.TranscriptSourceProvider)
	p1.released.Store(true)
	p2 := s.beginHistoryPress(second)
	p2.released.Store(true)
	s.acceptDictationFinal(first, p1, "late", dictationhistory.TranscriptSourceProvider)
	s.acceptDictationFinal(second, p2, " ", dictationhistory.TranscriptSourceProvider)
	s.acceptDictationFinal(second, p2, "本次整句", dictationhistory.TranscriptSourceProvider)
	s.acceptDictationFinal(second, p2, "本次整句", dictationhistory.TranscriptSourceProvider)
	if len(writes) != 1 || writes[0] != "本次整句" {
		t.Fatalf("writes=%v", writes)
	}
}

func TestClipboardCanObserveNativeCommitIndependentlyOfHistoryAndCaptions(t *testing.T) {
	s := &shell{}
	s.tools = builtInVoiceTools()
	s.currentVoiceTool = "voice-doubao"
	token := xiaomiRouteSessionToken(t, 1)
	s.liveAudio.toolID = s.currentVoiceTool
	s.liveAudio.generation = token.Device().Generation()
	s.preferencesState.value.CopyDictationToClipboard = true
	s.audioPost = func(f func()) { f() }
	var writes []string
	s.clipboardWrite = func(text string) error { writes = append(writes, text); return nil }
	var final func(string)
	p := s.beginHistoryPressWithObserver(token, func(_ context.Context, _ func() bool, draft, commit func(string), _ func(bool)) {
		draft("临时草稿")
		final = commit
	})
	defer s.stopHistoryObservation()
	if p == nil || p.id != "" || final == nil || len(writes) != 0 {
		t.Fatal("draft reached clipboard or history")
	}
	p.released.Store(true)
	s.configureVoiceInterim()
	if p.observed.Err() != nil {
		t.Fatal("subtitle visibility canceled the clipboard consumer")
	}
	final("已提交")
	if len(writes) != 1 || writes[0] != "已提交" || s.historyJobs != nil {
		t.Fatalf("writes=%v history=%v", writes, s.historyJobs)
	}
}
