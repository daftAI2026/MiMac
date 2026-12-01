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
