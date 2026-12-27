package textpolish

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestLivePreviewRecent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   []string
		final string
		calls int32
	}{
		{"repeat", []string{"甲", "甲"}, "甲", 1},
		{"earlier", []string{"甲", "乙", "丙"}, "甲", 3},
		{"evict", []string{"甲", "乙", "丙", "丁"}, "甲", 5},
		{"refresh", []string{"甲", "乙", "丙", "甲", "丁"}, "甲", 4},
		{"digit", []string{"请确认是三点"}, "请确认是五点", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
				wire := decodeTurnsWire(t, r)
				if len(wire.Messages) != 2 {
					t.Error("preview leaked into history")
				}
				writeTurnReply(w, turnCandidate(r, wire)+"。")
			})
			s, err := NewLiveTurns(t.Context(), 3, LiveOptions{Client: c, Authorized: true})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel()
			for _, v := range tc.raw {
				s.Preview(t.Context(), v)
			}
			got, ok := s.Finish(t.Context(), tc.final)
			if !ok || got != tc.final+"。" || n.Load() != tc.calls {
				t.Fatalf("got %q ok=%v calls=%d", got, ok, n.Load())
			}
			s.Preview(t.Context(), "过期")
			if _, ok = s.Finish(t.Context(), tc.final); ok || n.Load() != tc.calls {
				t.Fatal("second use")
			}
		})
	}
}

func TestLivePreviewInFlight(t *testing.T) {
	for _, mode := range []string{"same", "drift", "piece", "revoke", "timeout", "denied"} {
		t.Run(mode, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			grant, revoke := context.WithCancel(ctx)
			defer revoke()
			c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
				wire := decodeTurnsWire(t, r)
				if len(wire.Messages) != 2 {
					t.Error("short text crossed into long conversation")
				}
				text := turnCandidate(r, wire)
				if text == "原文" {
					select {
					case <-entered:
						t.Error("duplicate preview")
						return
					default:
						close(entered)
					}
					select {
					case <-release:
					case <-r.Context().Done():
						return
					case <-ctx.Done():
						return
					}
					if mode == "denied" {
						text = "其他内容"
					}
				}
				writeTurnReply(w, text+"。")
			})
			s, err := NewLiveTurns(grant, 3, LiveOptions{Client: c, Authorized: true, HoldForLong: true})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel()
			admit, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan struct{})
			go func() { defer close(done); s.Preview(admit, "原文") }()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			stop()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("preview blocked Stop")
			}
			raw := "原文"
			want, nwant := "原文。", int32(1)
			switch mode {
			case "drift", "piece":
				raw, want, nwant = "新句", "新句。", 2
				if mode == "piece" {
					offerAt(s, raw, 20, 46)
					s.Preview(ctx, "原文")
				}
			case "revoke":
				revoke()
				want = ""
			case "timeout":
				tail, end := context.WithTimeout(ctx, 30*time.Millisecond)
				defer end()
				if _, ok := s.Finish(tail, raw); ok || n.Load() != 1 || tail.Err() == nil {
					t.Fatal("timeout retried or accepted")
				}
				return
			case "denied":
				want = ""
			}
			if mode == "same" || mode == "denied" {
				go func() {
					for {
						s.mu.Lock()
						joined := s.joined != nil
						s.mu.Unlock()
						if joined {
							close(release)
							return
						}
						select {
						case <-ctx.Done():
							return
						case <-time.After(time.Millisecond):
						}
					}
				}()
			}
			got, ok := s.Finish(ctx, raw)
			if got != want || ok != (want != "") || n.Load() != nwant || ctx.Err() != nil {
				t.Fatalf("got %q ok=%v calls=%d", got, ok, n.Load())
			}
		})
	}
}

func TestLivePreviewRejected(t *testing.T) {
	c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		_ = decodeTurnsWire(t, r)
		writeTurnReply(w, "已丢失原文")
	})
	s, err := NewLiveTurns(t.Context(), 2, LiveOptions{Client: c, Authorized: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	s.Preview(t.Context(), "请保留原文")
	s.Preview(t.Context(), "请保留原文")
	if _, ok := s.Finish(t.Context(), "请保留原文"); ok || n.Load() != 1 {
		t.Fatalf("repeated rejected task: accepted=%t calls=%d", ok, n.Load())
	}
}
