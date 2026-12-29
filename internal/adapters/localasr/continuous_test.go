// [INPUT] Controlled pauses and indexed PCM sent to the managed JSON worker.
// [OUTPUT] Exact sample coverage, text-only progress and one complete press transcript.
package localasr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

// The helper echoes a digest and its raw request. Checking each interval
// catches a lost tail, duplicated boundary, stale prompt or wrong request ID.
func TestManagedLongPress(t *testing.T) {
	const span = 30 * SampleRate
	samples := make([]int16, 4*span+1)
	for i := range samples {
		if i%span >= SampleRate/5 && i%span < span-SampleRate/5 {
			samples[i] = int16(4000 + i%15001)
		}
	}
	samples[len(samples)-1] = -1
	for _, block := range []int{320, 997, len(samples)} {
		t.Run(fmt.Sprint(block), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			r, path := jsonRuntime(t, promptReady)
			s, err := r.OpenWithOptions(ctx, path, RequestOptions{Prompt: "MiMac"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			for pos := 0; pos < len(samples); pos += block {
				if err = s.TryWrite(samples[pos:min(len(samples), pos+block)]); err != nil {
					t.Fatalf("offset=%d samples=%d: %v", pos, len(samples), err)
				}
			}
			if text, final, err := s.Transcript(); final || text != "" || err != nil {
				t.Fatalf("premature final=%t error=%v", final, err)
			}
			if err = s.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			text, final, err := s.Transcript()
			if !final || err != nil {
				t.Fatalf("no final, %v", err)
			}
			var want []string
			for i := 0; i < 4; i++ {
				end := (i + 1) * span
				if i == 3 {
					end = len(samples)
				}
				pcm, _ := binary.Append(nil, binary.LittleEndian, samples[i*span:end])
				want = append(want, fmt.Sprintf(`%x {"id":"%d","prompt":"MiMac","sample_rate":16000,"type":"transcribe"}`, sha256.Sum256(pcm), i+1))
			}
			if !strings.Contains(text, want[0]) {
				t.Fatalf("first interval not present in %q", text)
			}
			for _, part := range want {
				if !strings.HasPrefix(text, part) {
					t.Fatalf("misaligned request %q", text)
				}
				text = strings.TrimSpace(text[len(part):])
			}
			if text != "" {
				t.Fatal("trailing request")
			}
			if m := s.WorkerMetadata(); m.Audio.ReceivedSamples != len(samples) || !m.Audio.HasNonZeroPCM || m.Generation != 1 || !m.RequestIssued {
				t.Fatal(m)
			}
			if err = s.Drain(ctx); err == nil {
				t.Fatal("duplicate drain")
			}
		})
	}
}

func TestContinuousRecordingBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		cancel, fail, overload bool
	}{
		{"success", false, false, false}, {"cancel", true, false, false}, {"decode error", false, true, false}, {"backlog", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started, proceed := make(chan struct{}), make(chan struct{})
			calls := 0
			failure := errors.New("test decode failure")
			sink := newContinuousSink(ctx, func(ctx context.Context, pcm []byte) (string, error) {
				calls++
				if calls == 1 {
					close(started)
					select {
					case <-ctx.Done():
						return "", ctx.Err()
					case <-proceed:
					}
					return "first", nil
				}
				if tc.fail {
					return "", failure
				}
				return "second", nil
			})
			defer sink.Close()
			if err := sink.TryWrite(make([]int16, 60*SampleRate)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("did not start during capture")
			}
			if err := sink.TryWrite([]int16{-1}); err != nil {
				t.Fatal(err)
			}
			if tc.overload {
				if err := sink.TryWrite(make([]int16, maxOutstandingBytes/2)); !errors.Is(err, errRecognitionBacklog) {
					t.Fatal(err)
				}
			} else if tc.cancel {
				cancel()
			} else {
				close(proceed)
			}
			err := sink.Drain(t.Context())
			text, ok, _ := sink.Transcript()
			switch {
			case tc.overload:
				if !errors.Is(err, errRecognitionBacklog) {
					t.Fatal(err)
				}
			case tc.fail:
				if !errors.Is(err, failure) {
					t.Fatal(err)
				}
			case tc.cancel:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			default:
				if !ok || text != "first second" || err != nil {
					t.Fatalf("final %q %v %v", text, ok, err)
				}
				return
			}
			if ok || text != "" {
				t.Fatal("partial leaked on error")
			}
		})
	}
}

func TestContinuousHour(t *testing.T) {
	var samples, requests int
	const block = 30 * SampleRate
	span := make([]int16, block)
	sink := newContinuousSink(t.Context(), func(ctx context.Context, pcm []byte) (string, error) {
		if len(pcm) == 0 || len(pcm) > startPieceBytes || len(pcm)%2 != 0 {
			return "", fmt.Errorf("bad batch size %d", len(pcm))
		}
		for i := 0; i < len(pcm); i += 2 {
			if binary.LittleEndian.Uint16(pcm[i:]) != uint16(1+(samples+i/2)/block) {
				return "", fmt.Errorf("lost continuity at %d", samples+i/2)
			}
		}
		samples += len(pcm) / 2
		requests++
		return "段", nil
	})
	defer sink.Close()
	for i := 1; i <= 120; i++ {
		for j := range span {
			span[j] = int16(i)
		}
		if err := sink.TryWrite(span); err != nil {
			t.Fatal(err)
		}
		sink.mu.Lock()
		done := sink.running
		sink.mu.Unlock()
		if done != nil {
			<-done
		}
	}
	if err := sink.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	text, ok, err := sink.Transcript()
	if err != nil || !ok || requests < 2 || text != strings.Repeat("段", requests) || samples != 3600*SampleRate {
		t.Fatalf("got %d samples in %d requests, %v", samples, requests, err)
	}
	t.Logf("synthetic samples=%d requests=%d final=%v", samples, requests, ok)
}

func TestContinuousCaptionIsConfirmedPrefixOnly(t *testing.T) {
	c := newContinuousSink(t.Context(), func(ctx context.Context, pcm []byte) (string, error) { return "完成。", nil })
	r := &Recognizer{Sink: c, session: t.Context()}
	defer r.Close()
	events := make(chan string, 3)
	if err := r.SetPartialHandler(func(stable, draft string) {
		if draft != "" {
			t.Error("unexpected draft")
		}
		if _, ok, _ := r.Transcript(); ok {
			t.Error("published before drain")
		}
		events <- stable
	}); err != nil {
		t.Fatal(err)
	}
	chunk := make([]int16, 30*SampleRate)
	for i := range chunk {
		chunk[i] = 1
	}
	for i := 1; i <= 3; i++ {
		if err := r.TryWrite(chunk); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			continue
		}
		select {
		case text := <-events:
			if text != strings.Repeat("完成。", i-1) {
				t.Fatal("unstable prefix")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing confirmed segment")
		}
	}
	if err := r.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, ok, err := r.Transcript(); !ok || err != nil || text != "完成。完成。完成。" || len(events) != 0 {
		t.Fatal("bad final")
	}
}

// 8 kHz history doubles its PCM size on conversion. Recorded reads can
// wait for consumption without tying up a live capture or doubling its cap.
func TestManagedRecordingExpandedHistory(t *testing.T) {
	for _, n := range []int{maxOutstandingBytes / 2, maxOutstandingBytes} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var count int
			sink := newContinuousSink(t.Context(), func(_ context.Context, p []byte) (string, error) {
				if len(p) == 0 || len(p) > startPieceBytes {
					return "", errors.New("unbounded model input")
				}
				if count == 0 && p[0] != 1 {
					return "", errors.New("first byte lost")
				}
				count += len(p) / 2
				if count == n && p[len(p)-1] != 255 {
					return "", errors.New("final byte lost")
				}
				return "段", nil
			})
			defer sink.Close()
			rec := &Recognizer{Sink: sink, session: t.Context()}
			pcm := make([]int16, n)
			pcm[0], pcm[n-1] = 1, -1
			if err := rec.WriteRecording(pcm); err != nil {
				t.Fatal(err)
			}
			if err := rec.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			if count != n {
				t.Fatalf("expected %d samples got %d", n, count)
			}
		})
	}
}

func TestEnableEarlyPiecesRequiresManagedUnusedRecognizer(t *testing.T) {
	callback := func(string, int64, int64) {}
	batch := &Recognizer{Sink: openaispeech.NewBatchSink(func(context.Context, []byte) (string, error) {
		return "", nil
	})}
	if err := batch.EnableEarlyPieces(callback); err == nil {
		t.Fatal("non-managed recognizer accepted early pieces")
	}
	if err := batch.EnableEarlySegmentation(); err == nil {
		t.Fatal("non-managed recognizer accepted early segmentation")
	}

	sink := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "", nil })
	defer sink.Close()
	r := &Recognizer{Sink: sink}
	if err := r.EnableEarlyPieces(nil); err == nil {
		t.Fatal("nil callback accepted")
	}
	if err := r.EnableEarlyPieces(callback); err != nil {
		t.Fatal(err)
	}
	if err := r.EnableEarlyPieces(callback); err == nil {
		t.Fatal("duplicate enable accepted")
	}
	if err := r.EnableEarlySegmentation(); err == nil {
		t.Fatal("early segmentation accepted after early pieces")
	}
	segmented := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "", nil })
	defer segmented.Close()
	r = &Recognizer{Sink: segmented}
	if err := r.EnableEarlySegmentation(); err != nil {
		t.Fatal(err)
	}
	if err := r.EnableEarlySegmentation(); err == nil {
		t.Fatal("duplicate segmentation accepted")
	}
	if err := r.EnableEarlyPieces(callback); err == nil {
		t.Fatal("early pieces accepted after segmentation")
	}
	later := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "", nil })
	defer later.Close()
	r = &Recognizer{Sink: later}
	if err := r.TryWrite([]int16{1}); err != nil {
		t.Fatal(err)
	}
	if err := r.EnableEarlyPieces(callback); err == nil {
		t.Fatal("enable after first TryWrite accepted")
	}
	if err := r.EnableEarlySegmentation(); err == nil {
		t.Fatal("segmentation after first TryWrite accepted")
	}
}

func TestContinuousEarlySegmentationDoesNotNotifyOrPreview(t *testing.T) {
	input := earlyTestPCM(40, [2]int{16 * SampleRate, 16*SampleRate + 600*SampleRate/1000})
	requests := make(chan []byte, 4)
	var calls int
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		calls++
		requests <- bytes.Clone(pcm)
		return fmt.Sprintf("piece%d", calls), nil
	})
	defer sink.Close()
	qwen, ok := RecommendedModel("qwen3-asr-0-6b")
	if !ok {
		t.Fatal("missing managed Qwen fixture")
	}
	rec := &Recognizer{
		Sink:    sink,
		session: t.Context(),
		runtime: &Runtime{},
		load:    &workerLoad{model: qwen},
	}
	if err := rec.EnableEarlySegmentation(); err != nil {
		t.Fatal(err)
	}
	if err := rec.EnablePausePreview(t.Context(), func(context.Context, string) { t.Error("preview ran without a subscriber") }); err == nil {
		t.Fatal("segmentation enabled pause preview without an early pieces subscriber")
	}
	if err := rec.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	waitContinuousIdle(t, sink)
	earlyCalls := calls
	if earlyCalls == 0 {
		t.Fatal("early segmentation did not decode during capture")
	}
	if err := rec.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	var decoded []byte
	for len(requests) > 0 {
		decoded = append(decoded, (<-requests)...)
	}
	if got, want := len(decoded)/2, len(input); got != want || !bytes.Equal(decoded, testPCMBytes(input)) {
		t.Fatalf("segmented recognition covered %d samples, want %d with exact PCM", got, want)
	}
	if text, final, err := rec.Transcript(); err != nil || !final || text != "piece1 piece2" {
		t.Fatalf("final transcript %q final=%t err=%v", text, final, err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.pause != nil || sink.earlyNotify != nil {
		t.Fatal("segmentation created a preview or text notification subscription")
	}
}

func TestContinuousEarlySegmentationKeepsExplicitPartialHandler(t *testing.T) {
	input := earlyTestPCM(20, [2]int{16 * SampleRate, 16*SampleRate + 600*SampleRate/1000})
	partials := make(chan string, 2)
	var calls int
	sink := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) {
		calls++
		return fmt.Sprintf("piece%d", calls), nil
	})
	defer sink.Close()
	rec := &Recognizer{Sink: sink, session: t.Context()}
	if err := rec.SetPartialHandler(func(stable, tentative string) {
		if tentative != "" {
			t.Error("unexpected tentative partial")
		}
		partials <- stable
	}); err != nil {
		t.Fatal(err)
	}
	if err := rec.EnableEarlySegmentation(); err != nil {
		t.Fatal(err)
	}
	if err := rec.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	waitContinuousIdle(t, sink)
	select {
	case got := <-partials:
		if got != "piece1" {
			t.Fatalf("partial %q, want first confirmed segment", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("explicit partial handler did not receive the confirmed segment")
	}
	if err := rec.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, final, err := rec.Transcript(); err != nil || !final || text != "piece1 piece2" {
		t.Fatalf("final transcript %q final=%t err=%v", text, final, err)
	}
	if len(partials) != 0 {
		t.Fatalf("Drain emitted %d extra partial notifications", len(partials))
	}
}

func TestContinuousEarlyPiecesKeepCoverageAcrossSmallWrites(t *testing.T) {
	first := earlyTestPCM(20, [2]int{16 * SampleRate, 16*SampleRate + 600*SampleRate/1000})
	tail := earlyTestPCM(4)
	input := append(append([]int16(nil), first...), tail...)

	type earlyEvent struct {
		text              string
		covered, accepted int64
	}
	events := make(chan earlyEvent, 4)
	requests := make(chan []byte, 4)
	lockChecks := make(chan bool, 4)
	calls := 0
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		calls++
		requests <- append([]byte(nil), pcm...)
		return fmt.Sprintf("piece%d", calls), nil
	})
	defer sink.Close()
	r := &Recognizer{Sink: sink, session: t.Context()}
	if err := r.EnableEarlyPieces(func(text string, covered, accepted int64) {
		locked := !sink.mu.TryLock()
		if !locked {
			sink.mu.Unlock()
		}
		lockChecks <- locked
		events <- earlyEvent{text: text, covered: covered, accepted: accepted}
	}); err != nil {
		t.Fatal(err)
	}
	for pos, turn := 0, 0; pos < len(first); turn++ {
		block := []int{320, 997, 16000}[turn%3]
		end := min(len(first), pos+block)
		if err := r.TryWrite(first[pos:end]); err != nil {
			t.Fatalf("first input offset %d: %v", pos, err)
		}
		pos = end
	}
	var event earlyEvent
	select {
	case event = <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("missing early confirmation")
	}
	if event.text != "piece1" || event.covered != 16*SampleRate+300*SampleRate/1000 || event.accepted != 20*SampleRate {
		t.Fatalf("unexpected early event: %+v", event)
	}
	if locked := <-lockChecks; locked {
		t.Fatal("early callback ran while holding the sink lock")
	}
	if err := r.TryWrite(tail); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, final, err := r.Transcript(); err != nil || !final || text != "piece1 piece2" {
		t.Fatalf("final transcript %q final=%t err=%v", text, final, err)
	}
	if len(events) != 0 {
		t.Fatal("Drain emitted an early callback")
	}
	firstRequest, tailRequest := <-requests, <-requests
	want := testPCMBytes(input)
	got := append(firstRequest, tailRequest...)
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded PCM coverage differs: got %d bytes, want %d", len(got), len(want))
	}
	sink.mu.Lock()
	covered := sink.coveredSamples
	sink.mu.Unlock()
	if covered != int64(len(input)) {
		t.Fatalf("covered %d samples, want %d", covered, len(input))
	}
}

func TestContinuousWhitespacePieceAdvancesCoverageWithoutDuplicateCallbacks(t *testing.T) {
	input := earlyTestPCM(52,
		[2]int{16 * SampleRate, 16*SampleRate + 600*SampleRate/1000},
		[2]int{32 * SampleRate, 32*SampleRate + 600*SampleRate/1000},
		[2]int{48 * SampleRate, 48*SampleRate + 600*SampleRate/1000},
	)
	type earlyEvent struct {
		text              string
		covered, accepted int64
	}
	events := make(chan earlyEvent, 4)
	partials := make(chan string, 4)
	requests := make(chan int, 4)
	calls := 0
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		calls++
		requests <- len(pcm) / 2
		switch calls {
		case 1:
			return " alpha ", nil
		case 2:
			return " \t\n ", nil
		case 3:
			return " beta ", nil
		default:
			return " gamma ", nil
		}
	})
	defer sink.Close()
	r := &Recognizer{Sink: sink, session: t.Context()}
	if err := r.EnableEarlyPieces(func(text string, covered, accepted int64) {
		events <- earlyEvent{text: text, covered: covered, accepted: accepted}
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPartialHandler(func(stable, _ string) { partials <- stable }); err != nil {
		t.Fatal(err)
	}
	if err := r.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	waitContinuousIdle(t, sink)
	if len(requests) != 3 || len(events) != 2 || len(partials) != 2 {
		t.Fatalf("early work emitted %d requests, %d confirmations and %d partials; want 3, 2, 2", len(requests), len(events), len(partials))
	}

	first, second, third := <-requests, <-requests, <-requests
	event1, event2 := <-events, <-events
	if event1.text != "alpha" || event1.covered != int64(first) || event1.accepted != int64(len(input)) {
		t.Fatalf("first confirmation %+v, first request=%d", event1, first)
	}
	if event2.text != "alpha beta" || event2.covered != int64(first+second+third) || event2.accepted != int64(len(input)) {
		t.Fatalf("confirmation after whitespace %+v, requests=%d,%d,%d", event2, first, second, third)
	}
	if event2.covered <= event1.covered || second == 0 {
		t.Fatalf("whitespace span did not advance coverage: first=%+v second=%+v request=%d", event1, event2, second)
	}
	if partial1, partial2 := <-partials, <-partials; partial1 != "alpha" || partial2 != "alpha beta" {
		t.Fatalf("partial callbacks after whitespace: %q, %q", partial1, partial2)
	}
	select {
	case extra := <-events:
		t.Fatalf("empty normalized piece repeated confirmation: %+v", extra)
	default:
	}
	select {
	case extra := <-partials:
		t.Fatalf("empty normalized piece repeated partial: %q", extra)
	default:
	}

	if err := r.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, final, err := r.Transcript(); err != nil || !final || text != "alpha beta gamma" {
		t.Fatalf("final transcript %q final=%t err=%v", text, final, err)
	}
	if len(requests) != 1 {
		t.Fatalf("Drain emitted %d requests, want one tail request", len(requests))
	}
	if tail := <-requests; tail != len(input)-first-second-third {
		t.Fatalf("Drain decoded %d tail samples, want %d", tail, len(input)-first-second-third)
	}
	select {
	case extra := <-events:
		t.Fatalf("Drain emitted an early callback after sealing: %+v", extra)
	default:
	}
	select {
	case extra := <-partials:
		t.Fatalf("Drain emitted a partial after sealing: %q", extra)
	default:
	}
}

func TestContinuousEarlyDrainWaitsAndDrainsOnlyTail(t *testing.T) {
	input := earlyTestPCM(40, [2]int{16 * SampleRate, 16*SampleRate + 600*SampleRate/1000})
	started, release := make(chan struct{}), make(chan struct{})
	requests := make(chan int, 4)
	events := make(chan struct{}, 2)
	calls := 0
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		calls++
		requests <- len(pcm) / 2
		if len(pcm) == 0 {
			return "", errors.New("empty decode")
		}
		if calls == 1 {
			close(started)
			<-release
			return "early", nil
		}
		return "tail", nil
	})
	defer sink.Close()
	r := &Recognizer{Sink: sink, session: t.Context()}
	if err := r.EnableEarlyPieces(func(string, int64, int64) { events <- struct{}{} }); err != nil {
		t.Fatal(err)
	}
	if err := r.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("early request did not start")
	}
	drained := make(chan error, 1)
	go func() { drained <- r.Drain(t.Context()) }()
	waitContinuousSeal(t, sink)
	close(release)
	select {
	case err := <-drained:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Drain did not finish after the in-flight request")
	}
	first, tail := <-requests, <-requests
	wantFirst := 16*SampleRate + 300*SampleRate/1000
	if first != wantFirst || tail != len(input)-wantFirst {
		t.Fatalf("requests covered %d and %d samples, want %d and %d", first, tail, wantFirst, len(input)-wantFirst)
	}
	if len(events) != 0 {
		t.Fatal("Stop/Drain emitted a callback after sealing")
	}
	if text, final, err := r.Transcript(); err != nil || !final || text != "early tail" {
		t.Fatalf("final transcript %q final=%t err=%v", text, final, err)
	}
}

func TestContinuousManagedLongPausesScheduleClosedGaps(t *testing.T) {
	input := earlyTestPCM(121,
		[2]int{23*SampleRate + SampleRate/2, 24*SampleRate + SampleRate/2},
		[2]int{49*SampleRate + SampleRate/2, 50*SampleRate + SampleRate/2},
		[2]int{75*SampleRate + SampleRate/2, 76*SampleRate + SampleRate/2},
		[2]int{101*SampleRate + SampleRate/2, 102*SampleRate + SampleRate/2},
	)
	requests := make(chan []byte, 8)
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		requests <- append([]byte(nil), pcm...)
		return "段", nil
	})
	defer sink.Close()
	if err := sink.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	var decoded []byte
	for i, want := range []int{24, 26, 26, 26} {
		select {
		case pcm := <-requests:
			if got := len(pcm) / 2; got != want*SampleRate {
				t.Fatalf("request %d has %d samples, want %d", i+1, got, want*SampleRate)
			}
			decoded = append(decoded, pcm...)
		case <-time.After(5 * time.Second):
			t.Fatalf("request %d did not start", i+1)
		}
	}
	waitContinuousIdle(t, sink)
	select {
	case extra := <-requests:
		t.Fatalf("decoded %d samples before Drain, extra request=%d", len(decoded)/2, len(extra)/2)
	default:
	}
	if err := sink.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case tail := <-requests:
		if got := len(tail) / 2; got != 19*SampleRate {
			t.Fatalf("Drain tail has %d samples, want %d", got, 19*SampleRate)
		}
		decoded = append(decoded, tail...)
	case <-time.After(5 * time.Second):
		t.Fatal("Drain tail did not start")
	}
	if want := testPCMBytes(input); !bytes.Equal(decoded, want) {
		t.Fatalf("decoded PCM differs: got %d bytes, want %d", len(decoded), len(want))
	}
}

func TestContinuousManagedWaitsAndRechecksForClosedPause(t *testing.T) {
	input := earlyTestPCM(67,
		[2]int{23*SampleRate + SampleRate/2, 24*SampleRate + SampleRate/2},
		[2]int{65*SampleRate + SampleRate/2, 66*SampleRate + SampleRate/2},
	)
	requests := make(chan []byte, 4)
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		requests <- append([]byte(nil), pcm...)
		return "段", nil
	})
	defer sink.Close()
	if err := sink.TryWrite(input[:60*SampleRate]); err != nil {
		t.Fatal(err)
	}
	first := receiveContinuousRequest(t, requests)
	if got := len(first) / 2; got != 24*SampleRate {
		t.Fatalf("first request has %d samples, want %d", got, 24*SampleRate)
	}
	waitContinuousIdle(t, sink)
	for second := 61; second <= 67; second++ {
		start := (second - 1) * SampleRate
		end := second * SampleRate
		if err := sink.TryWrite(input[start:end]); err != nil {
			t.Fatal(err)
		}
		waitContinuousIdle(t, sink)
		if second < 67 {
			select {
			case pcm := <-requests:
				t.Fatalf("request began at %d seconds before the pause closed: %d samples", second, len(pcm)/2)
			default:
			}
		}
	}
	second := receiveContinuousRequest(t, requests)
	if got := len(second) / 2; got != 42*SampleRate {
		t.Fatalf("second request has %d samples, want %d", got, 42*SampleRate)
	}
	if err := sink.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	tail := receiveContinuousRequest(t, requests)
	decoded := append(append(append([]byte(nil), first...), second...), tail...)
	if want := testPCMBytes(input); !bytes.Equal(decoded, want) {
		t.Fatalf("decoded PCM differs: got %d bytes, want %d", len(decoded), len(want))
	}
}

func TestContinuousManagedUpperFallbackKeepsThirtySecondTie(t *testing.T) {
	input := make([]int16, 60*SampleRate)
	for i := range input {
		input[i] = 2200
	}
	requests := make(chan []byte, 4)
	sink := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
		requests <- append([]byte(nil), pcm...)
		return "段", nil
	})
	defer sink.Close()
	if err := sink.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	first := receiveContinuousRequest(t, requests)
	if got := len(first) / 2; got != 30*SampleRate {
		t.Fatalf("upper fallback chose %d samples, want the existing 30-second tie", got)
	}
	if err := sink.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := receiveContinuousRequest(t, requests)
	if got := len(second) / 2; got != 30*SampleRate {
		t.Fatalf("Drain tail has %d samples, want %d", got, 30*SampleRate)
	}
}

func TestManagedPieceCutRequiresCompletedPauseOfAtLeast300ms(t *testing.T) {
	pcm := testPCMBytes(earlyTestPCM(30, [2]int{24 * SampleRate, 24*SampleRate + 200*SampleRate/1000}))
	if cut, ready := new(pauseFrameCache).managedCut(pcm); ready {
		t.Fatalf("200 ms pause selected at %d samples", cut/2)
	}
}

func receiveContinuousRequest(t *testing.T, requests <-chan []byte) []byte {
	t.Helper()
	select {
	case pcm := <-requests:
		return pcm
	case <-time.After(5 * time.Second):
		t.Fatal("continuous request did not start")
		return nil
	}
}

func earlyTestPCM(seconds int, pauses ...[2]int) []int16 {
	samples := make([]int16, seconds*SampleRate)
	for i := range samples {
		samples[i] = int16(2200 + i%997)
	}
	for _, pause := range pauses {
		clear(samples[pause[0]:pause[1]])
	}
	return samples
}

func testPCMBytes(samples []int16) []byte {
	pcm := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample))
	}
	return pcm
}

func waitContinuousIdle(t *testing.T, sink *continuousSink) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		sink.mu.Lock()
		running := sink.running
		sink.mu.Unlock()
		if running == nil {
			return
		}
		select {
		case <-running:
		case <-timer.C:
			t.Fatal("continuous worker did not become idle")
		}
	}
}

func waitContinuousSeal(t *testing.T, sink *continuousSink) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		sink.mu.Lock()
		sealed := sink.sealed
		sink.mu.Unlock()
		if sealed {
			return
		}
		select {
		case <-time.After(time.Millisecond):
		case <-timer.C:
			t.Fatal("Drain did not seal the continuous sink")
		}
	}
}

// Long gaps enclosing a short utterance are more useful than a later,
// longer gap for a decoder prone to overcounting repeated phrases.
func TestManagedSparsePauseCoverage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		gapEnd int
		want   int
	}{
		{"repeated", 25, 21},
		{"one long pause", 23, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, path := jsonRuntime(t, promptReady)
			s, err := r.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			input := earlyTestPCM(60, [2]int{20 * SampleRate, 22 * SampleRate}, [2]int{23 * SampleRate, tc.gapEnd * SampleRate}, [2]int{30 * SampleRate, 34 * SampleRate})
			if err = s.TryWrite(input); err != nil {
				t.Fatal(err)
			}
			waitContinuousIdle(t, s.Sink.(*continuousSink))
			if err = s.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err := s.FinalText()
			if err != nil {
				t.Fatal(err)
			}
			first := tc.want * SampleRate
			// The worker fixture returns a digest for each disjoint request.
			prefix := fmt.Sprintf("%x ", sha256.Sum256(testPCMBytes(input[:first])))
			if !strings.HasPrefix(got, prefix) {
				t.Fatalf("first request must end at %d s, got %s", tc.want, got)
			}
			if n := s.WorkerMetadata().Audio.ReceivedSamples; n != len(input) {
				t.Fatalf("sent %d of %d samples", n, len(input))
			}
		})
	}
}
