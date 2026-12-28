// [INPUT]: 合成定稿、按序前缀、内存兼容服务与可撤授权状态。
// [OUTPUT]: 停止后入口的增量与尾句预检、逐轮请求、撤销、代次、断流和取消断言。
// [POS]: 云端多轮适配回归；不连接真实服务或读取私人数据。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/privacy"
)

var postStopGrant = TurnAuthorization{
	Phase:                privacy.PhasePostStop,
	Mode:                 ModeAutoCloudExplicit,
	ExplicitlyAuthorized: true,
}

func postStopCloudClient(t *testing.T, policy *privacy.EgressPolicy, stream bool, base http.RoundTripper) *Client {
	t.Helper()
	client, err := NewClient(Config{
		Endpoint: "https://worker.invalid" + route,
		Model:    "fixed",
		Stream:   stream,
		Policy:   func() privacy.EgressPolicy { return *policy },
	})
	if err != nil {
		t.Fatal(err)
	}
	client.cloud.Base = base
	return client
}

func postStopReply(t *testing.T, r *http.Request, stream bool) (*http.Response, error) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.RequestURI() != route || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
	}
	wire := decodeTurnsWire(t, r)
	return postStopResponse(wire, stream)
}

func postStopResponse(wire turnsWire, stream bool) (*http.Response, error) {
	if wire.Stream != stream {
		return nil, errors.New("unexpected stream mode")
	}
	if stream {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"model\":\"fixed\",\"id\":\"incomplete\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"截断\"},\"finish_reason\":\"stop\"}]}\n\n"))}, nil
	}
	if len(wire.Messages) < 2 {
		return nil, errors.New("missing user message")
	}
	var user turnsUser
	if err := json.Unmarshal([]byte(wire.Messages[len(wire.Messages)-1].Content), &user); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply(user.Dictation)))}, nil
}

func postStopOpts(client *Client, generation uint64, current func() uint64, original string, prefixes []string, authorize PostStopAuthorizer) PostStopOptions {
	return PostStopOptions{
		Client: client, Generation: generation, CurrentGeneration: current,
		ReceiverStopped: true, Original: original, Prefixes: prefixes, Authorize: authorize,
	}
}

func TestPolishPostStopSendsOrderedSuffixHistoryAndFreshGrants(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	var requests []turnsWire
	client := postStopCloudClient(t, policy, false, turnTransport(func(r *http.Request) (*http.Response, error) {
		wire := decodeTurnsWire(t, r)
		requests = append(requests, wire)
		return postStopResponse(wire, false)
	}))
	var grants []PostStopTurn
	opts := postStopOpts(client, 51, func() uint64 { return 51 }, "打开文件", []string{"打", "打开", "打开文", "打开文件"}, func(_ context.Context, turn PostStopTurn) (TurnAuthorization, error) {
		grants = append(grants, turn)
		return postStopGrant, nil
	})

	resp, err := PolishPostStop(t.Context(), opts)
	if err != nil || resp.Status != StatusAccepted || resp.Candidate != opts.Original || len(requests) != 4 {
		t.Fatalf("response=%+v requests=%d err=%v", resp, len(requests), err)
	}
	if len(grants) != 5 || grants[4] != (PostStopTurn{Round: 5, Final: true}) {
		t.Fatalf("authorization calls: %+v", grants)
	}
	for i, wire := range requests {
		if len(wire.Messages) != 2*(i+1) || wire.Stream {
			t.Fatalf("request %d has %d messages, stream=%t", i+1, len(wire.Messages), wire.Stream)
		}
		wantDelta := []string{"打", "开", "文", "件"}[i]
		user := decodedTurnUser(t, wire.Messages[len(wire.Messages)-1])
		if user.Dictation != wantDelta {
			t.Fatalf("request %d sent %q, want suffix %q", i+1, user.Dictation, wantDelta)
		}
		var keys map[string]any
		if err := json.Unmarshal([]byte(wire.Messages[len(wire.Messages)-1].Content), &keys); err != nil || len(keys) != 1 || keys["dictation"] == nil {
			t.Fatalf("unexpected user payload: %s, err=%v", wire.Messages[len(wire.Messages)-1].Content, err)
		}
	}
}

func TestPolishPostStopPreflightsBeforeAuthorizationOrTransport(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	var posts, grants atomic.Int32
	client := postStopCloudClient(t, policy, false, turnTransport(func(r *http.Request) (*http.Response, error) {
		posts.Add(1)
		return postStopReply(t, r, false)
	}))
	authorize := func(context.Context, PostStopTurn) (TurnAuthorization, error) {
		grants.Add(1)
		return postStopGrant, nil
	}
	for _, tc := range []struct {
		name string
		edit func(*PostStopOptions)
		want error
	}{
		{"not_stopped", func(o *PostStopOptions) { o.ReceiverStopped = false }, errPostStopNotStopped},
		{"out_of_order_prefix", func(o *PostStopOptions) { o.Prefixes = []string{"打", "打文"} }, errPostStopPrefix},
		{"blank_intermediate_delta", func(o *PostStopOptions) {
			o.Original, o.Prefixes = "打开 文件", []string{"打开", "打开 "}
		}, errPostStopPrefix},
		{"blank_tail", func(o *PostStopOptions) {
			o.Original, o.Prefixes = "打开文件\n", []string{"打开文件"}
		}, errPostStopPrefix},
		{"prefix_not_in_final", func(o *PostStopOptions) { o.Prefixes = []string{"打开", "打开另一"} }, errPostStopPrefix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforePosts, beforeGrants := posts.Load(), grants.Load()
			opts := postStopOpts(client, 52, func() uint64 { return 52 }, "打开文件", []string{"打", "打开"}, authorize)
			tc.edit(&opts)
			resp, err := PolishPostStop(t.Context(), opts)
			wantRejected(t, resp, err)
			if !errors.Is(err, tc.want) || posts.Load() != beforePosts || grants.Load() != beforeGrants {
				t.Fatalf("err=%v posts=%d grants=%d", err, posts.Load()-beforePosts, grants.Load()-beforeGrants)
			}
		})
	}
}

func TestPolishPostStopStopsOnLiveRevocation(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	var posts atomic.Int32
	client := postStopCloudClient(t, policy, false, turnTransport(func(r *http.Request) (*http.Response, error) {
		posts.Add(1)
		return postStopReply(t, r, false)
	}))
	var grants atomic.Int32
	opts := postStopOpts(client, 53, func() uint64 { return 53 }, "甲乙", []string{"甲", "甲乙"}, func(_ context.Context, turn PostStopTurn) (TurnAuthorization, error) {
		grants.Add(1)
		if turn.Round == 2 {
			policy.StrictLocalOnly = true
		}
		return postStopGrant, nil
	})

	resp, err := PolishPostStop(t.Context(), opts)
	wantRejected(t, resp, err)
	if posts.Load() != 1 || grants.Load() != 2 {
		t.Fatalf("posts=%d grants=%d err=%v", posts.Load(), grants.Load(), err)
	}
}

func TestPolishPostStopRechecksGenerationAfterGrantBeforeFinalSend(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	var posts, policyReads atomic.Int32
	var current atomic.Uint64
	current.Store(59)
	client := postStopCloudClient(t, policy, false, turnTransport(func(r *http.Request) (*http.Response, error) {
		posts.Add(1)
		return postStopReply(t, r, false)
	}))
	// Revoke while redeeming the single-use grant, after body preparation.
	client.cloud.Policy = func() privacy.EgressPolicy {
		if policyReads.Add(1) == 3 {
			current.Store(60)
		}
		return *policy
	}
	opts := postStopOpts(client, 59, current.Load, "正文", nil, func(context.Context, PostStopTurn) (TurnAuthorization, error) {
		return postStopGrant, nil
	})

	resp, err := PolishPostStop(t.Context(), opts)
	wantRejected(t, resp, err)
	if !errors.Is(err, errPostStopGeneration) || posts.Load() != 0 || client.Blocked() != 1 || client.Forwarded() != 0 || resp.Candidate != "" {
		t.Fatalf("stale grant reached transport: reads=%d posts=%d response=%+v err=%v", policyReads.Load(), posts.Load(), resp, err)
	}
}

func TestPolishPostStopRejectsStaleGenerationBeforeAndDuringRun(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	var posts, grants atomic.Int32
	var current atomic.Uint64
	current.Store(54)
	client := postStopCloudClient(t, policy, false, turnTransport(func(r *http.Request) (*http.Response, error) {
		posts.Add(1)
		resp, err := postStopReply(t, r, false)
		if posts.Load() == 1 {
			current.Store(55)
		}
		return resp, err
	}))
	authorize := func(context.Context, PostStopTurn) (TurnAuthorization, error) {
		grants.Add(1)
		return postStopGrant, nil
	}
	opts := postStopOpts(client, 54, current.Load, "原文", []string{"原"}, authorize)
	resp, err := PolishPostStop(t.Context(), opts)
	wantRejected(t, resp, err)
	if !errors.Is(err, errPostStopGeneration) || posts.Load() != 1 || grants.Load() != 1 || resp.Candidate != "" {
		t.Fatalf("stale mid-run result=%+v posts=%d grants=%d err=%v", resp, posts.Load(), grants.Load(), err)
	}

	posts.Store(0)
	grants.Store(0)
	opts.CurrentGeneration = func() uint64 { return 56 }
	resp, err = PolishPostStop(t.Context(), opts)
	wantRejected(t, resp, err)
	if !errors.Is(err, errPostStopGeneration) || posts.Load() != 0 || grants.Load() != 0 {
		t.Fatalf("stale preflight result=%+v posts=%d grants=%d err=%v", resp, posts.Load(), grants.Load(), err)
	}
}

func TestPolishPostStopDoesNotRetryTruncatedStream(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	var posts atomic.Int32
	client := postStopCloudClient(t, policy, true, turnTransport(func(r *http.Request) (*http.Response, error) {
		posts.Add(1)
		return postStopReply(t, r, true)
	}))
	var grants atomic.Int32
	opts := postStopOpts(client, 57, func() uint64 { return 57 }, "原稿", nil, func(_ context.Context, turn PostStopTurn) (TurnAuthorization, error) {
		grants.Add(1)
		if !turn.Final || turn.Round != 1 {
			t.Errorf("unexpected turn %+v", turn)
		}
		return postStopGrant, nil
	})

	resp, err := PolishPostStop(t.Context(), opts)
	wantRejected(t, resp, err)
	if posts.Load() != 1 || grants.Load() != 1 || resp.Candidate != "" {
		t.Fatalf("truncated stream was retried or accepted: posts=%d grants=%d resp=%+v err=%v", posts.Load(), grants.Load(), resp, err)
	}
}

func TestPolishPostStopCancellationIsScopedToItsContext(t *testing.T) {
	policy := &privacy.EgressPolicy{AllowCloudTextPolish: true}
	started := make(chan struct{})
	client := postStopCloudClient(t, policy, false, turnTransport(func(r *http.Request) (*http.Response, error) {
		wire := decodeTurnsWire(t, r)
		if turnCandidate(r, wire) == "暂停" {
			close(started)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return postStopResponse(wire, false)
	}))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	firstDone := make(chan error, 1)
	go func() {
		opts := postStopOpts(client, 58, func() uint64 { return 58 }, "暂停", nil, func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
		_, err := PolishPostStop(ctx, opts)
		firstDone <- err
	}()
	<-started
	second := postStopOpts(client, 59, func() uint64 { return 59 }, "继续", nil, func(context.Context, PostStopTurn) (TurnAuthorization, error) { return postStopGrant, nil })
	resp, err := PolishPostStop(t.Context(), second)
	if err != nil || resp.Status != StatusAccepted || resp.Candidate != "继续" {
		t.Fatalf("independent request failed: %+v %v", resp, err)
	}
	cancel()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request err=%v", err)
	}
}

func TestPostStopSnapshotPlan(t *testing.T) {
	for _, tc := range []struct {
		name, raw   string
		snaps, want []string
		bad         bool
	}{
		{"prefix_space", "Please continue.", []string{"Please", "Please ", "Please c"}, []string{"Please", "Please c"}, false},
		{"tail", "打开 文件\n", []string{"打开", "打开 ", "打开 文件"}, []string{"打开"}, false},
		{"all", "打开 文件\n", []string{"打开", "打开 ", "打开 文件", "打开 文件\n"}, []string{"打开"}, false},
		{"leading", "  a b", []string{" ", "  ", "  a", "  a "}, []string{"  a"}, false},
		{"single", "完成。", []string{"完成。"}, nil, false},
		{"rollback_after_space", "a  b", []string{"a", "a  ", "a "}, nil, true},
		{"utf8", "大家好", []string{"大家好"[:4]}, nil, true},
		{"changed", "报价三百", []string{"报价", "报价五"}, nil, true},
		{"duplicate", "hello", []string{"he", "he"}, nil, true},
		{"empty_original", " ", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PlanPostStopPrefixes(tc.raw, tc.snaps)
			if (err != nil) != tc.bad || !slices.Equal(got, tc.want) {
				t.Fatalf("prefixes=%q err=%v", got, err)
			}
		})
	}
}
