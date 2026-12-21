// [INPUT] 外部输入法回执与备用定稿
// [OUTPUT] 受剪贴板代次约束的单次交付和只读历史更新
// [POS] 宿主的输入法会话结算回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

type readyDictationRelay struct {
	done             chan struct{}
	evidenceRead     chan struct{}
	native           string
	noCommit         bool
	writes           []string
	closed           bool
	target           bool
	calls            int
	clipboardHandled bool
	sawKeep          bool
	delivery         textoutput.DeliveryStatus
}

func (*readyDictationRelay) Stop()                   {}
func (r *readyDictationRelay) Done() <-chan struct{} { return r.done }
func (r *readyDictationRelay) Evidence() textoutput.DictationEditorEvidence {
	if r.evidenceRead != nil {
		close(r.evidenceRead)
	}
	if r.native != "" {
		return textoutput.DictationEditorCommitted
	}
	if r.noCommit {
		return textoutput.DictationEditorNoCommit
	}
	return textoutput.DictationEditorUnobserved
}
func (r *readyDictationRelay) Close() { r.closed = true }
func (r *readyDictationRelay) Settle(text string, delivery textoutput.DictationRelayDelivery) textoutput.DictationRelayResult {
	r.calls++
	r.sawKeep = delivery.KeepClipboard
	if r.native != "" && (!delivery.ReceiverStopped || text == "") {
		return textoutput.DictationRelayResult{Text: r.native, Observed: true, Delivered: true}
	}
	if text != "" && delivery.Allowed && r.target {
		r.writes = append(r.writes, text)
	}
	return textoutput.DictationRelayResult{Text: text, Delivered: delivery.Allowed && r.target, ClipboardHandled: r.clipboardHandled, Delivery: r.delivery}
}

func TestLateDictationCopiesEachResultWithoutChangingCurrentText(t *testing.T) {
	s := &shell{uninsertedDictation: "当前听写"}
	s.offerLateDictationResult(xiaomiRouteSessionToken(t, 1), "较早的一句")
	s.offerLateDictationResult(xiaomiRouteSessionToken(t, 2), "接下来一句")
	s.clipboardWrite = func(string) error { return errors.New("clipboard unavailable") }
	s.copyLateDictationResult()
	if len(s.lateDictationResults) != 2 {
		t.Fatal("a failed clipboard write consumed a result")
	}
	var copied []string
	s.clipboardWrite = func(text string) error {
		copied = append(copied, text)
		return nil
	}
	s.copyLateDictationResult()
	s.copyLateDictationResult()
	s.copyLateDictationResult()
	if !slices.Equal(copied, []string{"较早的一句", "接下来一句"}) || len(s.lateDictationResults) != 0 ||
		s.uninsertedDictation != "当前听写" {
		t.Fatalf("copied=%v, remaining=%v, current=%q", copied, s.lateDictationResults, s.uninsertedDictation)
	}
}

func TestTurningOffAutomaticFallbackCancelsPendingRecognition(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "waiting for the input method"
		if queued {
			name = "waiting for the recognizer slot"
		}
		t.Run(name, func(t *testing.T) {
			s := &shell{preferencesState: preferencesState{
				path: filepath.Join(t.TempDir(), "preferences.json"), value: defaultHostPreferences(),
			}}
			gate := s.dictationRecoveryGate()
			if queued {
				gate <- struct{}{}
				defer func() { <-gate }()
			}
			calls := make(chan struct{}, 1)
			s.relayTranscriber = func(context.Context, int, []int16) (dictationFinal, error) {
				calls <- struct{}{}
				return dictationFinal{text: "已启动转写"}, nil
			}
			token := xiaomiRouteSessionToken(t, 1)
			observer := &readyDictationRelay{done: make(chan struct{}), noCommit: true}
			if queued {
				observer.evidenceRead = make(chan struct{})
			}
			press := &historyPress{token: token, relay: observer}
			press.released.Store(true)
			s.relayPress = press
			posts := make(chan func(), 1)
			s.settleAudioRelay(press, audiosession.Completion{
				Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true,
				Recording: &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: []int16{1, 2}, Status: audiosession.PCMHistoryComplete},
			}, func(apply func()) { posts <- apply })
			if queued {
				close(observer.done)
				select {
				case <-observer.evidenceRead:
				case <-time.After(time.Second):
					t.Fatal("relay did not report the missing commit")
				}
			}
			testutil.NoError(t, s.applyAutomaticDictationFallback(false))
			if !queued {
				testutil.NoError(t, s.applyAutomaticDictationFallback(true))
				close(observer.done)
			}
			select {
			case apply := <-posts:
				apply()
				if len(calls) != 0 || observer.calls != 1 || len(observer.writes) != 0 {
					t.Fatalf("pending recognition ran after disable: calls=%d editor=%+v", len(calls), observer)
				}
			case <-time.After(time.Second):
				t.Fatal("disabling did not unblock queued recognition")
			}
		})
	}
}

func TestTurningOffAutomaticFallbackBeforeDeliveryDiscardsRecognizedResult(t *testing.T) {
	s := &shell{preferencesState: preferencesState{
		path: filepath.Join(t.TempDir(), "preferences.json"), value: defaultHostPreferences(),
	}}
	s.relayTranscriber = func(context.Context, int, []int16) (dictationFinal, error) {
		return dictationFinal{text: "已准备交付的备用文字"}, nil
	}
	token := xiaomiRouteSessionToken(t, 1)
	done := make(chan struct{})
	close(done)
	observer := &readyDictationRelay{done: done, noCommit: true, target: true}
	press := &historyPress{token: token, relay: observer}
	press.released.Store(true)
	s.relayPress = press
	posts := make(chan func(), 1)
	s.settleAudioRelay(press, audiosession.Completion{
		Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true,
		Recording: &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: []int16{1, 2}, Status: audiosession.PCMHistoryComplete},
	}, func(apply func()) { posts <- apply })
	select {
	case apply := <-posts:
		testutil.NoError(t, s.applyAutomaticDictationFallback(false))
		apply()
	case <-time.After(time.Second):
		t.Fatal("recognition did not reach the delivery checkpoint")
	}
	if len(observer.writes) != 0 || s.uninsertedDictation != "" || len(s.lateDictationResults) != 0 {
		t.Fatal("disabled recovery still delivered automatic text")
	}
}

func TestAudioRelayJoinsSourceEOFWithOneHistoryRow(t *testing.T) {
	const sentence = "本次听写。"
	samples := []int16{1, -1, 4, 9, -3, 77}
	for _, tc := range []struct {
		name                                                                                                         string
		native, receiverStopped, target, keepAudio, newer, noCommit, incomplete, receiverUnknown, configuredProvider bool
	}{
		{name: "same field observed commit", native: true},
		{name: "recover despite a prior editor commit", receiverStopped: true, native: true},
		{name: "recover from loss through source EOF", receiverStopped: true, target: true, keepAudio: true},
		{name: "recover with configured provider under the IME tool", receiverStopped: true, target: true, configuredProvider: true},
		{name: "healthy opaque editor keeps audio without replay", target: true, keepAudio: true},
		{name: "verified readable fields without a commit", target: true, noCommit: true},
		{name: "early stop without complete source PCM", receiverStopped: true, target: true, incomplete: true},
		{name: "unclassified receiver failure", receiverUnknown: true, target: true},
		{name: "no writable focus leaves a copy", receiverStopped: true},
		{name: "older interrupted result updates history only", receiverStopped: true, target: true, newer: true},
		{name: "older verified missing commit updates history only", noCommit: true, target: true, newer: true},
		{name: "older observed native commit does not become a second copy", native: true, target: true, newer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := tc.native
			wantFallback := (tc.receiverStopped || tc.noCommit) && !tc.incomplete
			recognizer, recognizerPlugin := appleFallbackRecognizerName, appleSpeechToolID
			if tc.configuredProvider {
				recognizer, recognizerPlugin = customProvider.name, openAISpeechToolID
			}
			var transcriptions int
			posts := make(chan func(), 2)
			s := &shell{}
			s.preferencesState.value.KeepDictationText = true
			s.preferencesState.value.KeepDictationAudio = tc.keepAudio
			s.historyJobs = newHistoryJobQueue()
			s.audioPost = func(f func()) { posts <- f }
			s.relayTranscriber = func(_ context.Context, rate int, got []int16) (dictationFinal, error) {
				transcriptions++
				if rate != 16000 || !slices.Equal(got, samples) {
					t.Errorf("unexpected transcription rate=%d PCM=%v", rate, got)
				}
				return dictationFinal{text: sentence, recognizer: recognizer, pluginID: recognizerPlugin}, nil
			}
			token := xiaomiRouteSessionToken(t, 1)
			p := s.beginHistoryPress(token)
			p.released.Store(true)
			p.toolID, p.toolName = "voice-doubao", "豆包输入法"
			observer := &readyDictationRelay{done: make(chan struct{}), target: tc.target, noCommit: tc.noCommit}
			if native {
				observer.native = sentence
			}
			p.relay = observer
			s.relayPress = p
			host := &audioSessionHost{}
			host.historyPresses.Store(token, p)
			state := bridge.Snapshot{HasSession: true, Session: bridge.SessionSnapshot{Token: token, Phase: bridge.PhaseDraining}}
			recording := &audiosession.ReceiverPCM{Token: token, SampleRate: 16000, Samples: slices.Clone(samples), Status: audiosession.PCMHistoryComplete}
			c := audiosession.Completion{Event: bridge.SourceDrained(token), SourceFinished: true, SourcePCMRead: true, Recording: recording}
			if tc.receiverStopped {
				c.Event, c.Err, c.Recording, c.ReceiverPCM = bridge.SourceFailed(token), errCompatReceiverStopped, nil, recording
			}
			if tc.receiverUnknown {
				c.Event, c.Err, c.Recording, c.ReceiverPCM = bridge.SourceFailed(token), errCompatActiveReceiverMissing, nil, recording
			}
			if tc.incomplete {
				recording.Status = audiosession.PCMHistorySourceIncomplete
				c.SourceFinished = false
			}
			s.finishAudioPress(host, state, token, c)
			s.finishAudioPress(host, bridge.Snapshot{}, token, audiosession.Completion{Event: c.Event})
			var next *historyPress
			if tc.newer {
				next = s.beginHistoryPress(xiaomiRouteSessionToken(t, 2))
				s.relayPress = next
				next.released.Store(true)
				s.finishDictationOutput(next.token, next, audiosession.Completion{
					Transcript: &audiosession.Transcript{Token: next.token, Text: "下一句"},
				}, nil)
				s.uninsertedDictation = "下一句"
			}
			close(observer.done)
			select {
			case apply := <-posts:
				apply()
			case <-time.After(time.Second):
				t.Fatal("no audio relay completion posted")
			}
			wantWrites := 0
			if wantFallback && tc.target && !tc.newer {
				wantWrites = 1
			}
			wantCalls := 0
			if wantFallback {
				wantCalls = 1
			}
			if observer.calls != 1 || !observer.closed || len(observer.writes) != wantWrites || transcriptions != wantCalls {
				t.Errorf("transcriptions=%d, observer = %+v", transcriptions, observer)
			}
			wantCopy := ""
			if tc.newer {
				wantCopy = "下一句"
			} else if !tc.target && wantFallback {
				wantCopy = sentence
			}
			if s.uninsertedDictation != wantCopy {
				t.Fatalf("copy = %q, want %q", s.uninsertedDictation, wantCopy)
			}
			if len(s.lateDictationResults) != 0 {
				t.Fatalf("unexpected late result: %+v", s.lateDictationResults)
			}
			store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
			testutil.NoError(t, err)
			// The original record and its final transcript are serialized in
			// one history queue, even when the final arrives after another press.
			wantJobs := 1
			if native || wantFallback {
				wantJobs++
			}
			wantDelivery := ""
			if !native && !tc.receiverStopped && !tc.receiverUnknown && !tc.noCommit {
				wantDelivery = dictationhistory.DeliveryIMEUnobserved
			}
			if tc.newer && wantFallback {
				wantDelivery = dictationhistory.DeliveryAvailable
			}
			if wantDelivery != "" {
				wantJobs++
			}
			if next != nil {
				wantJobs += 2
			}
			if jobs := historyJobCountForTest(s.historyJobs); jobs != wantJobs {
				t.Errorf("history jobs = %d, want %d", jobs, wantJobs)
				wantJobs = jobs
			}
			for range wantJobs {
				runHistoryJobForTest(t, s.historyJobs, store)
				apply := <-posts
				apply()
			}
			if next != nil {
				second, err := store.Get(next.id)
				if err != nil || second.Transcript != "下一句" {
					t.Fatalf("next history = %+v, %v", second, err)
				}
			}
			row, err := store.Get(p.id)
			wantText := sentence
			wantState := dictationhistory.TranscriptAvailable
			var wantSource dictationhistory.TranscriptSource
			var wantRecognizer string
			if native {
				wantSource = dictationhistory.TranscriptSourceObservedEditor
			}
			if wantFallback {
				wantSource = dictationhistory.TranscriptSourceFallback
				wantRecognizer = recognizer
			}
			if !native && !wantFallback {
				wantText = ""
				wantState = dictationhistory.TranscriptUnavailable
			}
			if err != nil || row.Outcome.Delivery != wantDelivery || row.Transcript != wantText || row.TranscriptState != wantState || row.TranscriptSource != wantSource || row.TranscriptRecognizer != wantRecognizer || row.ToolName != p.toolName || row.HasAudio() != tc.keepAudio {
				t.Fatalf("history = %+v, %v", row, err)
			}
		})
	}
}

func TestRelayCaptionReturnsToLocalAfterNativeDraft(t *testing.T) {
	ctx := context.Background()
	first, next := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	var feed voiceInterimFeed
	feed.SetEnabled(true)
	feed.Begin(first)
	feed.allowLocal(ctx, first, true)
	feed.Publish(first, "本机", "")
	feed.publishNative(ctx, first, "输入法")
	feed.Publish(first, "本机持续更新", "")
	if got := feed.Snapshot(first); got.Tentative != "输入法" {
		t.Fatalf("native draft = %+v", got)
	}
	feed.publishNative(ctx, first, "")
	if got := feed.Snapshot(first); got.Stable != "本机持续更新" {
		t.Fatalf("local fallback = %+v", got)
	}
	feed.allowLocal(ctx, first, false)
	if got := feed.Snapshot(first); !got.Clear {
		t.Fatalf("unverified focus displays %+v", got)
	}
	feed.End(first)
	feed.Begin(next)
	feed.allowLocal(ctx, first, true)
	if got := feed.Snapshot(next); got != (voiceInterimDraft{}) {
		t.Fatalf("old caption reached next press: %+v", got)
	}
}

func TestDictationRelayPasteOwnsClipboardRetention(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.CopyDictationToClipboard = true
	s.clipboardWrite = func(string) error {
		t.Fatal("relay settlement attempted another clipboard write")
		return nil
	}
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	p.released.Store(true)
	observer := &readyDictationRelay{clipboardHandled: true}
	p.relay, s.relayPress = observer, p
	s.completeAudioRelay(p, dictationFinal{text: "保留整句", source: dictationhistory.TranscriptSourceFallback}, true, true)
	if !observer.sawKeep || s.clipboardPress != nil || s.uninsertedDictation != "保留整句" {
		t.Fatalf("keep=%v, pending clipboard=%v, available=%q", observer.sawKeep, s.clipboardPress != nil, s.uninsertedDictation)
	}
}

func TestDictationRelayDeliveryTraceUsesOnlyFixedOutcome(t *testing.T) {
	const transcript = "private dictated text\nresult=forged"
	for _, tc := range []struct {
		result, native, fallback, wantCopy string
		superseded, writable               bool
	}{
		{result: "delivered", native: transcript},
		{result: "delivered", fallback: transcript, writable: true},
		{result: "available-to-copy", fallback: transcript, wantCopy: transcript},
		{result: "superseded", native: transcript, superseded: true, wantCopy: "new press"},
		{result: "superseded", fallback: transcript, superseded: true, writable: true, wantCopy: "new press"},
		{result: "empty", fallback: " "},
	} {
		t.Run(tc.result, func(t *testing.T) {
			s := &shell{}
			token := xiaomiRouteSessionToken(t, 1)
			relay := &readyDictationRelay{native: tc.native, target: tc.writable}
			p := &historyPress{token: token, relay: relay}
			p.released.Store(true)
			if tc.superseded {
				s.relayPress = &historyPress{token: xiaomiRouteSessionToken(t, 2)}
				s.uninsertedDictation = "new press"
			} else {
				s.relayPress = p
			}
			final := dictationFinal{text: tc.fallback, source: dictationhistory.TranscriptSourceFallback}
			outcome := s.completeAudioRelay(p, final, true, false)
			line := dictationRelayDeliveryTraceRecord(time.Unix(0, 0), 42, token, outcome)
			want := "time=1970-01-01T00:00:00Z pid=42 generation=1 press=0 session=1 event=dictation_relay_delivery stage= result=" + strings.ReplaceAll(tc.result, "-", "_")
			if line != want || s.uninsertedDictation != tc.wantCopy || (tc.superseded && (len(relay.writes) != 0 || len(s.lateDictationResults) != 0)) {
				t.Fatalf("record=%q, want=%q, copy=%q, writes=%v", line, want, s.uninsertedDictation, relay.writes)
			}
		})
	}
}

func TestDictationRelayClaimPrecedesEditorMutation(t *testing.T) {
	s := &shell{}
	p := &historyPress{token: xiaomiRouteSessionToken(t, 1)}
	observer := &readyDictationRelay{target: true}
	p.relay, s.relayPress = observer, p
	p.released.Store(true)
	s.acceptDictationFinal(p.token, p, "已认领的终稿", dictationhistory.TranscriptSourceObservedEditor)

	outcome := s.completeAudioRelay(p, dictationFinal{
		text: "迟到的兜底", source: dictationhistory.TranscriptSourceFallback,
	}, true, true)
	if outcome != relaySuperseded || observer.calls != 0 || len(observer.writes) != 0 {
		t.Fatalf("second final reached editor: outcome=%s observer=%+v", outcome, observer)
	}
}

func TestAudioRelaySentUnverifiedIsNotOfferedForReplay(t *testing.T) {
	s := &shell{uninsertedDictation: "prior"}
	s.preferencesState.value.CopyDictationToClipboard = true
	token := xiaomiRouteSessionToken(t, 1)
	p := s.beginHistoryPress(token)
	p.released.Store(true)
	observer := &readyDictationRelay{delivery: textoutput.DeliverySentUnverified, clipboardHandled: true}
	p.relay = observer
	s.relayPress = p
	s.clipboardPress = p
	copies := 0
	s.clipboardWrite = func(string) error { copies++; return nil }
	s.preferencesState.value.CopyDictationToClipboard = true
	outcome := s.completeAudioRelay(p, dictationFinal{text: "fixture", source: dictationhistory.TranscriptSourceFallback}, true, true)
	if outcome != relaySentUnverified || copies != 0 || s.uninsertedDictation != "" || observer.calls != 1 {
		t.Fatalf("outcome=%s copies=%d manual remainder=%t settlements=%d",
			outcome, copies, s.uninsertedDictation != "", observer.calls)
	}
}

func TestFailedRelayOffersCompleteInterruptedRecordingForRetry(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	recording := &audiosession.ReceiverPCM{
		Token: token, SampleRate: 16000, Status: audiosession.PCMHistoryComplete,
		Samples: []int16{1, -2, 3},
	}
	s := &shell{interruptedRecording: recording}
	s.relayTranscriber = func(context.Context, int, []int16) (dictationFinal, error) {
		return dictationFinal{}, applespeech.ErrAssetsUnavailable
	}
	done := make(chan struct{})
	close(done)
	p := &historyPress{token: token, relay: &readyDictationRelay{done: done}}
	p.released.Store(true)
	s.relayPress = p
	posts := make(chan func(), 1)
	s.settleAudioRelay(p, audiosession.Completion{
		Event: bridge.SourceFailed(token), Err: errCompatReceiverStopped,
		SourceFinished: true, SourcePCMRead: true, ReceiverPCM: recording,
	}, func(f func()) { posts <- f })
	runHostTask(t, posts)
	if s.interruptedDictation == nil || s.interruptedDictation.token != token {
		t.Fatal("the failed automatic recognizer left no way to retry the retained recording in MiMac")
	}
	if s.interruptedRecording != recording || s.uninsertedDictation != "" {
		t.Fatal("the failed recognizer replaced the recording or offered text")
	}
	if !s.canRetryRetainedDictation() {
		t.Fatal("history disabled left no retry for the complete in-memory recording")
	}
	if s.historyError != historyRetranscriptionError(applespeech.ErrAssetsUnavailable) {
		t.Fatal("missing assets did not surface a recovery action")
	}

	job := s.interruptedDictation
	job.historyID = "saved"
	s.historyRows = []historyPanelEntry{{ID: job.historyID, RecordingAvailable: true}}
	if s.canRetryRetainedDictation() {
		t.Fatal("a complete history row already offers the Apple retry")
	}
	s.historyRows[0].RecordingIncomplete = true
	if !s.canRetryRetainedDictation() {
		t.Fatal("a partial history row replaced the complete in-memory retry")
	}

	post := func(f func()) { posts <- f }
	s.retryRetainedDictation(func(_ context.Context, rate int, samples []int16) (dictationFinal, error) {
		if rate != 16000 || !slices.Equal(samples, recording.Samples) {
			t.Error("retry did not receive the full original capture")
		}
		return dictationFinal{}, applespeech.ErrAssetsUnavailable
	}, post)
	s.retryRetainedDictation(func(context.Context, int, []int16) (dictationFinal, error) {
		t.Error("retry queued a second recognizer")
		return dictationFinal{}, nil
	}, post)
	runHostTask(t, posts)
	if !s.canRetryRetainedDictation() || s.historyTranscribing() {
		t.Fatal("failed retry removed the recording or remained busy")
	}

	const recovered = "恢复的普通话"
	s.retryRetainedDictation(func(_ context.Context, rate int, samples []int16) (dictationFinal, error) {
		if rate != 16000 || !slices.Equal(samples, recording.Samples) {
			t.Error("successful retry did not receive the full original capture")
		}
		return dictationFinal{text: recovered}, nil
	}, post)
	runHostTask(t, posts)
	if s.canRetryRetainedDictation() || job.text != recovered || s.uninsertedDictation != "" ||
		len(p.relay.(*readyDictationRelay).writes) != 0 {
		t.Fatal("retry result was not confined to explicit copy")
	}
}

func TestDictationRelayLostClipboardOnlyOffersManualCopy(t *testing.T) {
	s := &shell{}
	s.preferencesState.value.CopyDictationToClipboard = true
	copies := 0
	s.clipboardWrite = func(string) error { copies++; return nil }
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	p.clipboardGuard = &textoutput.ClipboardGuard{}
	p.released.Store(true)
	observer := &readyDictationRelay{target: true}
	p.relay, s.relayPress = observer, p
	outcome := s.completeAudioRelay(p, dictationFinal{text: "fallback", source: dictationhistory.TranscriptSourceFallback}, true, true)
	if outcome != relayAvailableToCopy || observer.sawKeep || len(observer.writes) > 0 || copies != 0 || s.uninsertedDictation != "fallback" {
		t.Fatalf("outcome=%s writes=%d copies=%d", outcome, len(observer.writes), copies)
	}
	s.copyUninsertedDictation()
	if copies != 1 {
		t.Fatal("manual recovery lost")
	}
}

type readOnlyHistoryRelay struct{ readyDictationRelay }

func (r *readOnlyHistoryRelay) Settle(string, textoutput.DictationRelayDelivery) textoutput.DictationRelayResult {
	return textoutput.DictationRelayResult{Observed: true, HistoryOnly: true, Text: "原框新增", Delivery: textoutput.DeliveryBlockedBeforeSend, Diagnostic: textoutput.RelayDiagnostic{Reanchored: true}}
}

func TestRelayHistoryOnlyUpdatesOriginalRow(t *testing.T) {
	s := &shell{historyJobs: newHistoryJobQueue(), audioPost: func(f func()) { f() }}
	s.preferencesState.value.KeepDictationText = true
	s.preferencesState.value.CopyDictationToClipboard = true
	copies := 0
	s.clipboardWrite = func(string) error { copies++; return nil }
	p := s.beginHistoryPress(xiaomiRouteSessionToken(t, 1))
	p.released.Store(true)
	p.saved = true
	p.relay = &readOnlyHistoryRelay{}
	s.relayPress = p
	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	testutil.NoError(t, err)
	testutil.NoError(t, store.Save(dictationhistory.Record{ID: p.id, StartedAt: p.start, TranscriptState: dictationhistory.TranscriptUnobservedInputMethod, Outcome: dictationhistory.Outcome{Delivery: dictationhistory.DeliveryIMEUnobserved}}, nil))
	before, err := store.Get(p.id)
	testutil.NoError(t, err)
	s.mergeHistoryRow(historyRow(before))
	if s.historyRows[0].outcome.Delivery != dictationhistory.DeliveryIMEUnobserved {
		t.Fatal("missing initial warning")
	}
	if outcome := s.settleRelayHistory(p, dictationFinal{}, true, false, true); outcome != relayHistoryObserved {
		t.Fatal(outcome)
	}
	runHistoryJobForTest(t, s.historyJobs, store)
	row, err := store.Get(p.id)
	testutil.NoError(t, err)
	s.mergeHistoryRow(historyRow(row))
	if len(s.historyRows) != 1 || s.historyRows[0].ID != p.id || s.historyRows[0].Text != row.Transcript || s.historyRows[0].outcome.Delivery != "" || s.historyRows[0].revision == 0 {
		t.Fatal("stale panel row")
	}
	if row.Transcript != "原框新增" || row.TranscriptState != dictationhistory.TranscriptAvailable || row.TranscriptSource != dictationhistory.TranscriptSourceObservedEditor || row.Outcome.Delivery != "" || historyRow(row).outcome.Delivery != "" || copies != 0 || s.uninsertedDictation != "" || historyJobCountForTest(s.historyJobs) != 0 {
		t.Fatalf("state=%s source=%s delivery=%s copies=%d menu=%t", row.TranscriptState, row.TranscriptSource, row.Outcome.Delivery, copies, s.uninsertedDictation != "")
	}
}
