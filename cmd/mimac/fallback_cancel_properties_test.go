package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/audiosession"
)

type fallbackCancelOrigin struct {
	recoverySelectionObserver
	closeOnce sync.Once
	closed    chan struct{}
	closes    atomic.Int32
}

func newFallbackCancelOrigin() *fallbackCancelOrigin {
	return &fallbackCancelOrigin{closed: make(chan struct{})}
}

func (o *fallbackCancelOrigin) Close() error {
	o.closes.Add(1)
	o.closeOnce.Do(func() { close(o.closed) })
	return nil
}

// A cancelled/expired parent must isolate a late fallback at every boundary:
// before admission, while a recognizer ignores cancellation, and after posting.
func TestInterruptedFallbackCancellationIsolatesLateResults(t *testing.T) {
	points := []struct {
		name      string
		preCancel bool
		preExpire bool
		inFlight  bool
		afterPost bool
	}{
		{name: "cancel before admission", preCancel: true},
		{name: "expired before admission", preExpire: true},
		{name: "cancel during recognition", inFlight: true},
		{name: "cancel after post", afterPost: true},
	}
	for _, point := range points {
		for _, failed := range []bool{false, true} {
			for _, saveHistory := range []bool{false, true} {
				name := fmt.Sprintf("%s/error=%t/history=%t", point.name, failed, saveHistory)
				t.Run(name, func(t *testing.T) {
					parent, cancel := context.WithCancel(context.Background())
					defer cancel()
					if point.preCancel {
						cancel()
					}
					if point.preExpire {
						cancel()
						parent, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
						defer cancel()
					}

					token := xiaomiRouteSessionToken(t, 1)
					recording := &audiosession.ReceiverPCM{Token: token, Status: audiosession.PCMHistoryComplete,
						SampleRate: applespeech.RequiredSampleRate, Samples: []int16{1, -2, 3}}
					s := &shell{}
					var history *historyPress
					if saveHistory {
						s.preferencesState.value.KeepDictationText = true
						history = &historyPress{token: token, id: "same-press", text: true}
					}
					origin := newFallbackCancelOrigin()
					posted := make(chan func(), 1)
					var postCount, recognitionCount atomic.Int32
					entered, release := make(chan struct{}), make(chan struct{})
					var resultErr error
					if failed {
						resultErr = errors.New("late recognizer failure")
					}
					transcribe := func(context.Context, int, []int16) (dictationFinal, error) {
						recognitionCount.Add(1)
						if point.inFlight {
							close(entered)
							<-release // Deliberately ignore cancellation and return late.
						}
						return dictationFinal{text: "late fallback"}, resultErr
					}
					s.recoverInterruptedDictationForTool(parent, "voice-doubao", history, recording, origin,
						func() bool { return true }, transcribe, func(f func()) {
							postCount.Add(1)
							posted <- f
						})

					if point.inFlight {
						select {
						case <-entered:
						case <-time.After(time.Second):
							t.Fatal("recognizer did not start")
						}
						cancel()
						close(release)
					} else if point.afterPost {
						var callback func()
						select {
						case callback = <-posted:
						case <-time.After(time.Second):
							t.Fatal("recognizer did not post its result")
						}
						cancel()
						callback()
					}

					select {
					case <-origin.closed:
					case <-time.After(time.Second):
						t.Fatal("cancelled recovery did not close its origin")
					}
					wantRecognitions, wantPosts := int32(1), int32(0)
					if point.preCancel || point.preExpire {
						wantRecognitions = 0
					}
					if point.afterPost {
						wantPosts = 1
					}
					if recognitionCount.Load() != wantRecognitions || postCount.Load() != wantPosts || origin.closes.Load() != 1 {
						t.Fatalf("recognitions/posts/closes = %d/%d/%d, want %d/%d/1",
							recognitionCount.Load(), postCount.Load(), origin.closes.Load(), wantRecognitions, wantPosts)
					}
					if s.interruptedDictation == nil || s.interruptedDictation.text != "" || s.interruptedDictation.inserted ||
						s.lateDictationResults != nil || s.historyError != "" || (history != nil && history.pendingFinal.text != "") {
						t.Fatalf("late result escaped cancellation: job=%+v late=%v history=%+v error=%q",
							s.interruptedDictation, s.lateDictationResults, history, s.historyError)
					}
					select {
					case <-posted:
						t.Fatal("cancelled result queued an unexpected callback")
					default:
					}
				})
			}
		}
	}
}
