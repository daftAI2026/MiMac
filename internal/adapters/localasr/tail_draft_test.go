// [INPUT] A synthetic JSON worker, managed cuts and a stop during recording.
// [OUTPUT] Sample-exact segment and short tail with a speculative parent only.
// [POS] Recognition-only regression. No live model, device or network.
package localasr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestShortTailDraftWire(t *testing.T) {
	t.Setenv("MIMAC_TEST_TAIL_COUNTERS", "1")
	for _, tc := range []struct {
		name, capability, prompt string
		want                     bool
	}{
		{"supported", "1", "", true}, {"no support", "0", "", false}, {"unknown", "2", "", false}, {"terms", "1", "MiMac", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := strings.Replace(previewReady, `"protocol":3`, `"protocol":3,"prefix_windows":1,"tail_prefetch":1,"tail_draft":`+tc.capability, 1)
			rt, path := jsonRuntime(t, ready)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			rec, err := rt.OpenWithOptions(ctx, path, RequestOptions{Prompt: tc.prompt})
			if err != nil {
				t.Fatal(err)
			}
			defer rec.Close()
			if err := rec.EnableEarlySegmentation(); err != nil {
				t.Fatal(err)
			}
			data := earlyTestPCM(24, [2]int{16 * SampleRate, 17 * SampleRate}, [2]int{21 * SampleRate, 24 * SampleRate})
			sink := rec.Sink.(*continuousSink)
			for _, part := range [][]int16{data[:20*SampleRate], data[20*SampleRate : 22*SampleRate], data[22*SampleRate:]} {
				if err := rec.TryWrite(part); err != nil {
					t.Fatal(err)
				}
				waitTailConsumer(t, sink, ctx)
			}
			const cut = 16*SampleRate + SampleRate/2
			if sink.coveredSamples != cut || sink.acceptedSamples != int64(len(data)) {
				t.Fatalf("cursor %d of %d", sink.coveredSamples, sink.acceptedSamples)
			}
			if err := rec.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := rec.FinalText()
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range [][]int16{data[:cut], data[cut:]} {
				b, _ := binary.Append(nil, binary.LittleEndian, part)
				if strings.Count(got, fmt.Sprintf("%x", sha256.Sum256(b))) != 1 {
					t.Fatalf("changed samples: %s", got)
				}
			}
			if strings.Contains(got, `"window_parent":"2"`) != tc.want || strings.Contains(got, `"prefetch_draft"`) || strings.Contains(got, `"prefetch"`) || strings.Contains(got, `"draft"`) {
				t.Fatalf("unexpected tail handoff: %s", got)
			}
			want := ShortTailStats{}
			if tc.want {
				want = ShortTailStats{Parents: 1, Reported: 1, Checked: 8, Kept: 7}
			}
			if stats := rec.WorkerMetadata().ShortTail; stats != want {
				t.Fatalf("short tail = %+v, want %+v", stats, want)
			}
			if rec.request.audio.ReceivedSamples != len(data) {
				t.Fatalf("accounted %d", rec.request.audio.ReceivedSamples)
			}
		})
	}
}

func TestShortTailSingleUse(t *testing.T) {
	const n = 3 * SampleRate
	for _, tc := range []struct {
		name         string
		offset, size int
		generation   uint64
		prompt       string
		want         string
	}{
		{"exact", 100, n, 4, "", "12"},
		{"more voice", 100, n + 320, 4, "", "12"},
		{"shifted", 101, n, 4, "", ""},
		{"truncated", 100, n - 1, 4, "", ""},
		{"replacement", 100, n, 5, "", ""},
		{"hinted", 100, n, 4, "terms", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := workerRequest{tail: tailWindow{start: 100, generation: 4, id: "12", shortSamples: n}}
			r.audio.ReceivedSamples = tc.offset
			r.options.Prompt = tc.prompt
			if got := r.takeTailWindow(tc.generation, tc.size); got != tc.want {
				t.Fatalf("got %q", got)
			}
			r.audio.ReceivedSamples = 100
			r.options.Prompt = ""
			if r.takeTailWindow(4, n) != "" {
				t.Fatal("reused a consumed hint")
			}
		})
	}
}

func TestShortTailAdmissionAndLongWindow(t *testing.T) {
	for _, mode := range []string{"grown", "stop", "cancel", "ordinary", "speaking"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			planning, stop := context.WithCancel(ctx)
			defer stop()
			var decoded, hints []int
			sink := newContinuousSink(ctx, func(_ context.Context, b []byte) (string, error) {
				decoded = append(decoded, len(b)/2)
				return "ok", nil
			})
			defer sink.Close()
			rec := &Recognizer{Sink: sink, session: ctx}
			rec.BindPiecePlanning(planning, false)
			if mode != "ordinary" {
				if err := rec.EnableEarlySegmentation(); err != nil {
					t.Fatal(err)
				}
			}
			const cut = 16*SampleRate + SampleRate/2
			sink.prefetch = func(_ context.Context, start int64, b []byte) {
				if start != cut {
					t.Errorf("wrong origin %d", start)
				}
				hints = append(hints, len(b)/2)
			}
			gaps := [][2]int{{16 * SampleRate, 17 * SampleRate}}
			if mode != "speaking" {
				gaps = append(gaps, [2]int{22*SampleRate - earlyPiecePauseSamples, 23 * SampleRate}, [2]int{26 * SampleRate, 27 * SampleRate})
			}
			pcm := earlyTestPCM(27, gaps...)
			last := 0
			for _, end := range []int{20 * SampleRate, 22*SampleRate - 1, 22 * SampleRate, 23 * SampleRate, 26 * SampleRate, 27 * SampleRate} {
				if end == 22*SampleRate {
					if len(hints) != 0 {
						t.Fatal("admitted before the first eligible opportunity")
					}
					if mode == "stop" {
						stop()
					}
				}
				if err := rec.TryWrite(pcm[last:end]); err != nil {
					t.Fatal(err)
				}
				last = end
				waitTailConsumer(t, sink, ctx)
				if end == 22*SampleRate && mode == "cancel" {
					if err := sink.Close(); err != nil {
						t.Fatal(err)
					}
					if len(hints) != 1 || len(decoded) != 1 {
						t.Fatalf("cancel: %v %v", hints, decoded)
					}
					return
				}
			}
			if err := rec.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if mode == "grown" {
				if len(hints) != 2 || hints[0] != 22*SampleRate-cut || hints[1] != 26*SampleRate-cut {
					t.Fatalf("short and full hints %v", hints)
				}
			} else if mode == "speaking" {
				if len(hints) != 2 || hints[0] != 22*SampleRate-cut || hints[1] != 26*SampleRate-cut {
					t.Fatalf("no pause during continuous speech: hints=%v", hints)
				}
			} else if len(hints) != 0 {
				t.Fatalf("unexpected hints %v", hints)
			}
			if mode == "ordinary" {
				if len(decoded) != 1 || decoded[0] != len(pcm) {
					t.Fatalf("ordinary %v", decoded)
				}
			} else if len(decoded) != 2 || decoded[0] != cut || decoded[1] != len(pcm)-cut {
				t.Fatalf("decode %v", decoded)
			}
		})
	}
}

func TestShortTailCounterEvidence(t *testing.T) {
	var stats ShortTailStats
	for _, pair := range [][2]string{{"", ""}, {"null", "2"}, {"0", "1"}, {"-2", "0"}, {"8", `"7"`}, {"0", "0"}, {"7", "6"}, {"5", "5"}} {
		stats.record(workerResponse{DraftChecked: []byte(pair[0]), DraftKept: []byte(pair[1])})
	}
	if stats != (ShortTailStats{Parents: 8, Reported: 3, Checked: 12, Kept: 11}) {
		t.Fatal(stats)
	}
}

// A brief gap is evidence for speculation only once speech resumes. The
// optional request stops at the gap, even if a write includes more speech.
func TestShortTailResumedGap(t *testing.T) {
	const (
		cut = 16*SampleRate + SampleRate/2
		end = 21*SampleRate + SampleRate/2
		f   = pauseFrameSamples
	)
	for _, tc := range []struct {
		name          string
		quiet, resume int
		stop, want    bool
	}{
		{"six frames", 6, f, false, true},
		{"across writes", 7, 3*f + 73, false, true},
		{"one frame short", 5, 3 * f, false, false},
		{"open pause", 7, 0, false, false},
		{"partial resumption", 7, f - 1, false, false},
		{"released", 7, 2 * f, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			planning, stop := context.WithCancel(ctx)
			defer stop()
			audio := earlyTestPCM(24, [2]int{16 * SampleRate, 17 * SampleRate}, [2]int{end - tc.quiet*f, end}, [2]int{23 * SampleRate, 23*SampleRate + 7*f})
			var decoded []byte
			s := newContinuousSink(ctx, func(_ context.Context, b []byte) (string, error) {
				decoded = append(decoded, b...)
				return "ok", nil
			})
			defer s.Close()
			rec := &Recognizer{Sink: s, session: ctx}
			rec.BindPiecePlanning(planning, false)
			if err := rec.EnableEarlySegmentation(); err != nil {
				t.Fatal(err)
			}
			hints := 0
			s.prefetch = func(_ context.Context, start int64, b []byte) {
				hints++
				if start != cut || !bytes.Equal(b, testPCMBytes(audio[cut:end])) {
					t.Errorf("hint range %d + %d", start, len(b)/2)
				}
			}
			last := 0
			write := func(to int) {
				t.Helper()
				if to > last {
					if err := rec.TryWrite(audio[last:to]); err != nil {
						t.Fatal(err)
					}
					waitTailConsumer(t, s, ctx)
					last = to
				}
			}
			write(20 * SampleRate)
			write(end - 31)
			if hints != 0 {
				t.Fatal("premature hint")
			}
			if tc.stop {
				stop()
			}
			write(end + tc.resume)
			if tc.want {
				write(len(audio))
			}
			stop()
			if err := rec.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if (hints == 1) != tc.want || hints > 1 || !bytes.Equal(decoded, testPCMBytes(audio[:last])) {
				t.Fatalf("hints=%d, decoded=%d want=%d", hints, len(decoded)/2, last)
			}
		})
	}
}

// A user's release never waits to reach the planning threshold, a pause or
// a minimum worker prefix. An uncut utterance stays one authoritative request.
func TestEarlyReleaseWithoutPiece(t *testing.T) {
	for _, n := range []int{1, SampleRate / 2, 2*SampleRate - 1, 6 * SampleRate, earlyPieceStartSamples - 1, earlyPieceStartSamples, earlyPieceStartSamples + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			plan, stop := context.WithCancel(ctx)
			defer stop()
			var calls, hints int
			pcm := earlyTestPCM(21)[:n]
			s := newContinuousSink(ctx, func(_ context.Context, b []byte) (string, error) {
				calls++
				if !bytes.Equal(b, testPCMBytes(pcm)) {
					t.Error("changed input")
				}
				return "whole", nil
			})
			defer s.Close()
			s.prefetch = func(context.Context, int64, []byte) { hints++ }
			rec := &Recognizer{Sink: s, session: ctx}
			rec.BindPiecePlanning(plan, false)
			if err := rec.EnableEarlySegmentation(); err != nil {
				t.Fatal(err)
			}
			if err := rec.TryWrite(pcm); err != nil {
				t.Fatal(err)
			}
			waitTailConsumer(t, s, ctx)
			if calls != 0 || hints != 0 {
				t.Fatal("uncut audio started a segment or hint")
			}
			stop()
			if err := rec.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if word, err := rec.FinalText(); err != nil || word != "whole" || calls != 1 || hints != 0 || s.coveredSamples != int64(n) {
				t.Fatalf("final %q, %v calls=%d hints=%d coverage=%d", word, err, calls, hints, s.coveredSamples)
			}
		})
	}
}

func TestShortTailOriginAndQuiet(t *testing.T) {
	// A completed cut has already left 1.9 s of pending PCM at claim.
	// One more 100 ms fills the protocol minimum. No further two seconds
	// of speech are needed when the pause is already clear.
	const origin = 18*SampleRate + SampleRate/10
	for _, tc := range []struct {
		name         string
		count        int
		silent, want bool
	}{
		{"below worker minimum", shortTailMinSamples - 1, false, false},
		{"first eligible quiet", shortTailMinSamples, false, true},
		{"silent input", 5 * SampleRate, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcm := make([]int16, tc.count)
			if !tc.silent {
				for j := range pcm[:SampleRate] {
					pcm[j] = 123
				}
			}
			s := continuousSink{
				prefetch:     func(context.Context, int64, []byte) {},
				earlyEnabled: true, coveredSamples: origin, pieceClaim: 20 * SampleRate,
				acceptedSamples: int64(origin + tc.count), pending: testPCMBytes(pcm),
			}
			for j, v := range pcm {
				s.trackTailSample(v, j+1, s.pieceClaim+1)
			}
			if got := s.tailDueLocked(); got != tc.want {
				t.Fatalf("got %t want %t", got, tc.want)
			}
		})
	}
}

// A closed gap already overtaken while the previous piece was in flight
// must not spend the only early hint before the next fresh opportunity.
func TestShortTailGapAlreadyPastWhenPieceReturns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var decoded []byte
	s := newContinuousSink(ctx, func(c context.Context, b []byte) (string, error) {
		if len(decoded) == 0 {
			close(entered)
			select {
			case <-release:
			case <-c.Done():
				return "", c.Err()
			}
		}
		decoded = append(decoded, b...)
		return "ok", nil
	})
	defer s.Close()
	rec := &Recognizer{Sink: s, session: ctx}
	if err := rec.EnableEarlySegmentation(); err != nil {
		t.Fatal(err)
	}
	const cut = 16460 * SampleRate / 1000
	const end = 22040 * SampleRate / 1000
	pcm := earlyTestPCM(24, [2]int{16 * SampleRate, 16920 * SampleRate / 1000}, [2]int{20240 * SampleRate / 1000, 20400 * SampleRate / 1000}, [2]int{21900 * SampleRate / 1000, end})
	var hints []int
	s.prefetch = func(_ context.Context, start int64, data []byte) {
		if start != cut || !bytes.Equal(data, testPCMBytes(pcm[cut:cut+len(data)/2])) {
			t.Error("wrong draft origin or changed prefix")
		}
		hints = append(hints, len(data)/2)
	}
	write := func(b []int16) {
		t.Helper()
		if err := rec.TryWrite(b); err != nil {
			t.Fatal(err)
		}
	}
	write(pcm[:20*SampleRate])
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	const ready = 20700 * SampleRate / 1000
	write(pcm[20*SampleRate : ready])
	close(release)
	waitTailConsumer(t, s, ctx)
	if len(hints) != 0 {
		t.Errorf("spent hint on stale gap: %v", hints)
	}
	write(pcm[ready : 22*SampleRate])
	waitTailConsumer(t, s, ctx)
	write(pcm[22*SampleRate:])
	waitTailConsumer(t, s, ctx)
	if err := rec.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if len(hints) != 1 || hints[0] != end-cut || !bytes.Equal(decoded, testPCMBytes(pcm)) {
		t.Fatalf("hints=%v, need %d, decoded=%d", hints, end-cut, len(decoded)/2)
	}
}
