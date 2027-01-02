package localasr

import (
	"bytes"
	"context"
	"testing"
)

func TestManagedEarlySegmentationUsesSelectedModelSchedule(t *testing.T) {
	quiet := [2]int{8*SampleRate + SampleRate/2, 9 * SampleRate}
	for _, model := range RecommendedModels() {
		t.Run(model.ID, func(t *testing.T) {
			// The same 8.5 s gap is in the current Whisper/Sherpa search
			// interval, but before the Qwen interval.
			var wantEarly bool
			switch model.Runtime {
			case "whisper.cpp", "sherpa-onnx":
				wantEarly = true
			case "speech.cpp":
				wantEarly = false
			default:
				t.Fatalf("missing scheduling case for %s", model.Runtime)
			}
			input := earlyTestPCM(20, quiet)
			input[len(input)-1] = 2468
			var decoded []byte
			requests := make(chan int, 3)
			sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
				decoded = append(decoded, pcm...)
				requests <- len(pcm) / 2
				return "片段", nil
			})
			defer sink.Close()
			rec := &Recognizer{Sink: sink, session: t.Context(), load: &workerLoad{model: model}}
			if err := rec.EnableEarlySegmentation(); err != nil {
				t.Fatal(err)
			}
			if err := rec.TryWrite(input[:len(input)-1]); err != nil {
				t.Fatal(err)
			}
			waitContinuousIdle(t, sink)
			if len(requests) != 0 {
				t.Fatal("piece started before 20 seconds")
			}
			if err := rec.TryWrite(input[len(input)-1:]); err != nil {
				t.Fatal(err)
			}
			waitContinuousIdle(t, sink)
			select {
			case samples := <-requests:
				if !wantEarly {
					t.Fatalf("Qwen split its pre-10s pause at %d samples", samples)
				}
				if samples < 8*SampleRate || samples >= 9*SampleRate {
					t.Fatalf("piece cut at %d samples, want the closed 8-9s pause", samples)
				}
			default:
				if wantEarly {
					t.Fatal("Whisper/Sherpa did not search from 8s")
				}
			}
			if err := rec.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, testPCMBytes(input)) {
				t.Fatalf("piece plus tail delivered %d samples, expected %d exact samples", len(decoded)/2, len(input))
			}
		})
	}
}

func TestUnknownManagedModelCannotEnableEarlySegmentation(t *testing.T) {
	sink := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "", nil })
	defer sink.Close()
	rec := &Recognizer{Sink: sink, session: t.Context(), load: &workerLoad{model: Recommendation{ID: "future-asr", Family: FamilyQwen, Runtime: "speech.cpp"}}}
	if err := rec.EnableEarlySegmentation(); err == nil {
		t.Fatal("unknown model inherited a Qwen segmentation schedule")
	}
}

func TestNonQwenCannotEnableEarlyPiecesOrUnknownQwenSpeculation(t *testing.T) {
	callback := func(string, int64, int64) {}
	model, ok := RecommendedModel("whisper-tiny")
	if !ok {
		t.Fatal("missing Whisper fixture")
	}
	whisperSink := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "", nil })
	defer whisperSink.Close()
	runtime := &Runtime{}
	whisper := &Recognizer{Sink: whisperSink, runtime: runtime, load: &workerLoad{model: model}}
	if err := whisper.EnableEarlyPieces(callback); err == nil {
		t.Fatal("Whisper published a Qwen-only early-piece callback")
	}
	if err := whisper.EnablePausePreview(t.Context(), func(context.Context, string) {}); err == nil {
		t.Fatal("Whisper enabled the Qwen pause preview")
	}
	managedWhisper := runtime.managedRecognizer(t.Context(), &workerLoad{model: model}, func() {}, &workerRequest{})
	defer managedWhisper.Close()
	managedWhisperSink := managedWhisper.Sink.(*continuousSink)
	if managedWhisperSink.prefetch != nil || managedWhisperSink.restart != nil {
		t.Fatal("Whisper got Qwen speculation or recovery")
	}

	request := &workerRequest{}
	unknown := runtime.managedRecognizer(t.Context(), &workerLoad{model: Recommendation{ID: "future-asr", Family: FamilyQwen, Runtime: "speech.cpp"}}, func() {}, request)
	defer unknown.Close()
	continuous, ok := unknown.Sink.(*continuousSink)
	if !ok {
		t.Fatal("managed recognizer did not use continuous sink")
	}
	if continuous.prefetch != nil || continuous.restart != nil {
		t.Fatalf("unknown model got Qwen speculation or recovery: prefetch=%t restart=%t", continuous.prefetch != nil, continuous.restart != nil)
	}
}

func TestDisabledEarlySegmentationLeavesOrdinarySchedule(t *testing.T) {
	requests := 0
	sink := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) {
		requests++
		return "piece", nil
	})
	defer sink.Close()
	if err := sink.TryWrite(earlyTestPCM(25, [2]int{8*SampleRate + SampleRate/2, 9 * SampleRate})); err != nil {
		t.Fatal(err)
	}
	waitContinuousIdle(t, sink)
	if requests != 0 {
		t.Fatalf("disabled early segmentation made %d requests", requests)
	}
}
