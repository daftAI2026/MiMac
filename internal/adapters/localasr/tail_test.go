// [INPUT] A synthetic JSON worker, managed cuts and a stop during recording.
// [OUTPUT] Sample-exact segment and tail with one optional window reference.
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

func TestAcousticWindowEvidence(t *testing.T) {
	var got AcousticWindowStats
	for _, raw := range []string{"", "null", "-1", "1.5", "4294967296", "0", "2"} {
		got.record([]byte(raw), nil)
	}
	if got != (AcousticWindowStats{Parents: 7, Reported: 2, Hits: 1, Reused: 2}) {
		t.Fatal(got)
	}
}

func TestEarlyTailWindowWire(t *testing.T) {
	t.Setenv("MIMAC_TEST_WINDOW_COUNTERS", "1")
	for _, tc := range []struct {
		name, capability, prompt string
		want                     bool
	}{
		{"supported", "1", "", true}, {"no support", "0", "", false}, {"unknown", "2", "", false}, {"terms", "1", "MiMac", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := strings.Replace(previewReady, `"protocol":3`, `"protocol":3,"prefix_windows":1,"tail_prefetch":`+tc.capability, 1)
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
			data := earlyTestPCM(24, [2]int{12 * SampleRate, 13 * SampleRate}, [2]int{23 * SampleRate, 24 * SampleRate})
			sink := rec.Sink.(*continuousSink)
			for _, part := range [][]int16{data[:20*SampleRate], data[20*SampleRate:]} {
				if err := rec.TryWrite(part); err != nil {
					t.Fatal(err)
				}
				waitTailConsumer(t, sink, ctx)
			}
			const cut = 12*SampleRate + SampleRate/2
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
			if strings.Contains(got, `"window_parent":"2"`) != tc.want || strings.Contains(got, `"prefetch"`) || strings.Contains(got, `"draft"`) {
				t.Fatalf("unexpected tail handoff: %s", got)
			}
			if tc.prompt != "" && strings.Count(got, `"prompt":"MiMac"`) != 2 {
				t.Fatalf("missing frozen terms on foreground: %s", got)
			}
			want := AcousticWindowStats{}
			if tc.want {
				want = AcousticWindowStats{Eligible: 1, Parents: 1, Reported: 1, Hits: 1, Reused: 1}
			} else if tc.prompt == "" {
				want.Eligible = 1
			}
			if got := rec.WorkerMetadata().Windows; got != want {
				t.Fatalf("window counters %+v, want %+v", got, want)
			}
			if rec.request.audio.ReceivedSamples != len(data) {
				t.Fatalf("accounted %d", rec.request.audio.ReceivedSamples)
			}
		})
	}
}

func waitTailConsumer(t *testing.T, s *continuousSink, ctx context.Context) {
	t.Helper()
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestTailWindowIdentity(t *testing.T) {
	for _, tc := range []struct {
		name         string
		offset, size int
		gen          uint64
		prompt       string
		want         string
	}{
		{"exact", 200, tailWindowSamples, 3, "", "18"},
		{"shifted", 201, tailWindowSamples, 3, "", ""},
		{"short", 200, tailWindowSamples - 1, 3, "", ""},
		{"other worker", 200, tailWindowSamples, 4, "", ""},
		{"prompt", 200, tailWindowSamples, 3, "term", "18"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := workerRequest{tail: tailWindow{start: 200, generation: 3, id: "18"}}
			r.audio.ReceivedSamples = tc.offset
			r.options.Prompt = tc.prompt
			if got := r.takeTailWindow(tc.gen, tc.size); got != tc.want {
				t.Fatalf("got parent %q", got)
			}
			if r.tail != (tailWindow{}) {
				t.Fatal("consumed window retained")
			}
		})
	}
}

func TestTailSchedulingAndStop(t *testing.T) {
	for _, tc := range []string{"enabled", "ordinary", "stopped", "open speech", "silence from before window", "busy"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			life, stop := context.WithCancel(ctx)
			defer stop()
			var submitted []byte
			sink := newContinuousSink(ctx, func(_ context.Context, b []byte) (string, error) {
				submitted = append(submitted, b...)
				return "ok", nil
			})
			rec := &Recognizer{Sink: sink, session: ctx}
			rec.BindPiecePlanning(life, false)
			defer sink.Close()
			var starts []int64
			hints := make(chan struct{}, 1)
			release := make(chan struct{})
			sink.prefetch = func(c context.Context, start int64, b []byte) {
				starts = append(starts, start)
				if tc == "busy" {
					hints <- struct{}{}
					select {
					case <-release:
					case <-c.Done():
					}
				}
			}
			if tc != "ordinary" {
				if err := rec.EnableEarlySegmentation(); err != nil {
					t.Fatal(err)
				}
			}
			pause := 23 * SampleRate
			if tc == "open speech" {
				pause = 24 * SampleRate
			}
			if tc == "silence from before window" {
				pause = 20*SampleRate + SampleRate/4
			}
			data := earlyTestPCM(24, [2]int{12 * SampleRate, 13 * SampleRate}, [2]int{pause, 24 * SampleRate})
			if err := rec.TryWrite(data[:20*SampleRate]); err != nil {
				t.Fatal(err)
			}
			waitTailConsumer(t, sink, ctx)
			if tc == "stopped" {
				stop()
			}
			for i := 20 * SampleRate; i < len(data); i += 320 {
				if err := rec.TryWrite(data[i : i+320]); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "busy" {
				select {
				case <-hints:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				stop()
				data = append(data, 7, -7, 9)
				if err := rec.TryWrite(data[len(data)-3:]); err != nil {
					t.Fatal(err)
				}
				close(release)
			}
			waitTailConsumer(t, sink, ctx)
			if err := rec.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc == "enabled" || tc == "busy" || tc == "open speech" {
				want = 1
			}
			if len(starts) != want || want == 1 && starts[0] != 12*SampleRate+SampleRate/2 {
				t.Fatalf("starts %v", starts)
			}
			if !bytes.Equal(submitted, testPCMBytes(data)) || sink.coveredSamples != int64(len(data)) {
				t.Fatal("PCM changed")
			}
		})
	}
}

func TestTailWindowsRestartAtEachConfirmedBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got []byte
	var starts []int64
	sink := newContinuousSink(ctx, func(_ context.Context, b []byte) (string, error) {
		got = append(got, b...)
		return "piece", nil
	})
	defer sink.Close()
	if err := sink.enableEarlySegmentation(nil); err != nil {
		t.Fatal(err)
	}
	data := dataForTailTest()
	sink.prefetch = func(_ context.Context, offset int64, pcm []byte) {
		if offset != int64(len(got)/2) || !bytes.Equal(pcm, testPCMBytes(data[offset:offset+int64(len(pcm)/2)])) {
			t.Error("wrong acoustic origin")
		}
		starts = append(starts, offset)
	}
	at := 0
	for _, sec := range []int{20, 23, 28, 35, 41, 47} {
		if err := sink.TryWrite(data[at : sec*SampleRate]); err != nil {
			t.Fatal(err)
		}
		at = sec * SampleRate
		waitTailConsumer(t, sink, ctx)
	}
	if err := sink.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starts) != 3 || starts[0] >= starts[1] || starts[1] >= starts[2] || !bytes.Equal(got, testPCMBytes(data)) {
		t.Fatalf("starts %v sent %d", starts, len(got))
	}
}

func dataForTailTest() []int16 {
	var pauses [][2]int
	for _, end := range []int{13, 23, 26, 35, 38, 47} {
		pauses = append(pauses, [2]int{end*SampleRate - SampleRate/2, end * SampleRate})
	}
	return earlyTestPCM(47, pauses...)
}

// A pause can arrive entirely while the preceding piece owns the worker.
// Stop closes planning, not the stream of accepted samples.
func TestTailPauseDuringClaimedPiece(t *testing.T) {
	for _, name := range []string{"ready", "stopped", "rejected", "cancelled", "resumed", "short resumed", "before pacing", "before claim"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			plan, stop := context.WithCancel(ctx)
			defer stop()
			entered, release := make(chan struct{}), make(chan struct{})
			var requests [][]byte
			var hints, notifications int
			sink := newContinuousSink(ctx, func(c context.Context, b []byte) (string, error) {
				requests = append(requests, bytes.Clone(b))
				if len(requests) == 1 {
					close(entered)
					select {
					case <-release:
					case <-c.Done():
						return "", c.Err()
					}
					if name == "rejected" {
						return "", fmt.Errorf("refused before submission")
					}
					return "first", nil
				}
				return "tail", nil
			})
			defer sink.Close()
			rec := &Recognizer{Sink: sink, session: ctx}
			rec.BindPiecePlanning(plan, false)
			if err := sink.enableEarlyPieces(func(string, int64, int64) { notifications++ }); err != nil {
				t.Fatal(err)
			}
			cut := 12*SampleRate + SampleRate/2
			pcm := earlyTestPCM(24, [2]int{12 * SampleRate, 13 * SampleRate}, [2]int{23 * SampleRate, 24 * SampleRate})
			if name == "resumed" {
				pcm = append(pcm, earlyTestPCM(1)...)
			}
			end := len(pcm)
			if name == "short resumed" || name == "before pacing" || name == "before claim" {
				cut = 16*SampleRate + SampleRate/2
				end = 22 * SampleRate
				seconds := 24
				switch name {
				case "before pacing":
					end -= pauseFrameSamples
				case "before claim":
					end = 20*SampleRate - pauseFrameSamples
					seconds = 21
				}
				pcm = earlyTestPCM(seconds, [2]int{16 * SampleRate, 17 * SampleRate}, [2]int{end - 7*pauseFrameSamples, end})
				if name == "before pacing" {
					// This early closed gap was stale when the claim returned.
					// Continued speech qualifies the current prefix instead.
					end = len(pcm)
				}
			}
			sink.prefetch = func(_ context.Context, start int64, b []byte) {
				hints++
				if start != int64(cut) || !bytes.Equal(b, testPCMBytes(pcm[cut:end])) {
					t.Error("preview used a different origin")
				}
			}
			if err := sink.TryWrite(pcm[:20*SampleRate]); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if err := sink.TryWrite(pcm[20*SampleRate:]); err != nil {
				t.Fatal(err)
			}
			if name == "stopped" {
				stop()
			}
			if name == "cancelled" {
				if err := sink.Close(); err != nil {
					t.Fatal(err)
				}
				if hints != 0 || notifications != 0 || len(requests) != 1 {
					t.Fatal("cancelled work escaped")
				}
				return
			}
			close(release)
			waitTailConsumer(t, sink, ctx)
			// Resumed speech still has a complete prefix for the idle encoder.
			wantHint := name == "ready" || name == "resumed" || name == "short resumed" || name == "before pacing"
			if (hints == 1) != wantHint || hints > 1 {
				t.Errorf("hints=%d", hints)
			}
			if notifications != 0 && (name == "stopped" || name == "rejected") {
				t.Error("unexpected publication")
			}
			stop()
			if err := sink.TryWrite([]int16{7, -7, 9}); err != nil {
				t.Fatal(err)
			}
			if err := sink.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			data := testPCMBytes(append(pcm, 7, -7, 9))
			if len(requests) != 2 || !bytes.Equal(requests[0], data[:2*cut]) {
				t.Fatal("wrong claimed input")
			}
			tail, want := data[2*cut:], "first tail"
			if name == "rejected" {
				tail, want = data, "tail"
			}
			if !bytes.Equal(requests[1], tail) {
				t.Fatal("unclaimed audio lost or duplicated")
			}
			if text, final, err := sink.Transcript(); err != nil || !final || text != want {
				t.Fatalf("%q %t %v", text, final, err)
			}
		})
	}
}

func TestOrdinaryTailWindowWire(t *testing.T) {
	for _, mode := range []string{"live", "disabled", "recorded", "released", "terms", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			ready := strings.Replace(previewReady, `"protocol":3`, `"protocol":3,"prefix_windows":1,"tail_prefetch":1`, 1)
			if mode == "unsupported" {
				ready = previewReady
			}
			rt, path := jsonRuntime(t, ready)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			opts := RequestOptions{}
			if mode == "terms" {
				opts.Prompt = "MiMac"
			}
			rec, err := rt.OpenWithOptions(ctx, path, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer rec.Close()
			life, stop := context.WithCancel(ctx)
			defer stop()
			if mode != "recorded" {
				rec.BindPiecePlanning(life, mode != "disabled")
			}
			data := earlyTestPCM(62, [2]int{32 * SampleRate, 34 * SampleRate})
			sink := rec.Sink.(*continuousSink)
			original := sink.prefetch
			var lengths []int
			if original != nil {
				sink.prefetch = func(c context.Context, start int64, b []byte) {
					lengths = append(lengths, len(b)/2)
					original(c, start, b)
				}
			}
			if mode == "released" {
				stop()
			}
			for _, part := range [][]int16{data[:60*SampleRate], data[60*SampleRate:]} {
				if err := rec.TryWrite(part); err != nil {
					t.Fatal(err)
				}
				waitTailConsumer(t, sink, ctx)
			}
			cut := int(sink.coveredSamples)
			if (mode == "live" || mode == "terms") && (len(lengths) != 1 || lengths[0] != tailWindowSamples || cut <= 0 || len(data)-cut <= 15*SampleRate) {
				t.Fatalf("cut=%d windows=%v", cut, lengths)
			}
			if (mode == "disabled" || mode == "recorded" || mode == "released") && len(lengths) > 0 {
				t.Fatalf("unexpected speculation: %v", lengths)
			}
			stop()
			if err := rec.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := rec.FinalText()
			if err != nil || strings.Contains(got, `"window_parent":"2"`) != (mode == "live" || mode == "terms") || strings.Contains(got, "prefetch_draft") || rec.WorkerMetadata().Audio.ReceivedSamples != len(data) {
				t.Fatalf("final=%q err=%v", got, err)
			}
			if mode != "released" {
				for _, part := range [][]int16{data[:cut], data[cut:]} {
					if strings.Count(got, fmt.Sprintf("%x", sha256.Sum256(testPCMBytes(part)))) != 1 {
						t.Fatalf("wrong coverage: %q", got)
					}
				}
			}
		})
	}
}

func TestAcousticOpportunityDoesNotPreemptCaption(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s := newContinuousSink(ctx, nil)
	defer s.Close()
	s.earlyEnabled = true
	s.planning = ctx
	s.prefetch = func(context.Context, int64, []byte) {}
	s.coveredSamples = 10 * SampleRate
	s.pending = make([]byte, tailWindowSamples*2)
	s.acceptedSamples = s.coveredSamples + tailWindowSamples
	s.tailDetector.peak = 1000
	s.caption = &captionPreview{cancel: stop}
	if s.tailDueLocked() {
		t.Fatal("prefetch would interrupt active display")
	}
	s.caption = nil
	if !s.tailDueLocked() {
		t.Fatal("continuous speech needs a window even without a display or a new pause")
	}
	stop()
	if s.tailDueLocked() {
		t.Fatal("released press admitted prefetch")
	}
}

// With a long first decode, a complete suffix and a due display can both
// be waiting when the consumer gets its worker back. No display can launch
// until it returns. Claim only the acoustic hint while the worker is idle.
func TestDueCaptionAtPieceCompletion(t *testing.T) {
	s := newContinuousSink(t.Context(), nil)
	defer s.Close()
	s.planning = t.Context()
	s.earlyEnabled = true
	s.prefetch = func(context.Context, int64, []byte) {}
	s.coveredSamples = 10 * SampleRate
	s.pending = make([]byte, tailWindowSamples*2)
	s.acceptedSamples = s.coveredSamples + tailWindowSamples
	s.tailDetector.peak = 1000
	s.caption = &captionPreview{next: 1}
	if s.tailDueLocked() {
		t.Fatal("new write delayed a due display")
	}
	s.running = make(chan struct{})
	due := s.tailDueLocked()
	s.running = nil
	if !due {
		t.Fatal("due display suppressed idle work while consumer was still running")
	}
}
