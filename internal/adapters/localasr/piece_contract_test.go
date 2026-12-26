package localasr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

func TestPieceContractTimings(t *testing.T) {
	for _, tc := range []struct{ total, gap, pause, want int }{
		{20000, 15000, 1000, 15500}, {20000, 13000, 100, 0}, {24000, 0, 0, 0}, {25000, 17000, 100, 17050},
	} {
		pcm := bytes.Repeat([]byte{1, 2}, tc.total*16)
		clear(pcm[tc.gap*32 : (tc.gap+tc.pause)*32])
		cut, ok := earlyPieceCut(pcm)
		t.Logf("audio=%dms gap=%dms cut=%dms ready=%t", tc.total, tc.pause, cut/32, ok)
		if ok != (tc.want > 0) || cut != tc.want*32 {
			t.Fatal("unexpected sample boundary", cut/2)
		}
	}
}

func TestPieceContractDrainWhileClaimed(t *testing.T) {
	for _, name := range []string{"success", "unclaimed_error", "issued_error", "dead_worker", "cancel"} {
		t.Run(name, func(t *testing.T) {
			claimed, release := make(chan struct{}), make(chan struct{})
			samples := make([]int16, 20*SampleRate)
			for i := range samples {
				if i < 15*SampleRate || i >= 16*SampleRate {
					samples[i] = int16(1500 + i%100)
				}
			}
			var spans [][]byte
			firstErr := errors.New("preparation failed")
			worker := &workerRequest{}
			s := newContinuousSink(t.Context(), func(ctx context.Context, p []byte) (string, error) {
				spans = append(spans, bytes.Clone(p))
				if len(spans) == 1 {
					close(claimed)
					select {
					case <-release:
					case <-ctx.Done():
						return "", ctx.Err()
					}
					switch name {
					case "dead_worker":
						return "", ErrWorkerGenerationInvalid
					case "issued_error":
						worker.issued.Store(true)
						return "", firstErr
					case "unclaimed_error":
						return "", firstErr
					}
				}
				return "原句。", nil
			})
			s.request = worker
			defer s.Close()
			if err := s.enableEarlyPieces(func(string, int64, int64) { t.Error("piece escaped after seal") }); err != nil {
				t.Fatal(err)
			}
			if err := s.TryWrite(samples); err != nil {
				t.Fatal(err)
			}
			select {
			case <-claimed:
			case <-time.After(2 * time.Second):
				t.Fatal("missing claimed piece")
			}
			tail := []int16{1, -1, 7}
			if err := s.TryWrite(tail); err != nil {
				t.Fatal(err)
			}
			if name == "cancel" {
				s.Close()
				if len(spans) != 1 {
					t.Fatal("reissued on cancel")
				}
				return
			}
			done := make(chan error, 1)
			go func() { done <- s.Drain(t.Context()) }()
			waitContinuousSeal(t, s)
			close(release)
			err := <-done
			if name == "dead_worker" || name == "issued_error" {
				if len(spans) != 1 || err == nil {
					t.Fatal("failed request was replayed")
				}
				return
			}
			if err != nil || len(spans) != 2 {
				t.Fatalf("requests=%d err=%v", len(spans), err)
			}
			expected, _ := binary.Append(nil, binary.LittleEndian, append(samples, tail...))
			got := spans[1]
			wantText := "原句。"
			if name == "success" {
				got = append(spans[0], got...)
				wantText += wantText
			}
			text, ok, err := s.Transcript()
			if !bytes.Equal(expected, got) || text != wantText || !ok || err != nil {
				t.Fatal("lost or duplicated audio or words")
			}
		})
	}
}
