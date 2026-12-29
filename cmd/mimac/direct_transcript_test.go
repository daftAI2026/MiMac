// [INPUT] Fake focus captures, transcript targets and delivery results.
// [OUTPUT] Drain trace ordering, final-focus binding, cleanup and capture error regressions.
// [POS] Host direct-transcript tests.
package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/testutil"
)

func TestDirectDictationDeliversOnceAtCurrentFocus(t *testing.T) {
	origin, dest := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
	d := &directTranscript{preparation: origin, capture: func() (transcriptTarget, error) {
		if origin.closeCalls.Load() != 1 {
			t.Fatal("renderer preparation overlapped the final target capture")
		}
		return dest, nil
	}}
	testutil.NoError(t, d.Insert(""))
	bindFinalTranscriptTarget(d, "complete")
	testutil.NoError(t, d.Insert("complete"))
	if err := d.Insert("complete"); !errors.Is(err, textoutput.ErrAlreadySubmitted) {
		t.Fatal("final written twice")
	}
	if len(origin.inserted()) != 0 || !equalStrings(dest.inserted(), []string{"complete"}) {
		t.Fatal("wrong final destination")
	}
	if err := d.Close(); err != nil || origin.closeCalls.Load() != 1 || dest.closeCalls.Load() != 1 {
		t.Fatal("capture ownership leaked")
	}
	captureErr := fmt.Errorf("capture denied: %w", textoutput.ErrNoFocusedElement)
	captureCalls := 0
	missing := &directTranscript{capture: func() (transcriptTarget, error) {
		captureCalls++
		return nil, captureErr
	}}
	bindFinalTranscriptTarget(missing, "keep")
	if err := missing.Insert("keep"); !errors.Is(err, textoutput.ErrNoFocusedElement) {
		t.Fatalf("capture error was lost: %v", err)
	}
	if err := missing.Insert("keep"); !errors.Is(err, textoutput.ErrAlreadySubmitted) || captureCalls != 1 {
		t.Fatalf("blocked final retried: error=%v captures=%d", err, captureCalls)
	}
}

func TestDirectTargetTimingSeparatesCaptureAndDeliveryQueue(t *testing.T) {
	destination := &transcriptTargetTestStub{}
	direct := &directTranscript{checksProtection: true, capture: func() (transcriptTarget, error) {
		time.Sleep(3 * time.Millisecond)
		return destination, nil
	}}
	token := xiaomiRouteSessionToken(t, 405)
	handoff := newTranscriptTargetHandoff("timing", func() (transcriptTarget, error) { return direct, nil })
	testutil.NoError(t, handoff.BeforeStart(context.Background()))
	if _, err := handoff.Bind(token); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := handoff.CloseAndRetire(token); err != nil {
			t.Errorf("close target: %v", err)
		}
	}()
	if !bindFinalTranscriptTarget(direct, "final") {
		t.Fatal("final target capture failed")
	}
	time.Sleep(3 * time.Millisecond)
	var timing directTargetTiming
	_, err := handoff.deliverFinal(token, "final", directFinalOptions{timing: &timing})
	if err != nil {
		t.Fatal(err)
	}
	if !timing.Measured || timing.CaptureUS < 1_000 || timing.CaptureToDeliveryStartUS < 1_000 {
		t.Fatalf("capture and queue timing were not separated: %+v", timing)
	}
	if !equalStrings(destination.inserted(), []string{"final"}) {
		t.Fatalf("wrong destination writes: %v", destination.inserted())
	}
	failed := &directTranscript{capture: func() (transcriptTarget, error) {
		time.Sleep(2 * time.Millisecond)
		return nil, textoutput.ErrNoFocusedElement
	}}
	bindFinalTranscriptTarget(failed, "blocked")
	time.Sleep(2 * time.Millisecond)
	var failedTiming directTargetTiming
	if _, err := failed.insertFinal("blocked", directFinalOptions{timing: &failedTiming, startedAt: time.Now()}); !errors.Is(err, textoutput.ErrNoFocusedElement) {
		t.Fatalf("capture failure changed: %v", err)
	}
	if !failedTiming.Measured || failedTiming.CaptureUS < 1_000 || failedTiming.CaptureToDeliveryStartUS < 1_000 {
		t.Fatalf("failed capture timing was lost: %+v", failedTiming)
	}
}

func TestTranscriptTargetHandoffPreservesBoundTokenAcrossNextPress(t *testing.T) {
	first, second := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
	captures := []*transcriptTargetTestStub{first, second}
	nextCapture := 0
	handoff := newTranscriptTargetHandoff("fixture", func() (transcriptTarget, error) {
		target := captures[nextCapture]
		nextCapture++
		return target, nil
	})
	firstToken, secondToken := xiaomiRouteSessionToken(t, 401), xiaomiRouteSessionToken(t, 402)

	testutil.NoError(t, handoff.BeforeStart(context.Background()))
	if _, err := handoff.Bind(firstToken); err != nil {
		t.Fatal(err)
	}
	// The next press occupies the pending slot; the earlier token must stay
	// available for its own final and history.
	testutil.NoError(t, handoff.BeforeStart(context.Background()))
	if _, err := handoff.Bind(secondToken); err != nil {
		t.Fatal(err)
	}
	testutil.NoError(t, handoff.Deliver(firstToken, "上一句定稿"))
	testutil.NoError(t, handoff.Deliver(secondToken, "下一句定稿"))
	if !equalStrings(first.inserted(), []string{"上一句定稿"}) || !equalStrings(second.inserted(), []string{"下一句定稿"}) {
		t.Fatalf("token handoff crossed sessions: first=%v second=%v", first.inserted(), second.inserted())
	}
	handoff.Retire(firstToken)
	if err := handoff.Deliver(firstToken, "迟到结果"); err == nil {
		t.Fatal("retired token delivered after the next press")
	}
	if !transcriptHandoffHasToken(handoff, secondToken) {
		t.Fatal("retiring the earlier token also retired the current press")
	}
	if handled, err := handoff.CloseTarget(secondToken); !handled || err != nil {
		t.Fatalf("target close handled=%t err=%v", handled, err)
	}
	if second.closeCalls.Load() != 1 {
		t.Fatalf("second target close calls = %d, want one", second.closeCalls.Load())
	}
	if err := handoff.Deliver(secondToken, "目标已释放"); err == nil {
		t.Fatal("released target still accepted a late result")
	}
	if !equalStrings(second.inserted(), []string{"下一句定稿"}) {
		t.Fatalf("late result wrote after target release: %v", second.inserted())
	}
}

func transcriptHandoffHasToken(handoff *transcriptTargetHandoff, token bridge.SessionToken) bool {
	handoff.mu.Lock()
	defer handoff.mu.Unlock()
	return handoff.sessions[token] != nil
}

func transcriptHandoffHasPending(handoff *transcriptTargetHandoff) bool {
	handoff.mu.Lock()
	defer handoff.mu.Unlock()
	return handoff.pending != nil
}

func TestTranscriptTargetHandoffSerializesTargetCloseAndDelivery(t *testing.T) {
	target := &transcriptTargetTestStub{}
	token := xiaomiRouteSessionToken(t, 403)
	handoff := newTranscriptTargetHandoff("fixture", func() (transcriptTarget, error) { return target, nil })
	testutil.NoError(t, handoff.BeforeStart(context.Background()))
	if _, err := handoff.Bind(token); err != nil {
		t.Fatal(err)
	}
	if handled, err := handoff.CloseTarget(token); !handled || err != nil {
		t.Fatalf("target close handled=%t err=%v", handled, err)
	}
	if target.closeCalls.Load() != 1 {
		t.Fatalf("target close calls = %d, want one", target.closeCalls.Load())
	}
	if err := handoff.Deliver(token, "迟到定稿"); err == nil {
		t.Fatal("delivery succeeded after the target was closed")
	}
	if len(target.inserted()) != 0 {
		t.Fatalf("closed target received text: %v", target.inserted())
	}
}

func TestTranscriptTargetHandoffBlocksDeliveryAndRetriesFailedClose(t *testing.T) {
	closeErr := errors.New("target close failed")
	target := &retryCloseTranscriptTarget{transcriptTargetTestStub: &transcriptTargetTestStub{}, closeErrors: []error{closeErr, nil}}
	token := xiaomiRouteSessionToken(t, 404)
	handoff := newTranscriptTargetHandoff("fixture", func() (transcriptTarget, error) { return target, nil })
	testutil.NoError(t, handoff.BeforeStart(context.Background()))
	if _, err := handoff.Bind(token); err != nil {
		t.Fatal(err)
	}
	if handled, err := handoff.CloseTarget(token); !handled || !errors.Is(err, closeErr) {
		t.Fatalf("first target close handled=%t err=%v, want %v", handled, err, closeErr)
	}
	if err := handoff.Deliver(token, "清理开始后的迟到定稿"); err == nil {
		t.Fatal("delivery succeeded after cleanup began")
	}
	if len(target.inserted()) != 0 {
		t.Fatalf("late delivery wrote during cleanup: %v", target.inserted())
	}
	if handled, err := handoff.CloseTarget(token); !handled || err != nil {
		t.Fatalf("retry target close handled=%t err=%v", handled, err)
	}
	if target.closeAttempts != 2 {
		t.Fatalf("target close attempts = %d, want retry", target.closeAttempts)
	}
}

func TestFinishAudioPressDeliversDirectFinalWithOptionalConsumersOff(t *testing.T) {
	cases := []struct {
		name         string
		captions     bool
		presentation voicePresentationMode
	}{
		{name: "all optional observers off", presentation: voicePresentationFollowTool},
		{name: "dot captions enabled", captions: true, presentation: voicePresentationDotBar},
	}
	for i, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			token := xiaomiRouteSessionToken(t, uint64(420+i))
			preparation, startField, finalField, laterField := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}, &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
			focus := startField
			captures := 0
			direct := &directTranscript{
				preparation: preparation,
				capture: func() (transcriptTarget, error) {
					captures++
					return &checkedFinalField{transcriptTargetTestStub: finalField, isFocused: func() bool { return focus == finalField }}, nil
				},
			}
			handoff := newTranscriptTargetHandoff("fixture", func() (transcriptTarget, error) { return direct, nil })
			t.Cleanup(func() {
				handoff.Retire(token)
				_ = handoff.ClosePending()
				_ = direct.Close()
			})
			testutil.NoError(t, handoff.BeforeStart(context.Background()))
			if _, err := handoff.Bind(token); err != nil {
				t.Fatal(err)
			}

			partials := voiceInterimFeed{}
			partials.SetEnabled(test.captions)
			partials.Begin(token)
			published := partials.Publish(token, "已确认", "正在说")
			if published != test.captions {
				t.Fatalf("partial enabled=%t, Publish returned %t", test.captions, published)
			}
			if test.captions {
				if draft := partials.Snapshot(token); draft.Stable != "已确认" || draft.Tentative != "正在说" {
					t.Fatalf("partial token projection = %+v", draft)
				}
			}

			const finalText = "同一 token 的模型定稿"
			focus = finalField
			bindFinalTranscriptTarget(direct, finalText)
			if captures != 1 {
				t.Fatalf("final target captures=%d, want one at model final", captures)
			}
			focus = finalField
			state := bridge.Snapshot{HasSession: true, Session: bridge.SessionSnapshot{
				Token: token, Phase: bridge.PhaseDraining, Binding: bridge.NewAudioBinding(),
			}}
			owner := &audioSessionHost{deliver: func(token bridge.SessionToken, text string) (bool, error) {
				return false, handoff.Deliver(token, text)
			}}
			host := &shell{preferencesState: preferencesState{value: hostPreferences{
				VoicePresentation: test.presentation, ShowLiveText: test.captions,
				KeepDictationText: false, KeepDictationAudio: false, CopyDictationToClipboard: false,
			}}}
			completion := audiosession.Completion{
				Event:      bridge.SourceDrained(token),
				Transcript: &audiosession.Transcript{Token: token, Text: finalText},
			}
			flushes := 0
			flush := func() {
				flushes++
				if !equalStrings(finalField.inserted(), []string{finalText}) {
					t.Error("drain log I/O inside the frozen target window")
				}
			}
			press, outcome, err := host.finishAudioPressWithDrain(owner, state, token, completion, flush)
			if flushes != 1 {
				t.Fatal("missing or repeated drain record")
			}
			if err != nil || press != nil || outcome != dictationInserted {
				t.Fatalf("finishAudioPress = press=%p outcome=%v err=%v", press, outcome, err)
			}
			if got := finalField.inserted(); !equalStrings(got, []string{finalText}) {
				t.Fatalf("automatic final writes = %v", got)
			}
			focus = laterField
			_, _, err = host.finishAudioPressWithDrain(owner, state, token, completion, flush)
			if flushes != 2 {
				t.Fatal("duplicate completion lost its own trace")
			}
			if !errors.Is(err, textoutput.ErrAlreadySubmitted) {
				t.Fatalf("duplicate final error = %v, want one-shot rejection", err)
			}
			if got := laterField.inserted(); len(got) != 0 {
				t.Fatalf("late duplicate reached the later field: %v", got)
			}
		})
	}
}

func TestDirectRecognitionBindsAtFinalBeforeQueuedDelivery(t *testing.T) {
	for _, route := range []string{"Apple", "OpenAI compatible", "Hex final event", "Hex finish response"} {
		t.Run(route, func(t *testing.T) {
			atRelease, atFinal, afterFinal := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
			focus := atRelease
			var captured *transcriptTargetTestStub
			captures := 0
			draft := &directTranscript{capture: func() (transcriptTarget, error) {
				captures++
				selected := focus
				captured = selected
				return &checkedFinalField{transcriptTargetTestStub: selected, isFocused: func() bool { return focus == selected }}, nil
			}}
			defer draft.Close()

			var result interface{ Transcript() (string, bool, error) }
			focus = atFinal
			if route == "Apple" || route == "OpenAI compatible" {
				result = &directRecognitionSink{target: draft, recognizer: &appleRecognizerTestStub{text: "final"}}
			} else {
				hex := &hexSessionSink{target: draft}
				if route == "Hex final event" {
					hex.receiveEvent(hexapi.Event{Type: "final", Text: "final"})
				} else if err := hex.setFinal("final"); err != nil {
					t.Fatal(err)
				}
				focus = afterFinal
				// Finish and the event stream can return the same result.
				testutil.NoError(t, hex.setFinal("final"))
				result = hex
			}
			text, present, err := result.Transcript()
			if err != nil || !present || text != "final" {
				t.Fatalf("result = %q, %v, %v", text, present, err)
			}
			if captures != 1 || captured != atFinal || len(atFinal.inserted()) != 0 {
				t.Errorf("at final: captures=%d, writes=%v", captures, atFinal.inserted())
			}
			// The main queue can be busy while the user moves on to another field.
			focus = afterFinal
			if err := draft.Insert(text); !errors.Is(err, textoutput.ErrNoInsertionTarget) {
				t.Errorf("focus changed after final, got %v", err)
			}
			if captures != 1 || len(atFinal.inserted()) != 0 || len(afterFinal.inserted()) != 0 || len(atRelease.inserted()) != 0 {
				t.Errorf("queued delivery changed destination: captures=%d release=%v final=%v later=%v", captures, atRelease.inserted(), atFinal.inserted(), afterFinal.inserted())
			}
		})
	}
}

type checkedFinalField struct {
	*transcriptTargetTestStub
	isFocused func() bool
}

type retryCloseTranscriptTarget struct {
	*transcriptTargetTestStub
	closeErrors   []error
	closeAttempts int
}

func (t *retryCloseTranscriptTarget) Close() error {
	t.closeAttempts++
	if len(t.closeErrors) == 0 {
		return nil
	}
	err := t.closeErrors[0]
	t.closeErrors = t.closeErrors[1:]
	return err
}

func (f *checkedFinalField) Insert(text string) error {
	if !f.isFocused() {
		return textoutput.ErrNoInsertionTarget
	}
	return f.transcriptTargetTestStub.Insert(text)
}

func TestDirectTargetCloseRetryAcrossBindingStages(t *testing.T) {
	failure := errors.New("close failed")
	for _, stage := range []string{"preparation", "partial capture", "destination"} {
		for failures := 1; failures <= 4; failures++ {
			target := &retryCloseTranscriptTarget{transcriptTargetTestStub: &transcriptTargetTestStub{}}
			for range failures {
				target.closeErrors = append(target.closeErrors, failure)
			}
			d := &directTranscript{capture: func() (transcriptTarget, error) {
				switch stage {
				case "preparation":
					t.Fatal("captured before preparation was released")
				case "partial capture":
					return target, textoutput.ErrNoInsertionTarget
				}
				return target, nil
			}}
			if stage == "preparation" {
				d.preparation = target
			}
			bindFinalTranscriptTarget(d, "final")
			if stage != "destination" {
				if err := d.Insert("late"); !errors.Is(err, failure) {
					t.Errorf("%s dropped cleanup failure: %v", stage, err)
				}
			}
			for range failures + 2 {
				remaining := target.closeAttempts < failures
				if err := d.Close(); errors.Is(err, failure) != remaining {
					t.Errorf("%s remaining=%v err=%v", stage, remaining, err)
					break
				}
			}
			if target.closeAttempts != failures+1 || len(target.inserted()) != 0 || !errors.Is(d.Insert("late"), textoutput.ErrAlreadySubmitted) {
				t.Errorf("%s failures=%d attempts=%d", stage, failures, target.closeAttempts)
			}
		}
	}
}

func TestDrainTraceWithoutSettlement(t *testing.T) {
	token := xiaomiRouteSessionToken(t, 1)
	host := &shell{}
	flushed := 0
	host.finishAudioPressWithDrain(&audioSessionHost{}, bridge.Snapshot{}, token, audiosession.Completion{Event: bridge.SourceDrained(token)}, func() { flushed++ })
	if flushed != 1 {
		t.Fatal("stale completion did not flush once")
	}
}
