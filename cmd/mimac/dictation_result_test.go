// [INPUT] Owned transcripts and simulated output outcomes.
// [OUTPUT] Settlement, history and recovery assertions for final dispatch.
// [POS] Host dictation result tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictation"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

func TestLateAudioReceiptSettlesOnlyItsOriginalHistory(t *testing.T) {
	s := &shell{}
	s.preferencesState.value = defaultHostPreferences()
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	previous, current := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	p := s.beginHistoryPress(previous)
	host := &audioSessionHost{deliver: func(bridge.SessionToken, string) (bool, error) {
		t.Fatal("late press attempted to type into the current field")
		return false, nil
	}}
	host.historyPresses.Store(previous, p)
	state := bridge.Snapshot{HasSession: true, Session: bridge.SessionSnapshot{Token: current, Phase: bridge.PhaseDraining}}
	r := audiosession.Completion{Event: bridge.SourceDrained(previous), SourceFinished: true,
		Transcript: &audiosession.Transcript{Token: previous, Text: "上一次的整句"}}
	for range 2 {
		s.finishAudioPress(host, state, previous, r)
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	if historyJobCountForTest(s.historyJobs) != 2 {
		t.Fatal("receipt did not settle exactly once")
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	runHistoryJobForTest(t, s.historyJobs, store)
	row, err := store.Get(p.id)
	if err != nil || row.Transcript != r.Transcript.Text || row.Outcome.Delivery != dictationhistory.DeliveryAvailable {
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
		outcome, err := s.finishDictationOutput(token, press, r, func(tk bridge.SessionToken, text string) (bool, error) {
			if clipboard != "之前复制的内容" {
				t.Fatal("clipboard changed before editor delivery")
			}
			if tk != token || text != "本次整句" {
				t.Fatal("wrong delivery")
			}
			insertions++
			return false, nil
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
	outcome, err := s.finishDictationOutput(token, press, r, func(_ bridge.SessionToken, text string) (bool, error) {
		editor += text
		return false, nil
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
	s.liveAudio.owner, s.liveAudio.generation = token.Device(), token.Device().Generation()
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

func TestDictationFailedWriteRemainsAvailableToCopy(t *testing.T) {
	s := &shell{}
	token := xiaomiRouteSessionToken(t, 1)
	r := audiosession.Completion{SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: "保留整句"}}
	blocked := textoutput.ErrNotEditable
	outcome, err := s.finishDictationOutput(token, nil, r, func(bridge.SessionToken, string) (bool, error) {
		return false, blocked
	})
	if !errors.Is(err, blocked) || outcome != dictationDeliveryFailed || s.uninsertedDictation != r.Transcript.Text {
		t.Fatalf("outcome=%v err=%v available=%q", outcome, err, s.uninsertedDictation)
	}
}

func TestDictationUnverifiedDeliveryOnlyAsksToCheckTheResult(t *testing.T) {
	for _, unverified := range []error{textoutput.ErrSentUnverified, textoutput.ErrInsertionUnconfirmed} {
		t.Run(unverified.Error(), func(t *testing.T) {
			s := &shell{}
			token := xiaomiRouteSessionToken(t, 1)
			press := &historyPress{token: token}
			press.released.Store(true)
			s.clipboardPress = press
			s.preferencesState.value.CopyDictationToClipboard = true
			s.clipboardWrite = func(string) error {
				t.Fatal("unverified delivery attempted a second clipboard write")
				return nil
			}
			completion := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "整句"}}
			var deliveries int
			deliver := func(bridge.SessionToken, string) (bool, error) {
				deliveries++
				return false, unverified
			}
			outcome, err := s.finishDictationOutputWithTrace(token, press, completion, deliver, nil)
			s.finishDictationOutputWithTrace(token, press, completion, deliver, nil)
			if err != nil || outcome != dictationSentUnverified || deliveries != 1 || s.uninsertedDictation != completion.Transcript.Text ||
				s.dictationDeliveryNotice == nil || s.dictationDeliveryNotice.message != "已发送，请先核对原窗口" {
				t.Fatalf("outcome=%v err=%v calls=%d copy=%q notice=%+v", outcome, err, deliveries, s.uninsertedDictation, s.dictationDeliveryNotice)
			}
		})
	}
}

func TestDictationPasteOwnsClipboardRetention(t *testing.T) {
	for _, decision := range []struct {
		name string
		err  error
	}{
		{name: "posted"},
		{name: "no longer focused", err: textoutput.ErrNoInsertionTarget},
	} {
		t.Run(decision.name, func(t *testing.T) {
			s := &shell{}
			s.preferencesState.value.CopyDictationToClipboard = true
			s.clipboardWrite = func(string) error {
				t.Fatal("a second clipboard write could overwrite a newer copy")
				return nil
			}
			token := xiaomiRouteSessionToken(t, 1)
			press := s.beginHistoryPress(token)
			press.released.Store(true)
			r := audiosession.Completion{SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: "整句"}}
			deliver := s.finalTranscriptDelivery(func(actual bridge.SessionToken, text string, options directFinalOptions) (bool, error) {
				keep := options.keep
				if actual != token || text != r.Transcript.Text || !keep {
					t.Fatalf("token=%v text=%q keep=%v", actual, text, keep)
				}
				return true, decision.err
			})
			outcome, err := s.finishDictationOutput(token, press, r, deliver)
			if err != nil || s.clipboardPress != nil {
				t.Fatalf("err=%v pending copy=%v", err, s.clipboardPress)
			}
			if decision.err == nil && outcome != dictationInserted {
				t.Fatalf("outcome=%v", outcome)
			}
			if decision.err != nil && (outcome != dictationAvailableToCopy || s.uninsertedDictation != r.Transcript.Text) {
				t.Fatalf("outcome=%v available=%q", outcome, s.uninsertedDictation)
			}
		})
	}
}

func TestFinishDictationOutputPropagatesTextoutputReceipt(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.CopyDictationToClipboard = true
	s.clipboardWrite = func(string) error {
		t.Fatal("textoutput handled the clipboard transaction; a second copy would overwrite it")
		return nil
	}
	token := xiaomiRouteSessionToken(t, 1)
	press := s.beginHistoryPress(token)
	press.released.Store(true)
	deliver := s.finalTranscriptDelivery(func(actual bridge.SessionToken, text string, options directFinalOptions) (bool, error) {
		keep := options.keep
		if actual != token || text != "整句" || !keep {
			t.Fatalf("token=%v text=%q keep=%v", actual, text, keep)
		}
		return true, nil
	})
	completion := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "整句"}}
	var traces []dictationOutputTrace
	outcome, err := s.finishDictationOutputWithTrace(token, press, completion, deliver,
		func(_ bridge.SessionToken, trace dictationOutputTrace) { traces = append(traces, trace) })
	if err != nil || outcome != dictationInserted || s.clipboardPress != nil {
		t.Fatalf("outcome=%v err=%v pending clipboard=%v", outcome, err, s.clipboardPress)
	}
	if len(traces) != 1 || traces[0].result != dictationOutputTraceInserted ||
		traces[0].status != dictation.ConfirmedInserted || !traces[0].attempted ||
		!traces[0].clipboardHandled || traces[0].errorCode != "none" {
		t.Fatalf("settlement receipt = %+v", traces)
	}
}

func TestBlockedDirectTargetKeepsFinalPromptsPermissionAndNeverRetries(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.KeepDictationText = true
	token := xiaomiRouteSessionToken(t, 1)
	press := s.beginHistoryPress(token)
	completion := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "可复制整句"}}
	captureErr := fmt.Errorf("private target detail: %w", textoutput.ErrPermissionDenied)
	deliveries := 0
	deliver := func(bridge.SessionToken, string) (bool, error) {
		deliveries++
		return false, captureErr
	}
	var firstTrace, duplicateTrace dictationOutputTrace
	outcome, err := s.finishDictationOutputWithTrace(token, press, completion, deliver,
		func(_ bridge.SessionToken, trace dictationOutputTrace) { firstTrace = trace })
	if !errors.Is(err, textoutput.ErrPermissionDenied) || outcome != dictationDeliveryFailed {
		t.Fatalf("blocked delivery = %v, %v", outcome, err)
	}
	if s.uninsertedDictation != completion.Transcript.Text || !s.outputNeedsPermission ||
		s.voiceStartBlocked != "" || s.dictationDeliveryNotice == nil || s.dictationDeliveryNotice.token != token {
		t.Fatalf("copy=%q permission=%v prompt=%q", s.uninsertedDictation, s.outputNeedsPermission, s.voiceStartBlocked)
	}
	if firstTrace.status != dictation.BlockedBeforeSend || firstTrace.errorCode != "permission_denied" ||
		!firstTrace.attempted || firstTrace.clipboardHandled {
		t.Fatalf("blocked receipt = %+v", firstTrace)
	}
	duplicate, duplicateErr := s.finishDictationOutputWithTrace(token, press, completion, deliver,
		func(_ bridge.SessionToken, trace dictationOutputTrace) { duplicateTrace = trace })
	if duplicateErr != nil || duplicate != dictationNoDelivery || deliveries != 1 {
		t.Fatalf("duplicate delivery = %v, %v, calls=%d", duplicate, duplicateErr, deliveries)
	}
	if duplicateTrace.result != dictationOutputTraceNotClaimed || s.uninsertedDictation != completion.Transcript.Text {
		t.Fatalf("duplicate changed fallback: trace=%+v copy=%q", duplicateTrace, s.uninsertedDictation)
	}
}

func TestNotEditablePromptClearsOnNextVoiceAction(t *testing.T) {
	s := &shell{}
	s.tools = builtInVoiceTools()
	s.currentVoiceTool = appleSpeechToolID
	token := xiaomiRouteSessionToken(t, 1)
	press := s.beginHistoryPress(token)
	completion := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "整句"}}
	var deliveries int
	blocked := func(bridge.SessionToken, string) (bool, error) {
		deliveries++
		return false, textoutput.ErrNotEditable
	}
	outcome, err := s.finishDictationOutputWithTrace(token, press, completion, blocked, nil)
	if outcome != dictationDeliveryFailed || !errors.Is(err, textoutput.ErrNotEditable) ||
		s.voiceStartBlocked != "" || s.outputNeedsPermission || s.dictationDeliveryNotice == nil ||
		s.dictationDeliveryNotice.token != token || s.dictationDeliveryNotice.message != "本次未写入，可从菜单栏复制" {
		t.Fatalf("outcome=%v err=%v blocked=%q notice=%+v permission=%v", outcome, err, s.voiceStartBlocked, s.dictationDeliveryNotice, s.outputNeedsPermission)
	}
	next, err := bridge.NewActionPlan(bridge.ActionSpec{
		ToolID: appleSpeechToolID, ActionID: "dictation", CandidateRaw: "verified", Revision: 1,
		Scope: bridge.ActionGlobal, Trigger: bridge.ActionHold, Request: bridge.RequestStart, ReleaseRequest: bridge.RequestFinish,
	}, "RightCommand")
	testutil.NoError(t, err)
	testutil.NoError(t, s.preflightToolAction(next))
	s.finishDictationOutputWithTrace(token, press, completion, blocked, nil)
	if s.dictationDeliveryNotice != nil || deliveries != 1 || s.uninsertedDictation != completion.Transcript.Text {
		t.Fatalf("notice=%+v old delivery attempts=%d copy=%q", s.dictationDeliveryNotice, deliveries, s.uninsertedDictation)
	}
}

func TestDictationDeliveryNoticeClearsOnCopyCancelAndSuccess(t *testing.T) {
	for _, action := range []string{"copy", "cancel", "success"} {
		t.Run(action, func(t *testing.T) {
			s := &shell{}
			token := xiaomiRouteSessionToken(t, 1)
			s.uninsertedDictation = "可复制整句"
			s.clipboardWrite = func(text string) error {
				if action != "copy" || text != "可复制整句" {
					t.Fatalf("unexpected clipboard write: %q", text)
				}
				return nil
			}
			s.showDictationDeliveryNotice(token, "本次未写入，可从菜单栏复制")
			switch action {
			case "copy":
				s.copyUninsertedDictation()
				if s.uninsertedDictation != "" {
					t.Fatal("copy did not consume saved text")
				}
			case "cancel":
				s.finishDictationOutputWithTrace(token, nil, audiosession.Completion{Err: context.Canceled}, nil, nil)
			case "success":
				completion := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "整句"}}
				s.finishDictationOutputWithTrace(token, nil, completion, func(bridge.SessionToken, string) (bool, error) {
					return false, nil
				}, nil)
			}
			if s.dictationDeliveryNotice != nil || s.voiceStartBlocked != "" {
				t.Fatalf("notice survived %s: %+v", action, s.dictationDeliveryNotice)
			}
		})
	}
}

func TestDirectProvidersUseOneClaimWithTheirOwnHistorySource(t *testing.T) {
	for _, id := range []string{appleSpeechToolID, hexStreamToolID, openAISpeechToolID} {
		t.Run(id, func(t *testing.T) {
			s := &shell{}
			s.tools = builtInVoiceTools()
			s.currentVoiceTool = id
			wantRecognizer := ""
			if id == openAISpeechToolID {
				configureMappingBatchChoices(t, s, openAIProvider)
				wantRecognizer = "GPT-Transcribe · OpenAI"
			}
			s.preferencesState.value.KeepDictationText = true
			s.preferencesState.value.CopyDictationToClipboard = true
			s.historyJobs = newHistoryJobQueue()
			s.audioPost = func(f func()) { f() }
			writes, copies := 0, 0
			s.clipboardWrite = func(string) error { copies++; return nil }
			token := xiaomiRouteSessionToken(t, 1)
			p := s.beginHistoryPress(token)
			p.released.Store(true)
			deliver := func(bridge.SessionToken, string) (bool, error) { writes++; return false, nil }
			c := audiosession.Completion{SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: "提供器返回"}}
			s.currentVoiceTool = "voice-wetype"
			outcome, err := s.finishDictationOutput(token, p, c, deliver)
			c.Transcript.Text = "重复回执"
			s.finishDictationOutput(token, p, c, deliver)
			if outcome != dictationInserted || err != nil || writes != 1 || copies != 1 || historyJobCountForTest(s.historyJobs) != 1 {
				t.Fatalf("delivery=%v, err=%v, writes=%d, copies=%d", outcome, err, writes, copies)
			}
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			runHistoryJobForTest(t, s.historyJobs, store)
			row, err := store.Get(p.id)
			if err != nil || row.ToolID != id || row.ToolName != p.toolName || row.Transcript != "提供器返回" ||
				row.TranscriptSource != dictationhistory.TranscriptSourceProvider || row.TranscriptRecognizer != wantRecognizer ||
				historyRow(row).TranscriptSource != p.toolName+"（直接返回）" {
				t.Fatalf("history=%+v err=%v", row, err)
			}
		})
	}
}

func TestEmptyDirectResultStillRetainsRecording(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.KeepDictationAudio = true
	s.historyJobs = newHistoryJobQueue()
	s.audioPost = func(f func()) { f() }
	token := xiaomiRouteSessionToken(t, 1)
	p := s.beginHistoryPress(token)
	c := audiosession.Completion{
		SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: " "},
		Recording: &audiosession.ReceiverPCM{Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{1, 2}},
	}
	s.finishDictationOutput(token, p, c, func(bridge.SessionToken, string) (bool, error) {
		t.Fatal("empty transcript attempted an editor write")
		return false, nil
	})
	if historyJobCountForTest(s.historyJobs) != 1 {
		t.Fatal("empty transcript dropped history recording")
	}
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	runHistoryJobForTest(t, s.historyJobs, store)
	row, err := store.Get(p.id)
	if err != nil || !row.HasAudio() || row.Transcript != "" {
		t.Fatalf("history=%+v err=%v", row, err)
	}
}

func TestDirectFinalRemainsAvailableWhenFocusEntersSecureInput(t *testing.T) {
	s := &shell{}
	token := xiaomiRouteSessionToken(t, 1)
	c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "待复制的听写"}}
	calls := 0
	delivery, err := s.finishDictationOutput(token, nil, c, func(bridge.SessionToken, string) (bool, error) {
		calls++
		return false, textoutput.ErrSecureInput
	})
	if err != nil || delivery != dictationAvailableToCopy || s.uninsertedDictation != c.Transcript.Text || calls != 1 {
		t.Fatalf("delivery=%v err=%v copy=%q attempts=%d", delivery, err, s.uninsertedDictation, calls)
	}
}

// A second final can reach the host after the first press has left its map.
// The target lease rejects it. Its error must never change a newer notice,
// the first receipt's copy action, permission hint, or clipboard owner.
func TestReplayedTargetReceiptPreservesOutcome(t *testing.T) {
	token, later := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	for _, first := range []error{nil, textoutput.ErrPermissionDenied, textoutput.ErrSecureInput, textoutput.ErrClipboardRestoreFailed} {
		for _, newer := range []bool{false, true} {
			for _, wrapped := range []bool{false, true} {
				s := &shell{}
				c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "first"}}
				s.finishDictationOutputWithTrace(token, nil, c, func(bridge.SessionToken, string) (bool, error) { return false, first }, nil)
				if newer {
					s.showDictationDeliveryNotice(later, "later")
					s.uninsertedDictation = "later"
					s.clipboardPress = &historyPress{token: later}
				}
				text, notice, owner, permission := s.uninsertedDictation, s.dictationDeliveryNotice, s.clipboardPress, s.outputNeedsPermission
				replay := textoutput.ErrAlreadySubmitted
				if wrapped {
					replay = fmt.Errorf("adapter: %w", replay)
				}
				c.Transcript.Text = "late"
				for range 3 {
					_, err := s.finishDictationOutputWithTrace(token, nil, c, func(bridge.SessionToken, string) (bool, error) { return false, replay }, nil)
					if !errors.Is(err, textoutput.ErrAlreadySubmitted) || s.uninsertedDictation != text || s.dictationDeliveryNotice != notice ||
						s.clipboardPress != owner || s.outputNeedsPermission != permission {
						t.Errorf("first=%v newer=%t wrapped=%t changed earlier outcome: %v", first, newer, wrapped, err)
						break
					}
				}
			}
		}
	}
}

func TestUnclaimedFinalReleasesOnlyOwnedRecording(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	for _, canceled := range []bool{false, true} {
		for _, n := range []int{1, 31, 320, 16001} {
			press := &historyPress{token: token}
			m := press.middleSession()
			if canceled {
				m.ObserveCapture(dictation.CaptureSnapshot{Token: token, Kind: dictation.CaptureCanceled})
			} else {
				m.Receive(dictation.Event{Token: token, Kind: dictation.EventFinal, Text: "first"})
			}
			samples := make([]int16, n)
			for i := range samples {
				samples[i] = 1
			}
			c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "late"},
				Recording:   &audiosession.ReceiverPCM{Token: token, Samples: samples},
				ReceiverPCM: &audiosession.ReceiverPCM{Token: token, Samples: []int16{7}}}
			(&shell{}).finishDictationOutputWithTrace(token, press, c, nil, nil)
			if c.Recording.Samples != nil || len(c.ReceiverPCM.Samples) != 1 || c.ReceiverPCM.Samples[0] != 7 {
				t.Errorf("canceled=%v n=%d: ownership not released correctly", canceled, n)
			}
			for _, v := range samples {
				if v != 0 {
					t.Errorf("canceled=%v n=%d: raw samples retained", canceled, n)
					break
				}
			}
		}
	}
}

// A final can fail before a target exists. Exercise the actual binding,
// one-shot lease and settlement without contacting an editor or pasteboard.
func TestDirectCaptureRecovery(t *testing.T) {
	for _, tc := range []struct {
		name                string
		cause               error
		code                string
		enabled, superseded bool
		copyErr             error
		recovery            string
	}{
		{name: "replaced", cause: textoutput.ErrFocusedElementChanged, code: "focused_element_changed", enabled: true, recovery: "copied"},
		{name: "expired", cause: context.DeadlineExceeded, code: "deadline_exceeded", enabled: true, recovery: "copied"},
		{name: "opt out", cause: context.DeadlineExceeded, code: "deadline_exceeded"},
		{name: "new press", cause: textoutput.ErrFocusedElementChanged, code: "focused_element_changed", enabled: true, superseded: true},
		{name: "new copy", cause: context.DeadlineExceeded, code: "deadline_exceeded", enabled: true, copyErr: textoutput.ErrClipboardChanged, recovery: "changed"},
		{name: "unavailable", cause: context.DeadlineExceeded, code: "deadline_exceeded", enabled: true, copyErr: textoutput.ErrClipboardUnavailable, recovery: "failed"},
		{name: "secure", cause: textoutput.ErrSecureInput, code: "secure_input", enabled: true},
		{name: "missing protection during drift", cause: errors.Join(textoutput.ErrProtectionUnknown, textoutput.ErrTargetChanged), code: "protection_unknown", enabled: true},
		{name: "secure during drift", cause: errors.Join(textoutput.ErrSecureInput, textoutput.ErrTargetChanged), code: "secure_input", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{tools: builtInVoiceTools(), currentVoiceTool: openAISpeechToolID}
			s.preferencesState.value.CopyDictationToClipboard = tc.enabled
			token := xiaomiRouteSessionToken(t, 1)
			const sentence = "本次定稿"
			copies, captures := 0, 0
			s.clipboardWrite = func(text string) error {
				copies++
				if text != sentence {
					t.Fatal("wrong final")
				}
				return tc.copyErr
			}
			press := s.beginHistoryPress(token)
			press.released.Store(true)
			var later *historyPress
			if tc.superseded {
				later = s.beginHistoryPress(xiaomiRouteSessionToken(t, 2))
			}
			h := newTranscriptTargetHandoff("test", func() (transcriptTarget, error) {
				return newDirectTranscriptTarget(nil, func() (transcriptTarget, error) {
					captures++
					return nil, fmt.Errorf("capture: %w", tc.cause)
				})
			})
			testutil.NoError(t, h.BeforeStart(context.Background()))
			target, err := h.Bind(token)
			testutil.NoError(t, err)
			defer h.CloseAndRetire(token)
			bindFinalTranscriptTarget(target, sentence)
			c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: sentence}}
			deliver := s.finalTranscriptDelivery(h.deliverFinal)
			var trace dictationOutputTrace
			outcome, err := s.finishDictationOutputWithTrace(token, press, c, deliver, func(_ bridge.SessionToken, got dictationOutputTrace) { trace = got })
			_, _ = s.finishDictationOutputWithTrace(token, press, c, deliver, nil)
			if tc.superseded {
				if err != nil || outcome != dictationNoDelivery || trace.result != dictationOutputTraceSuperseded || trace.attempted || copies != 0 || s.dictationDeliveryNotice != nil || s.uninsertedDictation != "" || s.clipboardPress != later {
					t.Fatal("retired capture changed the next press")
				}
				return
			}
			if err != nil || outcome != dictationAvailableToCopy || trace.status != dictation.BlockedBeforeSend || trace.errorCode != tc.code ||
				trace.clipboardHandled || s.uninsertedDictation != sentence || captures != 1 || trace.recoveryCopy != tc.recovery || copies != boolNumber(tc.recovery != "") || s.clipboardPress != later {
				t.Fatalf("outcome=%v err=%v trace=%+v captures=%d copies=%d retained=%v", outcome, err, trace, captures, copies, s.uninsertedDictation == sentence)
			}
			if s.dictationDeliveryNotice == nil || (s.dictationDeliveryNotice.message == "本次未写入，已复制到剪贴板") != (tc.recovery == "copied") {
				t.Fatalf("notice=%+v", s.dictationDeliveryNotice)
			}
			s.clipboardWrite = func(string) error { copies++; return nil }
			s.copyUninsertedDictation()
			if s.uninsertedDictation != "" || copies != 1+boolNumber(tc.recovery != "") {
				t.Fatal("manual recovery failed")
			}
		})
	}
}

func TestRevokedAfterSendCannotPublishDesktopFeedbackOrRetry(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.CopyDictationToClipboard = true
	s.clipboardWrite = func(string) error { t.Fatal("second write"); return nil }
	token := xiaomiRouteSessionToken(t, 1)
	p := s.beginHistoryPress(token)
	p.released.Store(true)
	c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "old"}}
	calls := 0
	deliver := func(bridge.SessionToken, string) (bool, error) {
		calls++
		s.revokeVoiceDesktop()
		s.uninsertedDictation = "next"
		return true, textoutput.ErrSentUnverified
	}
	var trace dictationOutputTrace
	s.finishDictationOutputWithTrace(token, p, c, deliver, func(_ bridge.SessionToken, got dictationOutputTrace) { trace = got })
	s.finishDictationOutput(token, p, c, deliver)
	if calls != 1 || trace.result != dictationOutputTraceSuperseded || !trace.attempted || trace.status != dictation.SentUnverified || s.uninsertedDictation != "next" || s.dictationDeliveryNotice != nil {
		t.Fatalf("calls=%d receipt=%+v", calls, trace)
	}
}

func TestRevokedVoiceRouteCannotRegainDesktop(t *testing.T) {
	s := &shell{}
	s.audioSession = &audioSessionHost{connection: &liveAudioConnection{}}
	s.tools, s.currentVoiceTool = builtInVoiceTools(), appleSpeechToolID
	tok := xiaomiRouteSessionToken(t, 1)
	s.liveAudio.connection, s.liveAudio.toolID, s.liveAudio.generation = s.audioSession.connection, s.currentVoiceTool, tok.Device().Generation()
	if s.desktopAllowed(s.beginHistoryPress(tok)) {
		t.Fatal("unowned connection authorized a write")
	}
	s.liveAudio.owner, s.audioSession.owner = tok.Device(), tok.Device()
	p := s.beginHistoryPress(tok)
	if !s.desktopAllowed(p) {
		t.Fatal("current route denied")
	}
	s.liveAudio.generation++
	if s.desktopAllowed(p) {
		t.Fatal("stale route retained desktop")
	}
	s.liveAudio.generation--
	if s.desktopAllowed(p) {
		t.Fatal("route restored revoked desktop")
	}
}

func TestDirectRecoveryProtectionUnknownLeavesMenuOnly(t *testing.T) {
	s := &shell{tools: builtInVoiceTools(), currentVoiceTool: openAISpeechToolID}
	s.preferencesState.value.CopyDictationToClipboard = true
	s.clipboardWrite = func(string) error { return textoutput.ErrSecureInput }
	token := xiaomiRouteSessionToken(t, 1)
	p := s.beginHistoryPress(token)
	p.released.Store(true)
	c := audiosession.Completion{Transcript: &audiosession.Transcript{Token: token, Text: "only in memory"}}
	var trace dictationOutputTrace
	s.finishDictationOutputWithTrace(token, p, c, func(bridge.SessionToken, string) (bool, error) {
		return false, errors.Join(errDirectFocusUnavailable, context.DeadlineExceeded)
	}, func(_ bridge.SessionToken, r dictationOutputTrace) { trace = r })
	if trace.recoveryCopy != "blocked" || s.dictationDeliveryNotice == nil || s.dictationDeliveryNotice.message != "本次未写入，可从菜单栏复制" || s.uninsertedDictation != c.Transcript.Text {
		t.Fatalf("unsafe copy receipt: %+v", trace)
	}
}

func TestHistoryReceiptAfterSaveAndOnlyOnce(t *testing.T) {
	for _, tc := range []struct {
		name             string
		rejection        error
		delivery, detail string
	}{
		{"verified", nil, "", ""},
		{"blocked", errDirectFocusUnavailable, dictationhistory.DeliveryBlocked, ""},
		{"selection", fmt.Errorf("wrapped: %w", textoutput.ErrSelectionChanged), dictationhistory.DeliveryBlocked, dictationhistory.DetailSelectionChanged},
		{"unverified", textoutput.ErrSentUnverified, dictationhistory.DeliveryUnverified, ""},
		{"restore", textoutput.ErrClipboardRestoreFailed, dictationhistory.DeliveryRestoreFailed, ""},
		{"replay", textoutput.ErrAlreadySubmitted, "", ""},
		{"cancel", context.Canceled, "", ""},
		{"unclassified", errors.New("unknown"), "", ""},
		{"deadline without a send receipt", context.DeadlineExceeded, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(f func()) { f() }}
			s.preferencesState.value = defaultHostPreferences()
			token := xiaomiRouteSessionToken(t, 1)
			p := s.beginHistoryPress(token)
			p.direct = true
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			completion := audiosession.Completion{Event: bridge.SourceDrained(token), SourceFinished: true, Transcript: &audiosession.Transcript{Token: token, Text: "本句"}}
			writes := 0
			for range 2 {
				s.finishDictationOutput(token, p, completion, func(bridge.SessionToken, string) (bool, error) {
					writes++
					if historyJobCountForTest(s.historyJobs) != 1 {
						t.Fatal("initial save missing or duplicated")
					}
					runHistoryJobForTest(t, s.historyJobs, store)
					row, err := store.Get(p.id)
					if err != nil || row.Transcript != "本句" || row.Outcome != (dictationhistory.Outcome{}) {
						t.Fatal(row, err)
					}
					return false, tc.rejection
				})
			}
			if writes != 1 || historyJobCountForTest(s.historyJobs) != boolNumber(tc.delivery != "") {
				t.Fatal(writes, historyJobCountForTest(s.historyJobs))
			}
			if tc.delivery != "" {
				runHistoryJobForTest(t, s.historyJobs, store)
			}
			rows, err := store.List()
			if err != nil || len(rows) != 1 || rows[0].Outcome != (dictationhistory.Outcome{Delivery: tc.delivery, Detail: tc.detail}) {
				t.Fatal(rows, err)
			}
		})
	}
}
