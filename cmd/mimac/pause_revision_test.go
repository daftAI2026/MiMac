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

type pauseTestRecognizer struct {
	*revisionTestRecognizer
	expired bool
	life    context.Context
	offer   func(context.Context, string)
}

func (r *pauseTestRecognizer) EnablePausePreview(ctx context.Context, offer func(context.Context, string)) error {
	r.life, r.offer = ctx, offer
	return nil
}

func (r *pauseTestRecognizer) PausePreviewExpired() bool { return r.expired }

func TestPauseRevision(t *testing.T) {
	const preview = "今天有个好消息。"
	const edited = "今天有个好消息！"
	for _, name := range []string{"match", "drift", "late", "withdraw", "piece", "long_without_piece", "off", "unchanged", "cancel"} {
		t.Run(name, func(t *testing.T) {
			final := preview
			if name == "drift" {
				final = "今天有两个好消息。"
			}
			var count atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := count.Add(1)
				text := final
				if n == 1 && name != "off" {
					text = edited
					if name == "unchanged" {
						text = preview
					}
					if name == "late" {
						close(entered)
						<-release
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"model": "fixed", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": text}, "finish_reason": "stop"}}})
			}))
			defer srv.Close()
			defer close(release)
			client, err := textpolish.NewClient(textpolish.Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "fixed", AllowLoopbackHTTP: true})
			if err != nil {
				t.Fatal(err)
			}
			grant, revoke := context.WithCancel(t.Context())
			defer revoke()
			cfg := &localRevisionConfig{PausePreview: name != "off", grant: grant, options: textpolish.LiveOptions{Client: client, Authorized: true, HoldForLong: true}, tailBudget: time.Second}
			if name == "late" {
				cfg.tailBudget = 80 * time.Millisecond
			}
			sh := &shell{localRevision: cfg}
			p := sh.freezePipeline()
			tok := voicePromptTestToken(t, "pause", 51)
			rec := &pauseTestRecognizer{revisionTestRecognizer: &revisionTestRecognizer{appleRecognizerTestStub: &appleRecognizerTestStub{hostPCMSink: newHostPCMSink(), text: final}}}
			sink := &directRecognitionSink{pipeline: p, token: tok, recognizer: &leasedRecognizer{localRecognizer: rec}, route: &directRecognitionRoute{earlyPieces: true}}
			sink.startRevision(t.Context())
			if sink.revision == nil {
				t.Fatal("no revision")
			}
			defer sink.revision.close()
			if (rec.offer != nil) != (name != "off") {
				t.Fatal("wrong activation")
			}
			done := make(chan struct{})
			if name == "late" {
				go func() { defer close(done); rec.offer(rec.life, preview) }()
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("no request")
				}
			} else if rec.offer != nil {
				rec.offer(rec.life, preview)
			}
			if name == "long_without_piece" {
				rec.expired = true
			}
			if name == "piece" {
				rec.notify(final, 12*16000, 20*16000)
			}
			if name == "withdraw" {
				revoke()
			}
			p.revision.stop()
			if rec.offer != nil {
				if rec.life.Err() == nil {
					t.Fatal("Stop left preview alive")
				}
				rec.offer(rec.life, preview)
			}
			if name == "late" {
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("Stop did not release preview callback")
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if name == "cancel" {
				cancel()
			}
			sink.finishRevision(ctx)
			want, n := final, int32(1)
			if name == "match" {
				want = edited
			}
			if name == "drift" || name == "long_without_piece" || name == "piece" {
				n = 2
			}
			if got := p.revision.choose(tok, final); got != want || count.Load() != n {
				t.Fatalf("got %q calls %d want %q calls %d", got, count.Load(), want, n)
			}
			if p.revision.choose(tok, final) != final {
				t.Fatal("candidate reused twice")
			}
		})
	}
}
