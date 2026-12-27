package localasr

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestPauseClock(t *testing.T) {
	var p pausePreview
	if p.observe(make([]int16, SampleRate)) {
		t.Fatal("silence alone")
	}
	voice := slices.Repeat([]int16{-32768}, SampleRate/50)
	if p.observe(voice) || p.observe(make([]int16, SampleRate/2-1)) {
		t.Fatal("premature pause")
	}
	if !p.observe([]int16{0}) || p.observe(make([]int16, SampleRate)) {
		t.Fatal("missing or repeated pause")
	}
	if !p.observe(append(voice, make([]int16, SampleRate/2)...)) {
		t.Fatal("second utterance")
	}
	if p.observe(append(append(voice, make([]int16, SampleRate/2)...), voice...)) {
		t.Fatal("backlog already resumed")
	}
}

func TestPauseAcceptedBoundaries(t *testing.T) {
	for _, name := range []string{"drain", "close", "long", "backlog"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var got int
			s := newContinuousSink(ctx, func(ctx context.Context, b []byte) (string, error) { got += len(b) / 2; return "ok", nil })
			defer s.Close()
			life, stop := context.WithCancel(ctx)
			defer stop()
			first := make(chan int, 1)
			ended := make(chan struct{})
			s.pause = &pausePreview{ctx: life, cancel: stop, decode: func(ctx context.Context, b []byte) {
				first <- len(b) / 2
				<-ctx.Done()
				close(ended)
			}}
			pause := append(slices.Repeat([]int16{123}, SampleRate/50), make([]int16, SampleRate/2)...)
			if err := s.TryWrite(pause); err != nil {
				t.Fatal(err)
			}
			select {
			case n := <-first:
				if n != len(pause) {
					t.Fatalf("coverage %d", n)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := s.TryWrite(pause); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "close":
				s.Close()
			case "drain":
				if err := s.Drain(ctx); err != nil || got != 2*len(pause) {
					t.Fatalf("final samples=%d err=%v", got, err)
				}
			case "long":
				if err := s.TryWrite(make([]int16, 20*SampleRate-2*len(pause))); err != nil {
					t.Fatal(err)
				}
			case "backlog":
				if err := s.TryWrite(make([]int16, maxOutstandingBytes/2)); err != errRecognitionBacklog {
					t.Fatal(err)
				}
			}
			select {
			case <-ended:
			case <-ctx.Done():
				t.Fatal("preview not canceled")
			}
			if len(first) != 0 {
				t.Fatal("a busy preview was queued")
			}
		})
	}
}
func TestPauseWarmLease(t *testing.T) {
	r, path, _ := previewFixture(t, "late")
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rec, err := r.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	if err = rec.EnableEarlyPieces(func(string, int64, int64) {}); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	if err = rec.EnablePausePreview(ctx, func(_ context.Context, text string) { got <- text }); err != nil {
		t.Fatal(err)
	}
	pcm := append(slices.Repeat([]int16{'F'}, SampleRate/50), make([]int16, SampleRate/2)...)
	if err = rec.TryWrite(pcm); err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-got:
		if text != "F" {
			t.Fatal(text)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = rec.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if text, err := rec.FinalText(); text != "F" || err != nil || r.sequence != 2 || rec.WorkerMetadata().Audio.ReceivedSamples != len(pcm) {
		t.Fatal("preview contaminated final", text, err)
	}
}

func TestPauseExpiryUsesAcceptedClockBeforeFirstPiece(t *testing.T) {
	for _, n := range []int{earlyPieceStartSamples - 1, earlyPieceStartSamples, earlyPieceStartSamples + 1} {
		s := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "完整定稿", nil })
		rec := &Recognizer{Sink: s}
		if err := s.enableEarlyPieces(func(string, int64, int64) { t.Error("unexpected early cut") }); err != nil {
			t.Fatal(err)
		}
		if err := s.TryWrite(slices.Repeat([]int16{250}, n)); err != nil {
			t.Fatal(err)
		}
		if err := s.Drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		if rec.PausePreviewExpired() != (n >= earlyPieceStartSamples) {
			t.Errorf("wrong preview eligibility after %d samples", n)
		}
		s.Close()
	}
}

func TestPauseReadinessDuringSameSilence(t *testing.T) {
	voice := slices.Repeat([]int16{99}, SampleRate/50)
	quiet := make([]int16, SampleRate/2)
	for _, resume := range []bool{false, true} {
		ready := make(chan struct{})
		p := pausePreview{ready: ready}
		if p.observe(voice) || p.observe(quiet) || p.observe(quiet) {
			t.Fatal("cold launch")
		}
		if resume && p.observe(voice) {
			t.Fatal("resumed while loading")
		}
		close(ready)
		if p.observe(nil) {
			t.Fatal("triggered without new PCM")
		}
		if p.observe(quiet[:SampleRate/50]) == resume {
			t.Fatalf("wrong admission after resume=%t", resume)
		}
		if p.observe(quiet) != resume || p.observe(quiet) {
			t.Fatal("stale or duplicate admission")
		}
	}
}
