// [INPUT] Managed JSON worker, speech and an accepted pause.
// [OUTPUT] Exact proof of final PCM coverage and request-local draft use.
// [POS] Local ASR wire contract for the optional in-press preview.
package localasr

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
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
			r := workerRequest{preview: pauseDraft{9, 100, "draft"}, options: RequestOptions{Prompt: tc.prompt}}
			r.audio.ReceivedSamples = tc.prior
			if got := r.takeDraft(tc.generation, tc.samples); got != tc.want {
				t.Fatalf("first eligibility %q", got)
			}
			if got := r.takeDraft(9, 101); got != "" {
				t.Fatal("a later segment reused an earlier preview")
			}
		})
	}
}
