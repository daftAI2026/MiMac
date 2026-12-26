package textpolish

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func offerAt(s *LiveTurns, text string, covered, accepted int) {
	s.Offer(text, time.Duration(covered)*time.Second, time.Duration(accepted)*time.Second)
}

func TestLiveTurnsDuringRecording(t *testing.T) {
	parts := []string{"这次会议第一段。", "这次会议第二段。", "这次会议第三段。", "接下来是最后一句。"}
	seen := make(chan turnsWire, 8)
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		seen <- wire
		writeTurnReply(w, strings.ReplaceAll(turnCandidate(r, wire), "。", "！"))
	})
	s, err := NewLiveTurns(t.Context(), 4, LiveOptions{Client: client, Authorized: true, HoldForLong: true, CarrySentence: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	prefix := ""
	for i, at := range []int{20, 35, 46} {
		if i == 2 && calls.Load() != 0 {
			t.Fatal("posted held text")
		}
		prefix += parts[i]
		offerAt(s, prefix, 15*(i+1), at)
	}
	check := func(i int) {
		t.Helper()
		select {
		case wire := <-seen:
			if len(wire.Messages) != 2*i+2 {
				t.Fatal("lost conversation")
			}
			for j := 0; j <= i; j++ {
				if decodedTurnUser(t, wire.Messages[2*j+1]).Dictation != parts[j] {
					t.Fatal("lost delta")
				}
				if j < i && wire.Messages[2*j+2] != (chatMessage{"assistant", strings.ReplaceAll(parts[j], "。", "！")}) {
					t.Fatal("lost edit")
				}
			}
			t.Logf("round=%d messages=%d", i+1, len(wire.Messages))
		case <-time.After(2 * time.Second):
			t.Fatal("missing request")
		}
	}
	for i := 0; i < 3; i++ {
		check(i)
	}
	raw := prefix + parts[3]
	got, ok := s.Finish(t.Context(), raw)
	if !ok || got != strings.ReplaceAll(raw, "。", "！") {
		t.Fatalf("rejected or lost final %q", got)
	}
	check(3)
	if _, ok := s.Finish(t.Context(), raw); ok || calls.Load() != 4 {
		t.Fatal("double final")
	}
	t.Log("pre41_posts=0 before_stop_posts=3 tail_posts=1")
}

func TestLiveTurnsBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		pieces   []string
		final    string
		held, ok bool
		want     []string
	}{
		{"silent", []string{"", "后文。"}, "后文。", false, true, []string{"后文。"}},
		{"short", []string{"今天。", "今天。下雨。"}, "今天。下雨。去吧。", true, true, []string{"今天。下雨。去吧。"}},
		{"carry", []string{"今天。请给", "今天。请给小周。还有"}, "今天。请给小周。还有明天。", false, true, []string{"今天。", "请给小周。", "还有明天。"}},
		{"exact", []string{"真的。", "真的。真的。"}, "真的。真的。", false, true, []string{"真的。", "真的。"}},
		{"allTail", []string{"送到", "送到周"}, "送到周五。", false, true, []string{"送到周五。"}},
		{"correction", []string{"周一。"}, "周二。", true, false, nil},
		{"rollback", []string{"周一。", "周"}, "周。", true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(chan string, 10)
			c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
				wire := decodeTurnsWire(t, r)
				text := turnCandidate(r, wire)
				seen <- text
				writeTurnReply(w, text)
			})
			s, err := NewLiveTurns(t.Context(), 5, LiveOptions{Client: c, Authorized: true, HoldForLong: tc.held, CarrySentence: true})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel()
			for i, piece := range tc.pieces {
				offerAt(s, piece, 15*(i+1), 20+15*i)
			}
			got, ok := s.Finish(t.Context(), tc.final)
			if ok != tc.ok || ok && got != tc.final || !ok && got != "" || int(n.Load()) != len(tc.want) {
				t.Fatalf("ok=%t got=%q calls=%d", ok, got, n.Load())
			}
			for _, piece := range tc.want {
				if <-seen != piece {
					t.Fatal("incorrect suffix")
				}
			}
		})
	}
}

func TestLiveTurnsConsentAndCoverage(t *testing.T) {
	c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	remote, err := NewClient(Config{Endpoint: "https://example.com/v1/chat/completions", Model: "fixed"})
	if err != nil {
		t.Fatal(err)
	}
	for _, options := range []LiveOptions{{Client: c}, {Client: remote, Authorized: true}} {
		if s, err := NewLiveTurns(t.Context(), 1, options); err == nil || s != nil {
			t.Fatal("invalid grant")
		}
	}
	for _, pair := range [][2]int{{10, 20}, {11, 10}, {12, 19}} {
		s, _ := NewLiveTurns(t.Context(), 1, LiveOptions{Client: c, Authorized: true, HoldForLong: true})
		offerAt(s, "甲", 10, 20)
		offerAt(s, "甲乙", pair[0], pair[1])
		if _, ok := s.Finish(t.Context(), "甲乙"); ok {
			t.Fatal("invalid coverage")
		}
		s.Cancel()
	}
	if n.Load() != 0 {
		t.Fatal("request on rejected coverage")
	}
}

func TestLiveTurnsCancelSlowModel(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		close(started)
		<-release
		writeTurnReply(w, turnCandidate(r, wire))
	})
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, err := NewLiveTurns(ctx, 1, LiveOptions{Client: c, Authorized: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	offerAt(s, "第一句。", 14, 20)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("missing first")
	}
	offerAt(s, "第一句。第二句。", 28, 36)
	cancel()
	if got, ok := s.Finish(t.Context(), "第一句。第二句。"); ok || got != "" || n.Load() != 1 {
		t.Fatal("late result")
	}
}

// 80 fifteen-second pieces and 1,820 runes of synthetic input. A whole
// conversation is not a single generation or an individual ASR piece.
func TestLiveTurnsTwentyMinutes(t *testing.T) {
	var high atomic.Int64
	var round atomic.Int64
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		high.Store(max(high.Load(), r.ContentLength))
		wire := decodeTurnsWire(t, r)
		index := int(round.Add(1))
		if len(wire.Messages) != 2*index {
			t.Error("invalid layout")
		}
		writeTurnReply(w, turnCandidate(r, wire))
	})
	s, err := NewLiveTurns(t.Context(), 7, LiveOptions{Client: client, Authorized: true, HoldForLong: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	text := ""
	for i := 1; i <= 80; i++ {
		text += strings.Repeat("甲", 21+i%2) + "。"
		if i <= 20 {
			text += "乙"
		}
		if i < 80 {
			offerAt(s, text, 15*i, 15*i+5)
		}
	}
	got, ok := s.Finish(t.Context(), text)
	if !ok || got != text || calls.Load() != 80 {
		t.Fatalf("length=%d accepted=%t rounds=%d", len([]rune(text)), ok, calls.Load())
	}
	t.Logf("length=%d calls=%d largest_body=%d", len([]rune(got)), calls.Load(), high.Load())
}

func TestLiveTurnStillChecksEachDelta(t *testing.T) {
	c, n := fixture(t, false, func(http.ResponseWriter, *http.Request) { t.Error("oversized delta sent") })
	s, err := NewLiveTurns(t.Context(), 7, LiveOptions{Client: c, Authorized: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	raw := strings.Repeat("声", maxTextRunes+1)
	offerAt(s, raw, 15, 20)
	if got, ok := s.Finish(t.Context(), raw); got != "" || ok || n.Load() != 0 {
		t.Fatal("per-turn limit bypassed")
	}
}

func TestLiveTurnsRejectsChangedNumber(t *testing.T) {
	c, n := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		_ = decodeTurnsWire(t, r)
		writeTurnReply(w, "今晚 8 点。")
	})
	s, err := NewLiveTurns(t.Context(), 2, LiveOptions{Client: c, Authorized: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	offerAt(s, "今晚 9 点。", 15, 20)
	if got, ok := s.Finish(t.Context(), "今晚 9 点。带上文件。"); got != "" || ok || n.Load() != 1 {
		t.Fatal("unsafe response or retry")
	}
}
