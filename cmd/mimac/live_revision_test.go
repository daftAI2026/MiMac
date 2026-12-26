package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/textpolish"
)

type revisionTestRecognizer struct {
	*appleRecognizerTestStub
	notify func(string, int64, int64)
}

func (r *revisionTestRecognizer) EnableEarlyPieces(fn func(string, int64, int64)) error {
	r.notify = fn
	return nil
}

func TestLiveRevisionPress(t *testing.T) {
	const raw = "今天有个好消息。"
	const edit = "今天有个好消息！"
	for _, name := range []string{"ok", "timeout", "disabled", "withdraw", "stale", "wrong_final", "wrong_token", "post_stop", "unmanaged"} {
		t.Run(name, func(t *testing.T) {
			token := voicePromptTestToken(t, "revision", 17)
			other := voicePromptTestToken(t, "other", 18)
			var calls atomic.Int32
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if name == "timeout" {
					<-release
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"model": "fixed", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": edit}, "finish_reason": "stop"}}})
			}))
			defer srv.Close()
			defer close(release)
			client, err := textpolish.NewClient(textpolish.Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "fixed", AllowLoopbackHTTP: true})
			if err != nil {
				t.Fatal(err)
			}
			grant, revoke := context.WithCancel(t.Context())
			defer revoke()
			cfg := &localRevisionConfig{grant: grant, options: textpolish.LiveOptions{Client: client, Authorized: name != "disabled", HoldForLong: true}, tailBudget: time.Second}
			if name == "timeout" {
				cfg.tailBudget = 40 * time.Millisecond
			}
			sh := &shell{localRevision: cfg}
			p := sh.freezePipeline()
			cfg.options.Authorized = false // Changing the settings object cannot rewrite a frozen press.
			rec := &revisionTestRecognizer{appleRecognizerTestStub: &appleRecognizerTestStub{hostPCMSink: newHostPCMSink(), text: raw}}
			sink := &directRecognitionSink{pipeline: p, token: token, recognizer: &leasedRecognizer{localRecognizer: rec}, route: &directRecognitionRoute{earlyPieces: name != "unmanaged"}}
			sink.startRevision(t.Context())
			if name == "disabled" || name == "unmanaged" {
				if rec.notify != nil || sink.revision != nil || calls.Load() != 0 {
					t.Fatal("unexpected experiment")
				}
				return
			}
			if sink.revision == nil || rec.notify == nil {
				t.Fatal("missing live route")
			}
			defer sink.revision.close()
			if name == "withdraw" {
				revoke()
			}
			if name == "post_stop" {
				p.revision.stopped.Store(true)
				rec.notify("不能接受的迟到内容", 320000, 800000)
			} else {
				rec.notify(raw, 240000, 320000)
			}
			sink.finishRevision(t.Context())
			if name == "stale" {
				revoke()
			}
			want, check := raw, raw
			switch name {
			case "ok", "post_stop":
				want = edit
			case "wrong_final":
				check = "改变了原句。"
				want = check
			case "wrong_token":
				token = other
			case "withdraw":
				if calls.Load() != 0 {
					t.Fatal("revoked before request")
				}
			}
			if actual := p.revision.choose(token, check); actual != want {
				t.Fatalf("got %q want %q", actual, want)
			}
			if p.revision.choose(sink.token, raw) != raw {
				t.Fatal("double claim")
			}
			if calls.Load() > 1 {
				t.Fatal("replayed request")
			}
		})
	}
}
