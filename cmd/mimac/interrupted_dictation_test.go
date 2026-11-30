package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

type watchTestOrigin struct {
	recoverySelectionObserver
	pid    int32
	closed int
}

func (e *watchTestOrigin) CapturedProcessID() int32 { return e.pid }
func (e *watchTestOrigin) Close() error             { e.closed++; return nil }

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
	if err := host.coordinator.step(bridge.RouteAvailable(false)); err != nil {
		t.Fatal(err)
	}
	if origin.closed != 1 || stops != 1 || host.audioSession.interruptedFocus.origin != nil {
		t.Fatal("cancelling without a final result retained the focus observer")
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
