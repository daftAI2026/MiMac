package textpolish

import (
	"net/http"
	"testing"
)

func TestLiveRejectedPiece(t *testing.T) {
	const first = "三点半开会。"
	const twice = "窗边有一盆花。窗边有一盆花。"
	const tail = "请把灯关上。"
	for _, mode := range []string{"repeat", "tail", "protocol", "prefix"} {
		t.Run(mode, func(t *testing.T) {
			c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
				wire := decodeTurnsWire(t, r)
				switch raw := turnCandidate(r, wire); raw {
				case first:
					writeTurnReply(w, "三点半开会！")
				case twice:
					if mode == "protocol" {
						http.Error(w, "unavailable", 503)
						return
					}
					writeTurnReply(w, "窗边有一盆花。")
				case tail:
					if len(wire.Messages) != 6 || wire.Messages[4].Role != "assistant" || wire.Messages[4].Content != twice {
						t.Error("lost original or propagated invalid model answer")
					}
					writeTurnReply(w, "请把灯关上！")
				default:
					t.Errorf("unexpected request %q", raw)
				}
			})
			s, err := NewLiveTurns(t.Context(), 7, LiveOptions{Client: c, Authorized: true})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel()
			offerAt(s, first, 20, 46)
			raw, want := first+twice, "三点半开会！"+twice
			if mode != "tail" {
				offerAt(s, raw, 30, 52)
				raw += tail
				want += "请把灯关上！"
			}
			if mode == "prefix" {
				raw = tail
			}
			got, ok := s.Finish(t.Context(), raw)
			switch mode {
			case "prefix", "protocol":
				if ok || got != "" || n.Load() > 2 {
					t.Fatal("unsafe recovery", got, n.Load())
				}
			default:
				if !ok || got != want {
					t.Fatalf("candidate=%q calls=%d", got, n.Load())
				}
			}
		})
	}
}

func TestLivePieceCannotRecoverSensitiveChanges(t *testing.T) {
	for _, tc := range []struct{ name, raw, bad string }{
		{"number", "时间是 9 点。", "时间是 8 点。"},
		{"negation", "请不要提交。", "请提交。"},
		{"question", "确定了。", "确定了？"},
		{"code", "请运行 test()。", "请运行 send()。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
				_ = decodeTurnsWire(t, r)
				writeTurnReply(w, tc.bad)
			})
			s, err := NewLiveTurns(t.Context(), 7, LiveOptions{Client: c, Authorized: true})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel()
			offerAt(s, tc.raw, 20, 46)
			if got, ok := s.Finish(t.Context(), tc.raw+"下一句。"); ok || got != "" || n.Load() != 1 {
				t.Fatalf("accepted=%v calls=%d", ok, n.Load())
			}
		})
	}
}
