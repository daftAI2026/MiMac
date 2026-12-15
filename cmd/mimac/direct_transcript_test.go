// [INPUT] Fake focus captures, transcript targets and delivery results.
// [OUTPUT] Final-focus binding, cleanup and capture error regressions.
// [POS] Host direct-transcript tests.
package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	hexapi "mimac.local/mimac/internal/adapters/hex"
	"mimac.local/mimac/internal/adapters/textoutput"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

func TestDirectDictationDeliversOnceAtCurrentFocus(t *testing.T) {
	origin, dest := &transcriptTargetTestStub{}, &transcriptTargetTestStub{}
	d := &directTranscript{preparation: origin, capture: func() (transcriptTarget, error) {
		if origin.closeCalls.Load() != 1 {
			t.Fatal("renderer preparation overlapped the final target capture")
		}
		return dest, nil
	}}
	if err := d.Insert(""); err != nil {
		t.Fatal(err)
	}
	bindFinalTranscriptTarget(d, "complete")
	if err := d.Insert("complete"); err != nil {
		t.Fatal(err)
	}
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

	if err := handoff.BeforeStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := handoff.Bind(firstToken); err != nil {
		t.Fatal(err)
	}
	// The next press occupies the pending slot; the earlier token must stay
	// available for its own final and history.
	if err := handoff.BeforeStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := handoff.Bind(secondToken); err != nil {
		t.Fatal(err)
	}
	if err := handoff.Deliver(firstToken, "上一句定稿"); err != nil {
		t.Fatal(err)
	}
	if err := handoff.Deliver(secondToken, "下一句定稿"); err != nil {
		t.Fatal(err)
	}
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
	if err := handoff.BeforeStart(context.Background()); err != nil {
		t.Fatal(err)
	}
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
	if err := handoff.BeforeStart(context.Background()); err != nil {
		t.Fatal(err)
	}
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
			if err := handoff.BeforeStart(context.Background()); err != nil {
				t.Fatal(err)
			}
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
			press, outcome, err := host.finishAudioPress(owner, state, token, completion)
			if err != nil || press != nil || outcome != dictationInserted {
				t.Fatalf("finishAudioPress = press=%p outcome=%v err=%v", press, outcome, err)
			}
			if got := finalField.inserted(); !equalStrings(got, []string{finalText}) {
				t.Fatalf("automatic final writes = %v", got)
			}
			focus = laterField
			_, _, err = host.finishAudioPress(owner, state, token, completion)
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
				if err := hex.setFinal("final"); err != nil {
					t.Fatal(err)
				}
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
