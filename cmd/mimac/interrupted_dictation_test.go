// [INPUT] 中断时保留的音频和目标
// [OUTPUT] 原句恢复或手动取回
// [POS] 宿主的中断录音恢复流程回归测试。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/applecaptions"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/dictationhistory"
	"mimac.local/mimac/internal/testutil"
)

type watchTestOrigin struct {
	recoverySelectionObserver
	pid    int32
	closed int
}

func (e *watchTestOrigin) CapturedProcessID() int32 { return e.pid }
func (e *watchTestOrigin) Close() error             { e.closed++; return nil }

type interruptedTargetProbe struct {
	recoverySelectionObserverProbe
	targetReads int
}

func (e *interruptedTargetProbe) CapturedTarget() *textoutput.DictationTarget {
	e.targetReads++
	return nil
}

func TestInterruptedFocusWatchBelongsToOnePress(t *testing.T) {
	first, next := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	var watch interruptedFocusWatch
	var started, stopped int
	observe := func(pid int32) func() bool {
		started++
		return func() bool { stopped++; return pid == 7 }
	}
	a, b := &watchTestOrigin{pid: 7}, &watchTestOrigin{}
	watch.start(first, a, observe)
	watch.start(first, nil, observe) // Duplicate early stop has no second anchor.
	if wrong, _ := watch.take(next); wrong != nil || stopped != 0 {
		t.Fatal("unrelated completion took the observer")
	}
	got, left := watch.take(first)
	if got != a || !left || stopped != 1 || a.closed != 0 {
		t.Fatal("matching completion lost ownership or the observed departure")
	}
	got.Close()
	watch.start(next, b, observe)
	watch.close()
	watch.close()
	if started != 1 || stopped != 1 || a.closed != 1 || b.closed != 1 {
		t.Fatal("unable to release each anchor exactly once")
	}
}

func TestInterruptedFocusRetiresOnCoreCancellation(t *testing.T) {
	host, tasks, _, _, _ := newTranscriptAudioHost(t, nil)
	_, token := beginTranscriptAudioSession(t, host)
	runHostTask(t, tasks)
	origin := &watchTestOrigin{pid: 1}
	stops := 0
	host.audioSession.interruptedFocus.start(token, origin, func(int32) func() bool {
		return func() bool { stops++; return false }
	})
	testutil.NoError(t, host.coordinator.step(bridge.RouteAvailable(false)))
	if origin.closed != 1 || stops != 1 || host.audioSession.interruptedFocus.origin != nil {
		t.Fatal("cancelling without a final result retained the focus observer")
	}
}

func TestInterruptedPressWithAutomaticFallbackOffRetainsRecordingAndClosesOrigin(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	pcm := &audiosession.ReceiverPCM{
		Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{1, -2},
	}
	s := &shell{relayTranscriber: func(context.Context, int, []int16) (dictationFinal, error) {
		t.Error("disabled automatic fallback started a recognizer")
		return dictationFinal{}, nil
	}}
	s.preferencesState.value.DisableDictationFallback = true
	s.preferencesState.value.KeepDictationText = true
	host := &audioSessionHost{toolID: "voice-doubao"}
	origin := &watchTestOrigin{pid: 1}
	host.interruptedFocus.start(token, origin, nil)
	state := bridge.Snapshot{HasSession: true}
	state.Session.Token, state.Session.Phase = token, bridge.PhaseDraining
	s.finishInterruptedPress(host, state, token, &historyPress{token: token, id: "interrupted", text: true},
		audiosession.Completion{Event: bridge.SourceFailed(token), Err: errCompatReceiverStopped, ReceiverPCM: pcm},
		func(func()) { t.Error("disabled automatic fallback scheduled a settlement") })
	if s.interruptedRecording != pcm || s.interruptedDictation != nil || origin.closed != 1 {
		t.Fatalf("interrupted press lost its retained recording or focus cleanup: recording=%p job=%p closes=%d",
			s.interruptedRecording, s.interruptedDictation, origin.closed)
	}
}

func TestInterruptedDictationPreservesNextPressAndMenuRecording(t *testing.T) {
	for _, retireBeforeResult := range []bool{false, true} {
		name := "result after next successful press"
		if retireBeforeResult {
			name = "result after newer interruption"
		}
		t.Run(name, func(t *testing.T) {
			clip := &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{1, -3, 7}}
			host := &shell{interruptedRecording: clip}
			origin := &watchTestOrigin{pid: 3}
			editorChecked, continueCheck := make(chan struct{}), make(chan struct{})
			posted := make(chan func(), 1)
			host.recoverInterruptedDictation(clip, origin, func() bool {
				close(editorChecked)
				<-continueCheck
				return true
			}, func(ctx context.Context, rate int, samples []int16) (string, error) {
				if ctx.Err() != nil || rate != 16000 || !slices.Equal(samples, []int16{1, -3, 7}) {
					t.Error("worker lost the admitted utterance or its format")
					return "", errors.New("incorrect recording")
				}
				return "恢复的第一句", nil
			}, func(f func()) { posted <- f })
			waitHostSignal(t, editorChecked)
			// Saving the WAV clears its original samples while recognition waits.
			host.replaceInterruptedRecording(nil)
			close(continueCheck)
			var publish func()
			select {
			case publish = <-posted:
			case <-time.After(3 * time.Second):
				t.Fatal("recovery did not return a result")
			}
			host.uninsertedDictation = "下一句"
			if retireBeforeResult {
				host.forgetInterruptedDictation()
			}
			publish()
			if host.uninsertedDictation != "下一句" {
				t.Fatal("the older result overwrote the next press")
			}
			if retireBeforeResult {
				if host.interruptedDictation != nil {
					t.Fatal("a retired result became available again")
				}
			} else if host.interruptedDictation == nil || host.interruptedDictation.text != "恢复的第一句" {
				t.Fatal("the completed recovery was unavailable for explicit copy")
			}
			host.forgetInterruptedDictation()
		})
	}
}

func TestNextVoicePressKeepsMenuResultAndDisablesAutomaticWriteback(t *testing.T) {
	job := &interruptedDictation{text: "旧的完整句", token: xiaomiRouteSessionToken(t, 1)}
	host := &shell{interruptedDictation: job}
	host.supersedeInterruptedDictation()
	if !job.superseded || job.text != "旧的完整句" {
		t.Fatalf("next press state = superseded:%t menuText:%q, want menu-only old result", job.superseded, job.text)
	}
}

func TestInterruptedAppleFallbackFinishingAfterNextPressStaysWithOriginalHistory(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	nextToken := xiaomiRouteSessionToken(t, 2)
	clip := &audiosession.ReceiverPCM{
		Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{1, -3, 7},
	}
	history := &historyPress{token: token, id: "original-press", text: true}
	nextHistory := &historyPress{token: nextToken, id: "next-press", text: true}
	core, err := bridge.NewCore(bridge.NewAudioBinding())
	testutil.NoError(t, err)
	s := &shell{coordinator: &deviceCoordinator{core: core}}
	s.preferencesState.value.KeepDictationText = true
	s.relayPress = history
	host := &audioSessionHost{toolID: "voice-doubao"}
	origin := &interruptedTargetProbe{recoverySelectionObserverProbe: recoverySelectionObserverProbe{
		processID: 27, classification: editorIdentitySwitched,
	}}
	host.interruptedFocus.start(token, origin, nil)
	state := bridge.Snapshot{HasSession: true}
	state.Session.Token, state.Session.Phase = token, bridge.PhaseDraining
	recognitionStarted, finishRecognition := make(chan struct{}), make(chan struct{})
	posted := make(chan func(), 1)
	t.Cleanup(s.stopAutomaticDictationFallback)
	s.relayTranscriber = func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
		if rate != clip.SampleRate || !slices.Equal(samples, clip.Samples) {
			t.Error("automatic fallback received an incomplete recording")
		}
		close(recognitionStarted)
		select {
		case <-finishRecognition:
		case <-ctx.Done():
			return dictationFinal{}, ctx.Err()
		}
		return dictationFinal{text: "上一句", recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
	}
	s.finishInterruptedPress(host, state, token, history,
		audiosession.Completion{Event: bridge.SourceFailed(token), Err: errCompatReceiverStopped, ReceiverPCM: clip},
		func(f func()) { posted <- f })
	select {
	case <-recognitionStarted:
	case <-time.After(time.Second):
		t.Fatal("automatic Apple fallback did not start")
	}
	job := s.interruptedDictation
	if s.interruptedRecording != clip || host.interruptedFocus.origin != nil || origin.classifyCalls != 1 {
		t.Fatal("receiver stop did not transfer the recording and classify the original focus once")
	}
	// This is the ownership transition performed on a newly accepted voice press.
	s.supersedeInterruptedDictation()
	s.relayPress = nextHistory
	s.uninsertedDictation = "下一句"
	close(finishRecognition)
	select {
	case settle := <-posted:
		settle()
	case <-time.After(time.Second):
		t.Fatal("automatic fallback did not settle")
	}
	if job == nil || !job.superseded || job.inserted || job.text != "" || len(s.lateDictationResults) != 0 {
		t.Fatalf("old result state = %+v, want history only", job)
	}
	if history.pendingFinal.text != "上一句" || history.pendingFinal.source != dictationhistory.TranscriptSourceFallback {
		t.Fatalf("old history final = %+v", history.pendingFinal)
	}
	if nextHistory.pendingFinal.text != "" || s.uninsertedDictation != "下一句" || origin.targetReads != 0 {
		t.Fatalf("old result reached newer output: next=%+v uninserted=%q targetReads=%d",
			nextHistory.pendingFinal, s.uninsertedDictation, origin.targetReads)
	}
	if origin.closeCalls != 1 {
		t.Fatalf("recovery target observer closed %d times, want once", origin.closeCalls)
	}
}

func TestInterruptedRecoveryDoesNotRunRecognitionWithoutConfirmedDeparture(t *testing.T) {
	clip := &audiosession.ReceiverPCM{Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{1}}
	origin := &watchTestOrigin{pid: 9}
	transcribed := make(chan struct{}, 1)
	host := &shell{interruptedRecording: clip}
	host.recoverInterruptedDictation(clip, origin, func() bool { return false }, func(context.Context, int, []int16) (string, error) {
		transcribed <- struct{}{}
		return "不应重识别", nil
	}, func(func()) { t.Error("same-field stop queued a transcription result") })
	select {
	case <-transcribed:
		t.Fatal("same-field stop started a second recognizer")
	case <-time.After(100 * time.Millisecond):
	}
	if host.interruptedDictation == nil || host.interruptedDictation.text != "" {
		t.Fatal("same-field stop created a duplicate full-sentence result")
	}
	host.forgetInterruptedDictation()
}

func TestWeTypeEarlyReceiverStopRecoversSameOrUnknownFieldWhileDoubaoKeepsItsGate(t *testing.T) {
	for _, test := range []struct {
		name     string
		toolID   string
		left     bool
		identity editorIdentityClassification
		want     bool
	}{
		{name: "WeType same editor", toolID: wetypeVoiceToolID, identity: editorIdentitySame, want: true},
		{name: "WeType unknown AX", toolID: wetypeVoiceToolID, identity: editorIdentityUnknown, want: true},
		{name: "Doubao same editor", toolID: "voice-doubao", identity: editorIdentitySame},
		{name: "Doubao switched editor", toolID: "voice-doubao", identity: editorIdentitySwitched, want: true},
		{name: "Doubao confirmed departure", toolID: "voice-doubao", left: true, identity: editorIdentityUnknown, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := interruptedRecoveryEligible(test.toolID, test.left, test.identity); got != test.want {
				t.Fatalf("recovery eligibility = %t, want %t", got, test.want)
			}
		})
	}
}

func TestAudioHostCapturesWeTypeEditorFromFrozenRouteIdentity(t *testing.T) {
	host, _, _, _, _ := newTranscriptAudioHost(t, nil)
	audioHost := host.audioSession
	audioHost.toolID = wetypeVoiceToolID
	origin := &watchTestOrigin{pid: 27}
	observes := 0
	audioHost.observeWeTypeEditor = func() recoverySelectionObserver {
		observes++
		return origin
	}
	_, token := beginTranscriptAudioSession(t, host)
	host.currentVoiceTool = "voice-doubao" // UI selection changed after route/session binding.
	if observes != 1 || audioHost.interruptedFocus.token != token || audioHost.interruptedFocus.origin != origin {
		t.Fatalf("prepared WeType anchor = calls:%d token:%v origin:%v", observes, audioHost.interruptedFocus.token, audioHost.interruptedFocus.origin)
	}
	got, left := audioHost.interruptedFocus.take(token)
	if got != origin || left {
		t.Fatalf("frozen WeType completion anchor = %v left=%t", got, left)
	}
	got.Close()
}

func TestRejectedRepeatedPrepareKeepsFirstPressObservers(t *testing.T) {
	host, _, _, _, _ := newTranscriptAudioHost(t, nil)
	audioHost := host.audioSession
	audioHost.toolID = wetypeVoiceToolID
	origin := &watchTestOrigin{pid: 27}
	observeCalls, historyCalls := 0, 0
	audioHost.observeWeTypeEditor = func() recoverySelectionObserver {
		observeCalls++
		return origin
	}
	observed, cancel := context.WithCancel(context.Background())
	press := &historyPress{cancel: cancel, observed: observed}
	audioHost.historyPolicy = func(bridge.SessionToken) *historyPress {
		historyCalls++
		return press
	}
	_, token := beginTranscriptAudioSession(t, host)

	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	testutil.NoError(t, audioHost.runtime.Close(ctx), "close runtime before duplicate prepare")
	if err := audioHost.Submit(bridge.PrepareSourceEffect{Token: token}); !errors.Is(err, audiosession.ErrClosed) {
		t.Fatalf("repeated prepare error = %v, want ErrClosed", err)
	}
	if observeCalls != 1 || historyCalls != 1 {
		t.Fatalf("preparation callbacks repeated: editor=%d history=%d", observeCalls, historyCalls)
	}
	if origin.closed != 0 || audioHost.interruptedFocus.token != token || audioHost.interruptedFocus.origin != origin {
		t.Fatal("rejected duplicate prepare closed or replaced the first editor observer")
	}
	if observed.Err() != nil {
		t.Fatal("rejected duplicate prepare cancelled the first history observer")
	}
	if saved, ok := audioHost.historyPresses.Load(token); !ok || saved != press {
		t.Fatal("rejected duplicate prepare removed the first history entry")
	}

	testutil.NoError(t, audioHost.Submit(bridge.CloseGateEffect{Token: token}), "close gate after shutdown")
	if err := audioHost.Submit(bridge.PrepareSourceEffect{Token: token}); !errors.Is(err, audiosession.ErrClosed) {
		t.Fatalf("stale prepare after gate close = %v, want ErrClosed", err)
	}
	if observeCalls != 1 || historyCalls != 1 || origin.closed != 1 || observed.Err() == nil {
		t.Fatalf("stale prepare reinitialized retired press: editor=%d history=%d close=%d historyErr=%v", observeCalls, historyCalls, origin.closed, observed.Err())
	}
}

func TestAudioHostDoesNotCaptureWeTypeEditorForAnotherTool(t *testing.T) {
	host, _, _, _, _ := newTranscriptAudioHost(t, nil)
	audioHost := host.audioSession
	audioHost.toolID = "voice-doubao"
	observes := 0
	audioHost.observeWeTypeEditor = func() recoverySelectionObserver {
		observes++
		return &watchTestOrigin{pid: 27}
	}
	beginTranscriptAudioSession(t, host)
	if observes != 0 || audioHost.interruptedFocus.origin != nil {
		t.Fatalf("non-WeType route captured an extra editor anchor: calls=%d origin=%v", observes, audioHost.interruptedFocus.origin)
	}
}

func TestRejectedNewPrepareDoesNotReplaceTheCurrentPressObservers(t *testing.T) {
	host, _, _, _, _ := newTranscriptAudioHost(t, nil)
	h := host.audioSession
	h.toolID = wetypeVoiceToolID
	editorCalls, historyCalls := 0, 0
	var captionReaders []*applecaptions.Consumer
	h.captionPolicy = func(token bridge.SessionToken) *localCaptionPress {
		reader := applecaptions.New(context.Background(), "", "", nil)
		captionReaders = append(captionReaders, reader)
		return &localCaptionPress{token: token, reader: reader}
	}
	h.observeWeTypeEditor = func() recoverySelectionObserver { editorCalls++; return &watchTestOrigin{pid: 27} }
	h.historyPolicy = func(bridge.SessionToken) *historyPress { historyCalls++; return &historyPress{} }
	first, token := beginTranscriptAudioSession(t, host)
	// Advance only Core. Runtime still has its first source, so it must decline
	// the next token, without touching this press's editor or history policy.
	core := host.coordinator.core
	if _, err := core.Step(bridge.SourceFailed(token)); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Step(bridge.VoiceEnded(first)); err != nil {
		t.Fatal(err)
	}
	second, err := bridge.NewPressToken(first.Device(), toolShortcutsTestButton, first.PressID()+1)
	testutil.NoError(t, err)
	if _, err = core.Step(bridge.VoiceBegan(second)); err != nil {
		t.Fatal(err)
	}
	next := core.Snapshot().Session.Token
	if next.ID() <= token.ID() {
		t.Fatal("fixture did not advance Core")
	}
	if err = h.Submit(bridge.PrepareSourceEffect{Token: next}); !errors.Is(err, audiosession.ErrResourceBusy) {
		t.Fatalf("second admission = %v", err)
	}
	if len(captionReaders) != 1 || h.localCaptionFor(token) != captionReaders[0] || captionReaders[0].Reason() != applecaptions.Unknown {
		t.Fatal("rejected press replaced or canceled the active caption reader")
	}
	if editorCalls != 1 || historyCalls != 1 {
		t.Fatalf("rejected press initialized editor=%d history=%d", editorCalls, historyCalls)
	}
	if _, ok := h.historyPresses.Load(next); ok {
		t.Fatal("rejected press owns a history record")
	}
	if err = h.Submit(bridge.CloseGateEffect{Token: token}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = h.Submit(bridge.PrepareSourceEffect{Token: next}); err != nil {
			t.Fatalf("retrying next press: %v", err)
		}
	}
	if len(captionReaders) != 2 || h.localCaptionFor(next) != captionReaders[1] || captionReaders[0].Reason() != applecaptions.Canceled {
		t.Fatal("admission retry did not replace the canceled reader exactly once")
	}
	if editorCalls != 2 || historyCalls != 2 {
		t.Fatalf("admitted retry initialized editor=%d history=%d", editorCalls, historyCalls)
	}
	if _, ok := h.historyPresses.Load(next); !ok {
		t.Fatal("accepted retry lacks its history record")
	}
}

func TestInterruptedHistoryReceivesTextWithoutAnEditor(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	clip := &audiosession.ReceiverPCM{Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{2, 4}}
	host := &shell{}
	host.preferencesState.value.KeepDictationText = true
	history := &historyPress{token: token, id: "this-press", text: true}
	posted := make(chan func(), 1)
	host.recoverInterruptedDictationForTool(context.Background(), "voice-doubao", history, clip, nil, func() bool { return false },
		func(_ context.Context, _ int, pcm []int16) (dictationFinal, error) {
			if !slices.Equal(clip.Samples, pcm) {
				t.Error("lost source PCM")
			}
			return dictationFinal{text: "完整的句子", recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
		}, func(f func()) { posted <- f })
	select {
	case f := <-posted:
		f()
	case <-time.After(3 * time.Second):
		t.Fatal("missing focus prevented recognition for history")
	}
	if history.pendingFinal.text != "完整的句子" || host.interruptedDictation.inserted || host.interruptedDictation.text != "" {
		t.Fatal("recognition for history must have its own result without an editor write")
	}
	host.forgetInterruptedDictation()
}

func TestFailedDirectRecoveryOffersRetryForTheRetainedRecording(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	recording := &audiosession.ReceiverPCM{Token: token, Status: audiosession.PCMHistoryComplete,
		SampleRate: 16000, Samples: []int16{2, -4, 8}}
	s := &shell{interruptedRecording: recording}
	origin := &watchTestOrigin{}
	posts := make(chan func(), 1)
	post := func(f func()) { posts <- f }
	s.recoverInterruptedDictationForTool(context.Background(), "voice-doubao", nil, recording, origin, func() bool { return true },
		func(context.Context, int, []int16) (dictationFinal, error) {
			return dictationFinal{}, applespeech.ErrAssetsUnavailable
		}, post)
	runHostTask(t, posts)
	if origin.closed != 1 || !s.canRetryRetainedDictation() || s.interruptedRecording != recording {
		t.Fatalf("direct recovery left closed=%d retry=%t retained=%t", origin.closed, s.canRetryRetainedDictation(), s.interruptedRecording == recording)
	}
	if s.historyError != historyRetranscriptionError(applespeech.ErrAssetsUnavailable) {
		t.Fatal("missing Apple assets were not shown to the user")
	}
	s.retryRetainedDictation(func(_ context.Context, rate int, samples []int16) (dictationFinal, error) {
		if rate != 16000 || !slices.Equal(samples, recording.Samples) {
			t.Error("retry lost original PCM")
		}
		return dictationFinal{text: "恢复的完整句"}, nil
	}, post)
	runHostTask(t, posts)
	if s.canRetryRetainedDictation() || s.interruptedDictation.text != "恢复的完整句" || s.interruptedDictation.inserted {
		t.Fatal("retried text was not reserved for explicit copy")
	}
}

func TestInterruptedRecoveryRespectsAnAlreadyClaimedFinal(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	clip := &audiosession.ReceiverPCM{Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{2, 4}}
	s := &shell{}
	s.preferencesState.value.KeepDictationText = true
	p := &historyPress{token: token, id: "this-press", text: true}
	posts := make(chan func(), 1)
	s.recoverInterruptedDictationForTool(context.Background(), "voice-doubao", p, clip, nil, func() bool { return true },
		func(context.Context, int, []int16) (dictationFinal, error) {
			return dictationFinal{text: "同一按压的迟到识别", recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
		}, func(f func()) { posts <- f })
	s.acceptDictationFinal(token, p, "已核实的提交", dictationhistory.TranscriptSourceObservedEditor)
	select {
	case f := <-posts:
		f()
	case <-time.After(time.Second):
		t.Fatal("recovery did not reach settlement")
	}
	if s.interruptedDictation.text != "" || s.interruptedDictation.inserted {
		t.Fatalf("second final reached the interrupted output: %+v", s.interruptedDictation)
	}
}

func TestRecordedDictationSharesSlotAndSkipsCancelledWork(t *testing.T) {
	s := &shell{}
	gate := s.dictationRecoveryGate()
	if gate != s.dictationRecoveryGate() || cap(gate) != 1 {
		t.Fatal("recorded dictation failed to reuse one recognition slot")
	}
	audio := &interruptedRecordingSnapshot{sampleRate: 16000, samples: []int16{1, -2}}
	inUse, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	type result struct {
		final dictationFinal
		err   error
	}
	finished := make(chan result, 1)
	go func() {
		final, err := transcribeRecordedDictation(context.Background(), gate, audio, dictationhistory.TranscriptSourceFallback,
			func(context.Context, int, []int16) (dictationFinal, error) {
				close(inUse)
				<-release
				return dictationFinal{text: "兜底文字", recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
			})
		finished <- result{final, err}
	}()
	select {
	case <-inUse:
	case <-time.After(time.Second):
		t.Fatal("no fallback recognizer started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := transcribeRecordedDictation(ctx, gate, audio, dictationhistory.TranscriptSourceManual,
		func(context.Context, int, []int16) (dictationFinal, error) {
			t.Error("cancelled manual request started a recognizer")
			return dictationFinal{}, nil
		})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request err=%v", err)
	}
	close(release)
	select {
	case got := <-finished:
		if got.err != nil || got.final.text != "兜底文字" || got.final.source != dictationhistory.TranscriptSourceFallback {
			t.Fatalf("fallback=%+v err=%v", got.final, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("fallback recognizer hung")
	}
	manual, err := transcribeRecordedDictation(context.Background(), gate, audio, dictationhistory.TranscriptSourceManual,
		func(_ context.Context, rate int, samples []int16) (dictationFinal, error) {
			if rate != audio.sampleRate || !slices.Equal(samples, audio.samples) {
				t.Errorf("recognizer received unexpected PCM: %d %v", rate, samples)
			}
			return dictationFinal{text: "主动重转写", recognizer: appleFallbackRecognizerName, pluginID: appleSpeechToolID}, nil
		})
	if err != nil || manual.text != "主动重转写" || manual.source != dictationhistory.TranscriptSourceManual ||
		manual.recognizer != appleFallbackRecognizerName {
		t.Fatalf("manual=%+v err=%v", manual, err)
	}
}

func TestInterruptedDictationLostClipboardNoWrite(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	s := &shell{coordinator: newDeviceCoordinator()}
	p := &historyPress{token: token, clipboardGuard: &textoutput.ClipboardGuard{}}
	s.clipboardPress = p
	p.released.Store(true)
	s.preferencesState.value.CopyDictationToClipboard = true
	copies := 0
	s.clipboardWrite = func(string) error { copies++; return nil }
	clip := &audiosession.ReceiverPCM{Token: token, Status: audiosession.PCMHistoryComplete, SampleRate: 16000, Samples: []int16{1, 2}}
	origin := &interruptedTargetProbe{}
	posted := make(chan func(), 1)
	s.recoverInterruptedDictationForTool(t.Context(), "", p, clip, origin, func() bool { return true }, func(context.Context, int, []int16) (dictationFinal, error) {
		return dictationFinal{text: "manual", recognizer: "test", pluginID: "test"}, nil
	}, func(fn func()) { posted <- fn })
	runHostTask(t, posted)
	if origin.targetReads != 0 || copies != 0 || s.interruptedDictation.text != "manual" {
		t.Fatalf("reads=%d copies=%d result=%q", origin.targetReads, copies, s.interruptedDictation.text)
	}
}
