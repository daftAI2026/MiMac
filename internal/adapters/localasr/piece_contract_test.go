package localasr

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"testing/synctest"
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
	for _, mode := range []string{"early pieces", "segmentation"} {
		t.Run(mode, func(t *testing.T) {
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
					var enableErr error
					if mode == "early pieces" {
						enableErr = s.enableEarlyPieces(func(string, int64, int64) { t.Error("piece escaped after seal") })
					} else {
						enableErr = s.enableEarlySegmentation(nil)
					}
					if enableErr != nil {
						t.Fatal(enableErr)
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
		})
	}
}

// A quiet tail can be the end of the recording. Splitting it in two before
// Stop leaves the decoder an isolated fragment of silence.
func TestPieceContractOpenPause(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seconds int
		gaps    [][2]int
		want    int
	}{
		{"still_quiet", 20, [][2]int{{19 * SampleRate, 20 * SampleRate}}, 0},
		{"voice_returned", 21, [][2]int{{19 * SampleRate, 20 * SampleRate}}, 19500},
		{"prefer_closed_gap", 20, [][2]int{{12 * SampleRate, 13 * SampleRate}, {18 * SampleRate, 20 * SampleRate}}, 12500},
		{"at_ceiling", 25, [][2]int{{23 * SampleRate, 25 * SampleRate}}, 23050},
		{"past_ceiling", 26, [][2]int{{23 * SampleRate, 26 * SampleRate}}, 24000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pcm := testPCMBytes(earlyTestPCM(tc.seconds, tc.gaps...))
			cut, ok := earlyPieceCut(pcm)
			if cut != tc.want*32 || ok != (tc.want != 0) {
				t.Fatalf("cut at %d ms, ready=%t, want %d ms", cut/32, ok, tc.want)
			}
		})
	}
}

func TestPieceContractStopDuringOpenPause(t *testing.T) {
	for _, mode := range []string{"early pieces", "segmentation"} {
		t.Run(mode, func(t *testing.T) {
			input := earlyTestPCM(20, [2]int{19 * SampleRate, 20 * SampleRate})
			var calls, events int
			var got []byte
			s := newContinuousSink(t.Context(), func(_ context.Context, pcm []byte) (string, error) {
				calls++
				got = append(got, pcm...)
				return "原句。", nil
			})
			defer s.Close()
			var enableErr error
			if mode == "early pieces" {
				enableErr = s.enableEarlyPieces(func(string, int64, int64) { events++ })
			} else {
				enableErr = s.enableEarlySegmentation(nil)
			}
			if enableErr != nil {
				t.Fatal(enableErr)
			}
			if err := s.TryWrite(input); err != nil {
				t.Fatal(err)
			}
			waitContinuousIdle(t, s)
			before := calls
			if err := s.Drain(t.Context()); err != nil {
				t.Fatal(err)
			}
			text, ok, err := s.Transcript()
			if before != 0 || calls != 1 || events != 0 || !bytes.Equal(got, testPCMBytes(input)) || !ok || err != nil || text != "原句。" {
				t.Fatalf("before stop=%d decodes=%d confirmed=%d samples=%d transcript=%q ok=%t err=%v", before, calls, events, len(got)/2, text, ok, err)
			}
		})
	}
}

// Stop can race a later piece after the first prefix has already escaped.
// Exercise that state separately from the initial handoff. A failed worker
// cannot turn a previously published prefix into a successful final.
func TestPieceContractSecondClaim(t *testing.T) {
	for _, mode := range []string{"success", "failed", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				input := earlyTestPCM(32, [2]int{12 * SampleRate, 13 * SampleRate}, [2]int{25 * SampleRate, 26 * SampleRate})
				tail := []int16{7, -7, 9}
				var calls [][]byte
				var prefixes []string
				release := make(chan struct{})
				request := new(workerRequest)
				failure := errors.New("failed after issue")
				s := newContinuousSink(t.Context(), func(ctx context.Context, p []byte) (string, error) {
					request.issued.Store(true)
					calls = append(calls, bytes.Clone(p))
					switch len(calls) {
					case 1:
						return "一。", nil
					case 2:
						select {
						case <-ctx.Done():
							return "", ctx.Err()
						case <-release:
						}
						if mode == "failed" {
							return "", failure
						}
						return "二。", nil
					default:
						return "尾。", nil
					}
				})
				defer s.Close()
				s.request = request
				if err := s.enableEarlyPieces(func(text string, covered, accepted int64) {
					prefixes = append(prefixes, text)
					if covered != int64(125*SampleRate/10) || accepted != int64(len(input)) {
						t.Errorf("prefix covered=%d accepted=%d", covered, accepted)
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := s.TryWrite(input); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if len(calls) != 2 || len(prefixes) != 1 || prefixes[0] != "一。" {
					t.Fatalf("calls=%d prefixes=%v", len(calls), prefixes)
				}
				if err := s.TryWrite(tail); err != nil {
					t.Fatal(err)
				}
				if mode == "cancelled" {
					if err := s.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					drained := make(chan error, 1)
					go func() { drained <- s.Drain(t.Context()) }()
					synctest.Wait()
					select {
					case <-drained:
						t.Fatal("Drain returned while second piece was held")
					default:
					}
					close(release)
					err := <-drained
					if (mode == "failed" && !errors.Is(err, failure)) || (mode == "success" && err != nil) {
						t.Fatalf("Drain returned %v", err)
					}
				}
				text, final, err := s.Transcript()
				if len(prefixes) != 1 {
					t.Fatalf("escaped after stop: %v", prefixes)
				}
				if mode != "success" {
					if final || text != "" || len(calls) != 2 {
						t.Fatalf("partial result escaped or retried: final=%v text=%q calls=%d", final, text, len(calls))
					}
					return
				}
				want := testPCMBytes(append(input, tail...))
				if len(calls) != 3 || !bytes.Equal(bytes.Join(calls, nil), want) {
					t.Fatalf("lost or duplicated PCM across %d requests", len(calls))
				}
				if !final || err != nil || text != "一。二。尾。" {
					t.Fatalf("final=%v text=%q err=%v", final, text, err)
				}
			})
		})
	}
}
