package audiosession

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/bridge"
)

type transcriptSinkStub struct {
	Sink
	started             atomic.Bool
	resultCalls         atomic.Int32
	startErr, resultErr error
}

func (s *transcriptSinkStub) StartSession(context.Context) error {
	s.started.Store(true)
	return s.startErr
}

func (s *transcriptSinkStub) Transcript() (string, bool, error) {
	s.resultCalls.Add(1)
	return "合成测试", true, s.resultErr
}

func TestTranscriptOnlyAccompaniesSuccessfulDrain(t *testing.T) {
	for _, resultErr := range []error{nil, errors.New("recognizer final failed")} {
		t.Run("result", func(t *testing.T) {
			source := newSourceStub()
			sink := &transcriptSinkStub{Sink: newSinkStub(), resultErr: resultErr}
			r := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
				return Resources{Source: source, Sink: sink, SampleRate: 16000}, nil
			})
			core, device := newCoreForSessionTest(t, "transcript")
			press, token, prepare := beginVoiceSession(t, core, device, 1)
			if err := r.Submit(prepare); err != nil {
				t.Fatal(err)
			}
			ready := waitCompletion(t, r)
			if !sink.started.Load() || ready.Transcript != nil {
				t.Fatal("result before prepared session")
			}
			applySourceEffects(t, r, applyCompletion(t, core, ready))
			ended, _ := core.Step(bridge.VoiceEnded(press))
			applySourceEffects(t, r, ended)
			finished := waitCompletion(t, r)
			if resultErr == nil {
				if finished.Transcript == nil || finished.Transcript.Token != token || finished.Transcript.Text != "合成测试" {
					t.Fatalf("missing scoped transcript: %#v", finished)
				}
			} else if !errors.Is(finished.Err, resultErr) || finished.Transcript != nil {
				t.Fatalf("failed final delivered: %#v", finished)
			}
			effects, err := core.Step(finished.Event)
			if err != nil {
				t.Fatal(err)
			}
			applySourceEffects(t, r, effects)
		})
	}
}

func TestSinkPreparationFailureDoesNotDeliverPCMOrTranscript(t *testing.T) {
	want := errors.New("model missing")
	source := newSourceStub()
	baseSink := newSinkStub()
	sink := &transcriptSinkStub{Sink: baseSink, startErr: want}
	observer := &countingPCMObserver{}
	r := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
		return Resources{Source: source, Sink: sink, Observer: observer, SampleRate: 16000}, nil
	})
	core, device := newCoreForSessionTest(t, "prepare-failure")
	_, _, prepare := beginVoiceSession(t, core, device, 1)
	if err := r.Submit(prepare); err != nil {
		t.Fatal(err)
	}
	completion := waitCompletion(t, r)
	if !errors.Is(completion.Err, want) || completion.Transcript != nil || sink.resultCalls.Load() != 0 {
		t.Fatalf("bad preparation result: %#v", completion)
	}
	effects, err := core.Step(completion.Event)
	if err != nil {
		t.Fatal(err)
	}
	applySourceEffects(t, r, effects)
	if baseSink.writeCalls.Load() != 0 || observer.observations.Load() != 0 {
		t.Fatalf("failed SessionSink startup delivered PCM: writes=%d observes=%d", baseSink.writeCalls.Load(), observer.observations.Load())
	}
}

func TestOptInRetainsStoppedSourceEvenWhenFinalTextFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retain    bool
		resultErr error
	}{
		{"disabled", false, nil}, {"direct", true, nil}, {"failed_transcription", true, errors.New("synthetic recognizer failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := newSourceStub()
			source.stopTail = []int16{4, 8, 15}
			sink := &transcriptSinkStub{Sink: newSinkStub(), resultErr: tc.resultErr}
			r := newRuntimeForTest(t, func(context.Context, bridge.SessionToken) (Resources, error) {
				return Resources{Source: source, Sink: sink, SampleRate: 16000, RetainRecording: tc.retain}, nil
			})
			core, device := newCoreForSessionTest(t, "history-"+tc.name)
			press, token, prepare := beginVoiceSession(t, core, device, 1)
			if err := r.Submit(prepare); err != nil {
				t.Fatal(err)
			}
			applySourceEffects(t, r, applyCompletion(t, core, waitCompletion(t, r)))
			ended, _ := core.Step(bridge.VoiceEnded(press))
			applySourceEffects(t, r, ended)
			fin := waitCompletion(t, r)
			if tc.retain {
				rec := fin.Recording
				if rec == nil || rec.Status != PCMHistoryComplete || rec.Token != token || !slices.Equal(rec.Samples, source.stopTail) {
					t.Fatalf("recording = %+v", rec)
				}
			} else if fin.Recording != nil {
				t.Fatal("history was disabled")
			}
			if !errors.Is(fin.Err, tc.resultErr) || (fin.Transcript != nil) != (tc.resultErr == nil) {
				t.Fatal("retention changed transcript or error")
			}
			effects, err := core.Step(fin.Event)
			if err != nil {
				t.Fatal(err)
			}
			applySourceEffects(t, r, effects)
		})
	}
}
