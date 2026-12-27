// [INPUT]: 合成 ASR 累计前缀、授权标志及内存 HTTP 响应。
// [OUTPUT]: 序列上下文、Final、代次、撤权再授权、断流和请求预算断言。
// [POS]: 多轮整理会话协议回归，不访问外部服务。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/privacy"
)

type turnsWire struct {
	Model    string        `json:"model"`
	N        int           `json:"n"`
	Stream   bool          `json:"stream"`
	Messages []chatMessage `json:"messages"`
}

type turnsUser struct {
	Dictation string   `json:"dictation"`
	Terms     []string `json:"scoped_terms"`
}

var turnAuth = TurnAuthorization{Mode: ModeManualConfirmOnly, ExplicitlyAuthorized: true}

func decodeTurnsWire(t *testing.T, r *http.Request) turnsWire {
	t.Helper()
	var wire turnsWire
	if err := json.UnmarshalRead(r.Body, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Model != "fixed" || wire.N != 1 || len(wire.Messages) == 0 || wire.Messages[0] != (chatMessage{Role: "system", Content: systemPrompt}) {
		t.Fatalf("unexpected request template: %+v", wire)
	}
	return wire
}

func decodedTurnUser(t *testing.T, message chatMessage) turnsUser {
	t.Helper()
	if message.Role != "user" {
		t.Fatalf("want user message, got %+v", message)
	}
	var user turnsUser
	if err := json.Unmarshal([]byte(message.Content), &user); err != nil {
		t.Fatal(err)
	}
	return user
}

func turnCandidate(r *http.Request, wire turnsWire) string {
	if len(wire.Messages) < 2 {
		return ""
	}
	var user turnsUser
	if json.Unmarshal([]byte(wire.Messages[len(wire.Messages)-1].Content), &user) != nil {
		return ""
	}
	return user.Dictation
}

func writeTurnReply(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	io.WriteString(w, reply(text))
}

func TestTurnsWireHistoryAndFinalReuse(t *testing.T) {
	var posts []turnsWire
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		posts = append(posts, wire)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 9)
	if err != nil {
		t.Fatal(err)
	}

	prefix := ""
	for _, piece := range []string{"你", "好", "世", "界"} {
		prefix += piece
		resp, err := turns.Append(t.Context(), 9, prefix, turnAuth)
		if err != nil || resp.Status != StatusAccepted || resp.Candidate != piece {
			t.Fatalf("Append(%q): %+v %v", prefix, resp, err)
		}
	}
	resp, err := turns.Final(t.Context(), 9, prefix, turnAuth)
	if err != nil || resp.Status != StatusAccepted || resp.Candidate != prefix || calls.Load() != 4 {
		t.Fatalf("Final repeated an empty tail or lost output: %+v calls=%d err=%v", resp, calls.Load(), err)
	}
	for i, wire := range posts {
		if len(wire.Messages) != 2*(i+1) || wire.Stream {
			t.Fatalf("request %d has %d messages or unexpected stream", i+1, len(wire.Messages))
		}
		wantDelta := []string{"你", "好", "世", "界"}[i]
		if user := decodedTurnUser(t, wire.Messages[len(wire.Messages)-1]); user.Dictation != wantDelta {
			t.Fatalf("request %d delta = %q, want %q", i+1, user.Dictation, wantDelta)
		}
		for j := 0; j < i; j++ {
			user := decodedTurnUser(t, wire.Messages[1+2*j])
			if user.Dictation != []string{"你", "好", "世", "界"}[j] || wire.Messages[2+2*j].Role != "assistant" || wire.Messages[2+2*j].Content != user.Dictation {
				t.Fatalf("request %d context turn %d mismatched: %+v", i+1, j+1, wire.Messages)
			}
		}
	}
}

func TestTurnsAcceptMoreThanFourRoundsAndKeepEnglishBoundary(t *testing.T) {
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 10)
	if err != nil {
		t.Fatal(err)
	}

	prefix := ""
	for _, piece := range []string{"deploy", " now", " safely", " please", " today", " thanks"} {
		prefix += piece
		if _, err := turns.Append(t.Context(), 10, prefix, turnAuth); err != nil {
			t.Fatalf("round %d rejected: %v", calls.Load()+1, err)
		}
	}
	final, err := turns.Final(t.Context(), 10, prefix, turnAuth)
	if err != nil || final.Candidate != "deploy now safely please today thanks" || calls.Load() != 6 {
		t.Fatalf("rounds=%d final=%+v err=%v", calls.Load(), final, err)
	}
}

func TestTurnsFinalSendsOnlyNewTail(t *testing.T) {
	var last turnsWire
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		last = decodeTurnsWire(t, r)
		writeTurnReply(w, turnCandidate(r, last))
	})
	turns, err := NewTurns(client, 11)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.Append(t.Context(), 11, "早", turnAuth); err != nil {
		t.Fatal(err)
	}
	resp, err := turns.Final(t.Context(), 11, "早上", turnAuth)
	if err != nil || resp.Candidate != "早上" || calls.Load() != 2 {
		t.Fatalf("Final tail: %+v calls=%d err=%v", resp, calls.Load(), err)
	}
	if len(last.Messages) != 4 || decodedTurnUser(t, last.Messages[3]).Dictation != "上" {
		t.Fatalf("Final resent prefix instead of only tail: %+v", last.Messages)
	}
}

func TestTurnsDoNotRepeatPriorScopedTerms(t *testing.T) {
	var second turnsWire
	var seen atomic.Int32
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		if seen.Add(1) == 2 {
			second = wire
		}
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 111)
	if err != nil {
		t.Fatal(err)
	}
	firstAuth := TurnAuthorization{Mode: ModeManualConfirmOnly, ExplicitlyAuthorized: true, ScopedTerms: []string{"MiMac"}}
	if _, err := turns.Append(t.Context(), 111, "MiMac", firstAuth); err != nil {
		t.Fatal(err)
	}
	if _, err := turns.Append(t.Context(), 111, "MiMac 后", turnAuth); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(second.Messages) != 4 {
		t.Fatalf("calls=%d messages=%d", calls.Load(), len(second.Messages))
	}
	var previous map[string]any
	if err := json.Unmarshal([]byte(second.Messages[1].Content), &previous); err != nil {
		t.Fatal(err)
	}
	if _, exists := previous["scoped_terms"]; exists {
		t.Fatalf("prior scoped_terms leaked into round two: %s", second.Messages[1].Content)
	}
	prior := decodedTurnUser(t, second.Messages[1])
	if prior.Dictation != "MiMac" {
		t.Fatalf("prior dictation changed: %+v", prior)
	}
}

func TestTurnsRejectWrongGenerationRollbackAndASRCorrection(t *testing.T) {
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 12)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := turns.Append(t.Context(), 13, "今天", turnAuth)
	wantRejected(t, resp, err)
	if calls.Load() != 0 {
		t.Fatal("wrong generation reached transport")
	}
	if _, err := turns.Append(t.Context(), 12, "今天", turnAuth); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"今", "今早"} {
		resp, err := turns.Append(t.Context(), 12, next, turnAuth)
		wantRejected(t, resp, err)
		if !errors.Is(err, errTurnsPrefix) || calls.Load() != 1 {
			t.Fatalf("rollback/correction %q: calls=%d err=%v", next, calls.Load(), err)
		}
	}
	resp, err = turns.Final(t.Context(), 12, "今早上", turnAuth)
	wantRejected(t, resp, err)
	if !errors.Is(err, errTurnsPrefix) || calls.Load() != 1 {
		t.Fatalf("mismatched Final: calls=%d err=%v", calls.Load(), err)
	}
}

func TestTurnsRecheckFinalAuthorization(t *testing.T) {
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 13)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.Append(t.Context(), 13, "候选", turnAuth); err != nil {
		t.Fatal(err)
	}
	revoked := TurnAuthorization{Mode: ModeManualConfirmOnly}
	resp, err := turns.Final(t.Context(), 13, "候选", revoked)
	wantRejected(t, resp, err)
	if !errors.Is(err, errUnauthorized) || calls.Load() != 1 {
		t.Fatalf("revoked Final: calls=%d err=%v", calls.Load(), err)
	}
	resp, err = turns.Final(t.Context(), 13, "候选", turnAuth)
	wantRejected(t, resp, err)
	if !errors.Is(err, errTurnsClosed) || calls.Load() != 1 {
		t.Fatalf("revoked candidate remained available: calls=%d err=%v", calls.Load(), err)
	}
}

func TestTurnsRejectUnauthorizedRoundBeforeTransport(t *testing.T) {
	client, calls := fixture(t, false, func(http.ResponseWriter, *http.Request) { t.Error("unauthorized turn reached transport") })
	turns, err := NewTurns(client, 14)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := turns.Append(t.Context(), 14, "禁止发送", TurnAuthorization{Mode: ModeManualConfirmOnly})
	wantRejected(t, resp, err)
	if !errors.Is(err, errUnauthorized) || calls.Load() != 0 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}

func TestTurnsRejectsTruncatedStreamWithoutCandidate(t *testing.T) {
	client, calls := fixture(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		io.WriteString(w, `data: {"model":"fixed","id":"turn-1","choices":[{"index":0,"delta":{"role":"assistant","content":"草稿"},"finish_reason":"stop"}]}`+"\n")
	})
	turns, err := NewTurns(client, 15)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := turns.Append(t.Context(), 15, "原稿", turnAuth)
	wantRejected(t, resp, err)
	if calls.Load() != 1 || resp.Candidate != "" || resp.Status != StatusFailed {
		t.Fatalf("truncated stream returned candidate: calls=%d resp=%+v err=%v", calls.Load(), resp, err)
	}
}

func TestTurnsCancelDropsLateResponse(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		close(started)
		<-release
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 16)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		resp Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := turns.Append(t.Context(), 16, "迟到", turnAuth)
		done <- result{resp: resp, err: err}
	}()
	<-started
	turns.Cancel()
	close(release)
	got := <-done
	wantRejected(t, got.resp, got.err)
	if calls.Load() != 1 || got.resp.Candidate != "" {
		t.Fatalf("cancel accepted a late response: calls=%d resp=%+v err=%v", calls.Load(), got.resp, got.err)
	}
}

func TestTurnsStopsAtExistingRequestBodyBudget(t *testing.T) {
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 17)
	if err != nil {
		t.Fatal(err)
	}

	failedAt := 0
	var acceptedPrefix string
	for i := 1; i <= maxTextRunes; i++ {
		prefix := strings.Repeat("字", i)
		resp, err := turns.Append(t.Context(), 17, prefix, turnAuth)
		if err != nil {
			failedAt = i
			if resp.Candidate != "" || calls.Load() != int32(i-1) {
				t.Fatalf("budget failure sent or returned a candidate: at=%d calls=%d resp=%+v err=%v", i, calls.Load(), resp, err)
			}
			break
		}
		acceptedPrefix = prefix
	}
	if failedAt <= 5 || failedAt > maxTextRunes {
		t.Fatalf("expected a serialized context budget failure after 5+ successful rounds, failedAt=%d calls=%d", failedAt, calls.Load())
	}
	if candidateCalls := calls.Load(); candidateCalls != int32(failedAt-1) {
		t.Fatalf("unexpected transport count %d at budget edge %d", candidateCalls, failedAt)
	}
	if acceptedPrefix == "" {
		t.Fatalf("no prefix accepted before budget edge %d", failedAt)
	}
	final, err := turns.Final(t.Context(), 17, acceptedPrefix, turnAuth)
	if err != nil || final.Candidate != acceptedPrefix || calls.Load() != int32(failedAt-1) {
		t.Fatalf("budget failure corrupted prior candidate: calls=%d final=%+v err=%v", calls.Load(), final, err)
	}
}

func TestTurnsFinalTailAuthorizationIsPerRequest(t *testing.T) {
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 18)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.Append(t.Context(), 18, "已定", turnAuth); err != nil {
		t.Fatal(err)
	}
	revoked := TurnAuthorization{Mode: ModeManualConfirmOnly}
	resp, err := turns.Final(t.Context(), 18, "已定稿", revoked)
	wantRejected(t, resp, err)
	if !errors.Is(err, errUnauthorized) || calls.Load() != 1 {
		t.Fatalf("unauthorized final tail: calls=%d err=%v", calls.Load(), err)
	}
	resp, err = turns.Final(t.Context(), 18, "已定稿", turnAuth)
	wantRejected(t, resp, err)
	if !errors.Is(err, errTurnsClosed) || calls.Load() != 1 {
		t.Fatalf("revoked final tail retained a candidate: calls=%d err=%v", calls.Load(), err)
	}
}

func TestTurnsManyRoundsDoNotUseFixedRoundLimit(t *testing.T) {
	var completed atomic.Int32
	client, calls := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		wire := decodeTurnsWire(t, r)
		completed.Add(1)
		writeTurnReply(w, turnCandidate(r, wire))
	})
	turns, err := NewTurns(client, 19)
	if err != nil {
		t.Fatal(err)
	}
	prefix := ""
	for i := 1; i <= 8; i++ {
		prefix += "甲"
		if _, err := turns.Append(t.Context(), 19, prefix, turnAuth); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
	}
	resp, err := turns.Final(t.Context(), 19, prefix, turnAuth)
	if err != nil || calls.Load() != 8 || completed.Load() != 8 || resp.Candidate != prefix {
		t.Fatalf("rounds=%d completed=%d resp=%+v err=%v", calls.Load(), completed.Load(), resp, err)
	}
}

func TestTurnsContextCancellationBeforeRequest(t *testing.T) {
	client, calls := fixture(t, false, func(http.ResponseWriter, *http.Request) { t.Error("canceled request reached transport") })
	turns, err := NewTurns(client, 20)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	resp, err := turns.Append(ctx, 20, "不发", turnAuth)
	wantRejected(t, resp, err)
	if !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}

type turnTransport func(*http.Request) (*http.Response, error)

func (f turnTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestTurnsNoImplicitPostStop(t *testing.T) {
	p := privacy.EgressPolicy{AllowCloudTextPolish: true}
	c, err := NewClient(Config{Endpoint: "https://worker.invalid" + route, Model: "fixed", Policy: func() privacy.EgressPolicy { return p }})
	if err != nil {
		t.Fatal(err)
	}
	var hits int
	c.cloud.Base = turnTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply("你好")))}, nil
	})
	auth := TurnAuthorization{Mode: ModeAutoCloudExplicit, ExplicitlyAuthorized: true}
	turns, err := NewTurns(c, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.Append(t.Context(), 1, "你好", auth); err == nil || hits != 0 {
		t.Fatalf("no phase on recording, err=%v requests=%d", err, hits)
	}

	auth.Phase = privacy.PhasePreStop
	if _, err := turns.Append(t.Context(), 1, "你好", auth); err == nil || hits != 0 {
		t.Fatal("pre-stop request")
	}
	auth.Phase = privacy.PhasePostStop
	if _, err := turns.Append(t.Context(), 1, "你好", auth); err != nil || hits != 1 {
		t.Fatalf("post-stop %v hits=%d", err, hits)
	}
	p.StrictLocalOnly = true
	if out, err := turns.Final(t.Context(), 1, "你好", auth); err == nil || out.Candidate != "" || hits != 1 {
		t.Fatal("cached text survived revocation")
	}
}

// Regranting consent may start a new conversation. It must never authorize a
// previous transaction's assistant messages or cached final candidate.
func TestTurnsRevocationEndsExistingConversation(t *testing.T) {
	for _, kind := range []string{"explicit", "strict", "same_prefix", "transport", "late"} {
		t.Run(kind, func(t *testing.T) {
			p := privacy.EgressPolicy{AllowCloudTextPolish: true}
			c, err := NewClient(Config{Endpoint: "https://worker.invalid" + route, Model: "fixed", Policy: func() privacy.EgressPolicy { return p }})
			if err != nil {
				t.Fatal(err)
			}
			hits := 0
			c.cloud.Base = turnTransport(func(r *http.Request) (*http.Response, error) {
				hits++
				wire := decodeTurnsWire(t, r)
				if hits == 2 && kind == "late" {
					p.StrictLocalOnly = true
				}
				if hits == 2 && kind == "transport" {
					return nil, privacy.ErrEgressDenied
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply(turnCandidate(r, wire))))}, nil
			})
			grant := TurnAuthorization{Phase: privacy.PhasePostStop, Mode: ModeAutoCloudExplicit, ExplicitlyAuthorized: true}
			turns, err := NewTurns(c, 19)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := turns.Append(t.Context(), 19, "原段", grant); err != nil || hits != 1 {
				t.Fatalf("first round %v hits=%d", err, hits)
			}
			next, revoked := "原段尾句", grant
			allowedHits := 1
			switch kind {
			case "explicit":
				revoked.ExplicitlyAuthorized = false
			case "strict":
				p.StrictLocalOnly = true
			case "same_prefix":
				next = "原段"
				p.AllowCloudTextPolish = false
			case "late", "transport":
				allowedHits = 2
			}
			got, err := turns.Append(t.Context(), 19, next, revoked)
			if err == nil || got.Candidate != "" || hits != allowedHits {
				t.Fatalf("denied %s: err=%v hits=%d", kind, err, hits)
			}
			p = privacy.EgressPolicy{AllowCloudTextPolish: true}
			got, err = turns.Final(t.Context(), 19, "原段", grant)
			if !errors.Is(err, errTurnsClosed) || got.Candidate != "" || hits != allowedHits {
				t.Fatalf("old conversation after regrant: candidate=%t err=%v hits=%d", got.Candidate != "", err, hits)
			}
			fresh, err := NewTurns(c, 20)
			if err != nil {
				t.Fatal(err)
			}
			if out, err := fresh.Final(t.Context(), 20, "新段", grant); err != nil || out.Candidate != "新段" || hits != allowedHits+1 {
				t.Fatalf("fresh generation: err=%v hits=%d", err, hits)
			}
		})
	}
}
