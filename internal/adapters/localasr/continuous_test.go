// [INPUT] Controlled pauses and indexed PCM sent to the managed JSON worker.
// [OUTPUT] Exact per-request byte proofs and one complete press transcript.
package localasr

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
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
