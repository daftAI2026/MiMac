package localasr

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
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

// A cold worker can become ready when the source has delivered a full
// pause but no more PCM. Readiness must not need an extra write.
func TestPauseReadyBetweenWrites(t *testing.T) {
	for _, mode := range []string{"still", "resume", "stop", "close", "drain", "long", "race"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				voice := slices.Repeat([]int16{220}, SampleRate/50)
				pause := append(slices.Clone(voice), make([]int16, SampleRate/2)...)
				want := len(pause)
				var got int
				s := newContinuousSink(ctx, func(_ context.Context, p []byte) (string, error) { got += len(p) / 2; return "ok", nil })
				defer s.Close()
				life, stop := context.WithCancel(ctx)
				defer stop()
				ready := make(chan struct{})
				first := make(chan int, 2)
				s.pause = &pausePreview{ctx: life, cancel: stop, ready: ready, decode: func(_ context.Context, b []byte) { first <- len(b) / 2 }}
				write := func(p []int16) {
					if err := s.TryWrite(p); err != nil {
						t.Fatal(err)
					}
				}
				write(pause)
				synctest.Wait()
				if len(first) != 0 {
					t.Fatal("preview before ready")
				}
				switch mode {
				case "resume":
					write(voice)
					want += len(voice)
				case "stop":
					stop()
				case "close":
					s.Close()
				case "drain":
					if err := s.Drain(ctx); err != nil {
						t.Fatal(err)
					}
				case "long":
					write(make([]int16, earlyPieceStartSamples-len(pause)))
					want = earlyPieceStartSamples
				}
				close(ready)
				if mode == "race" {
					write(make([]int16, SampleRate/50))
					want += SampleRate / 50
				}
				synctest.Wait()
				if mode == "still" || mode == "race" {
					select {
					case n := <-first:
						if n != len(pause) && n != want {
							t.Fatalf("wrong prefix %d", n)
						}
					default:
						t.Fatal("ready during qualified pause but preview did not run")
					}
					write(make([]int16, SampleRate/50))
					want += SampleRate / 50
				}
				synctest.Wait()
				select {
				case n := <-first:
					t.Fatalf("stale or repeated preview of %d samples", n)
				default:
				}
				if mode != "close" && mode != "drain" {
					if err := s.Drain(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if mode != "close" && got != want {
					t.Fatalf("final samples=%d want %d", got, want)
				}
			})
		})
	}
}

// A pause can qualify shortly before the first cut. Both readiness paths
// must give that cut priority without truncating a release just short of it.
func TestPauseHandoffToFirstPiece(t *testing.T) {
	const boundary = earlyPieceStartSamples - int(maxPreviewGrace*SampleRate/time.Second)
	for _, tc := range []struct {
		name    string
		samples int
		want    int
	}{
		{"before", boundary - 1, 1},
		{"at", boundary, 0},
		{"near", 19780 * SampleRate / 1000, 0},
		{"release", 19980 * SampleRate / 1000, 0},
	} {
		for _, cold := range []bool{false, true} {
			name := tc.name + "/warm"
			if cold {
				name = tc.name + "/cold"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var received []byte
					s := newContinuousSink(ctx, func(_ context.Context, b []byte) (string, error) { received = append(received, b...); return "ok", nil })
					defer s.Close()
					if err := s.enableEarlyPieces(func(string, int64, int64) { t.Error("unexpected piece") }); err != nil {
						t.Fatal(err)
					}
					ready := make(chan struct{})
					life, stop := context.WithCancel(ctx)
					defer stop()
					var launched int
					s.pause = &pausePreview{ctx: life, cancel: stop, ready: ready, decode: func(context.Context, []byte) { launched++ }}
					if !cold {
						close(ready)
					}
					pcm := make([]int16, tc.samples)
					active := tc.samples/pauseFrameSamples*pauseFrameSamples - SampleRate/2
					for i := range pcm[:active] {
						pcm[i] = 100
					}
					if err := s.TryWrite(pcm); err != nil {
						t.Fatal(err)
					}
					if cold {
						synctest.Wait()
						close(ready)
					}
					synctest.Wait()
					if launched != tc.want {
						t.Errorf("preview launches=%d, want %d at %d samples", launched, tc.want, tc.samples)
					}
					if err := s.Drain(ctx); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(received, testPCMBytes(pcm)) || s.coveredSamples != int64(tc.samples) {
						t.Fatal("release changed audio")
					}
				})
			})
		}
	}
}
