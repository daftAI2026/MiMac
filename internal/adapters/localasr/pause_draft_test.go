// [INPUT] Managed JSON worker, speech and an accepted pause.
// [OUTPUT] Exact proof of final PCM coverage and request-local draft and acoustic prefix use.
// [POS] Local ASR wire contract for the optional in-press preview.
package localasr

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const previewDraftOption = `{"name":"draft","type":"string","required":false,"steers":false,"default":""}`
const previewReady = `{"type":"ready","protocol":3,"defaults":{},"model":{"architecture":"qwen3-asr","size_label":"0.6B","sample_rate":16000,"options":[` + promptOption + `,` + previewDraftOption + `]}}`

func TestPauseDraftWire(t *testing.T) {
	for _, tc := range []struct {
		name, ready, prompt string
		want                bool
	}{
		{"declared", previewReady, "", true},
		{"old worker", promptReady, "", false},
		{"frozen vocabulary", previewReady, "MiMac", false},
		{"steering", strings.Replace(previewReady, `"steers":false`, `"steers":true`, 1), "", false},
		{"undeclared semantics", strings.Replace(previewReady, `"steers":false,`, "", 1), "", false},
		{"duplicate", strings.Replace(previewReady, previewDraftOption, previewDraftOption+","+previewDraftOption, 1), "", false},
		{"unexpected default", strings.Replace(previewReady, `"defaults":{}`, `"defaults":{"draft":"x"}`, 1), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, path := jsonRuntime(t, tc.ready)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for press := 0; press < 2; press++ {
				s, err := r.OpenWithOptions(ctx, path, RequestOptions{Prompt: tc.prompt})
				if err != nil {
					t.Fatal(err)
				}
				pause := append(slices.Repeat([]int16{997}, SampleRate/50), make([]int16, SampleRate/2)...)
				expected := ""
				if press == 0 {
					if err = s.EnableEarlyPieces(func(string, int64, int64) { t.Error("unexpected long piece") }); err != nil {
						t.Fatal(err)
					}
					life, stop := context.WithCancel(ctx)
					defer stop()
					got := make(chan string, 1)
					if err = s.EnablePausePreview(life, func(_ context.Context, text string) { got <- text }); err != nil {
						t.Fatal(err)
					}
					if err = s.TryWrite(pause); err != nil {
						t.Fatal(err)
					}
					select {
					case text := <-got:
						if tc.want {
							expected = text
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					stop()
				} else if err = s.TryWrite(pause); err != nil {
					t.Fatal(err)
				}
				tail := []int16{200, 201, -1}
				if err = s.TryWrite(tail); err != nil {
					t.Fatal(err)
				}
				if err = s.Drain(ctx); err != nil {
					t.Fatal(err)
				}
				text, err := s.FinalText()
				if err != nil {
					t.Fatal(err)
				}
				sum, raw, ok := strings.Cut(text, " ")
				pcm, _ := binary.Append(nil, binary.LittleEndian, append(pause, tail...))
				if !ok || sum != fmt.Sprintf("%x", sha256.Sum256(pcm)) {
					t.Fatal("final PCM changed")
				}
				var msg map[string]any
				if err = json.Unmarshal([]byte(raw), &msg); err != nil {
					t.Fatal(err)
				}
				if draft, has := msg["draft"]; has != (expected != "") || has && draft != expected {
					t.Fatalf("press %d draft present=%t want=%t", press, has, expected != "")
				}
				if tc.prompt != "" && msg["prompt"] != tc.prompt {
					t.Fatal("prompt changed")
				}
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCompletedPauseIsEligibleOnlyForFirstCoveringDecode(t *testing.T) {
	for _, tc := range []struct {
		name           string
		generation     uint64
		samples, prior int
		prompt, want   string
	}{
		{"same prefix", 9, 100, 0, "", "draft"},
		{"extended", 9, 101, 0, "", "draft"},
		{"cut before preview", 9, 99, 0, "", ""},
		{"new worker", 10, 100, 0, "", ""},
		{"later piece", 9, 101, 1, "", ""},
		{"terms", 9, 101, 0, "terms", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := workerRequest{preview: pauseDraft{generation: 9, samples: 100, text: "draft", windowID: "1"}, options: RequestOptions{Prompt: tc.prompt}}
			r.audio.ReceivedSamples = tc.prior
			if got := r.takePreview(tc.generation, tc.samples).text; got != tc.want {
				t.Fatalf("first eligibility %q", got)
			}
			if got := r.takePreview(9, 101).text; got != "" {
				t.Fatal("a later segment reused an earlier preview")
			}
		})
	}
}

// A press may refer only to its own completed preview on this exact worker.
// The fake worker echoes the wire message after the digest of all PCM bytes.
func TestPauseWindowHandoff(t *testing.T) {
	for _, tc := range []struct {
		name, version, prompt string
		want                  bool
	}{
		{"windows without draft", "1", "", true}, {"negotiated", "1", "", true}, {"legacy", "null", "", false}, {"unrecognized", "2", "", false}, {"wrong type", "true", "", false}, {"prompt", "1", "pinned", false}, {"prompt with window", "1", "pinned", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := previewReady
			if tc.name == "windows without draft" {
				base = promptReady
			}
			ready := strings.Replace(base, `"protocol":3`, `"protocol":3,"prefix_windows":`+tc.version, 1)
			rt, path := jsonRuntime(t, ready)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var parent string
			check := func(text string, preview bool) {
				t.Helper()
				_, raw, ok := strings.Cut(text, " ")
				var msg struct {
					ID     string
					Parent string `json:"window_parent"`
					Retain bool   `json:"retain_windows"`
				}
				if !ok || json.Unmarshal([]byte(raw), &msg) != nil || msg.ID == "" {
					t.Fatal("invalid preview receipt")
				}
				if tc.prompt != "" && !preview && !strings.Contains(raw, `"prompt":"pinned"`) {
					t.Fatal("missing final prompt")
				}
				if (tc.prompt != "" || tc.name == "windows without draft") && strings.Contains(raw, `"draft":`) {
					t.Fatal("acoustic support enabled draft")
				}
				if msg.Parent != parent || msg.Retain != (tc.want && preview) {
					t.Fatalf("parent=%q want=%q retain=%t preview=%t", msg.Parent, parent, msg.Retain, preview)
				}
				if tc.want && preview {
					parent = msg.ID
				}
			}
			for press := 0; press < 2; press++ {
				parent = ""
				s, err := rt.OpenWithOptions(ctx, path, RequestOptions{Prompt: tc.prompt})
				if err != nil {
					t.Fatal(err)
				}
				if err := s.EnableEarlyPieces(func(string, int64, int64) { t.Error("unplanned long piece") }); err != nil {
					t.Fatal(err)
				}
				life, stop := context.WithCancel(ctx)
				ch := make(chan string, 1)
				if err := s.EnablePausePreview(life, func(_ context.Context, v string) { ch <- v }); err != nil {
					stop()
					t.Fatal(err)
				}
				p := s.Sink.(*continuousSink).pause
				for i := range 2 {
					voiced := SampleRate / 50
					if i == 0 && tc.name == "prompt with window" {
						voiced = tailWindowSamples
					}
					if err := s.TryWrite(append(slices.Repeat([]int16{900}, voiced), make([]int16, SampleRate/2)...)); err != nil {
						stop()
						t.Fatal(err)
					}
					select {
					case v := <-ch:
						check(v, true)
					case <-ctx.Done():
						stop()
						t.Fatal(ctx.Err())
					}
					for p.busy.Load() && ctx.Err() == nil {
						runtime.Gosched()
					}
				}
				stop()
				if err := s.Drain(ctx); err != nil {
					t.Fatal(err)
				}
				v, err := s.FinalText()
				if err != nil {
					t.Fatal(err)
				}
				check(v, false)
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
