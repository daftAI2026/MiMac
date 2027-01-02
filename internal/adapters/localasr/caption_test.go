// [INPUT] Controlled managed recognizers, synthetic PCM and the real preview protocol.
// [OUTPUT] Caption timing, cancellation and authoritative sample isolation.
// [POS] In-press managed Qwen display path.
package localasr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestCaptionBeforePiece(t *testing.T) {
	for _, early := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "early"}[early], func(t *testing.T) {
			r, path, _ := previewFixture(t, "caption")
			rec, err := r.Open(t.Context(), path)
			testutil.NoError(t, err)
			defer rec.Close()
			active, release := context.WithCancel(t.Context())
			defer release()
			rec.BindPiecePlanning(active, true)
			drafts := make(chan [2]string, 4)
			testutil.NoError(t, rec.SetPartialHandler(func(stable, draft string) { drafts <- [2]string{stable, draft} }))
			if early {
				testutil.NoError(t, rec.EnableEarlySegmentation())
			}
			pcm := make([]int16, SampleRate)
			for i := range pcm {
				pcm[i] = 'A'
			}
			for n := 1; n <= 2; n++ {
				testutil.NoError(t, rec.TryWrite(pcm))
				select {
				case got := <-drafts:
					if got != [2]string{"", "A"} {
						t.Fatalf("unexpected partial %#v", got)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("no caption after %d s before the first piece", n)
				}
				if _, final, _ := rec.Transcript(); final || rec.WorkerMetadata().Audio.ReceivedSamples != 0 {
					t.Fatal("preview advanced the authoritative request")
				}
			}
			release()
			testutil.NoError(t, rec.TryWrite([]int16{5, 6, 7}))
			testutil.NoError(t, rec.Drain(t.Context()))
			text, final, err := rec.Transcript()
			if err != nil || !final || text != "A" || rec.WorkerMetadata().Audio.ReceivedSamples != 2*SampleRate+3 || len(drafts) > 0 {
				t.Fatalf("wrong drain %q %t %v %+v", text, final, err, rec.WorkerMetadata())
			}
		})
	}
}

func TestCaptionReleasePreemptsAndDropsLateResponse(t *testing.T) {
	r, path, dir := previewFixture(t, "late")
	rec, err := r.Open(t.Context(), path)
	testutil.NoError(t, err)
	defer rec.Close()
	active, release := context.WithCancel(t.Context())
	defer release()
	rec.BindPiecePlanning(active, true)
	got := make(chan string, 2)
	testutil.NoError(t, rec.SetPartialHandler(func(a, b string) { got <- a + b }))
	pcm := make([]int16, 7*SampleRate)
	pcm[0] = 'F'
	pcm[SampleRate] = 'P' // only the six-second display tail blocks on cancel
	pcm[len(pcm)-1] = 'T'
	testutil.NoError(t, rec.TryWrite(pcm))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	waitPreview(t, ctx, func() bool { _, err := os.Stat(filepath.Join(dir, "entered")); return err == nil })
	release()
	testutil.NoError(t, rec.Drain(ctx))
	text, _, err := rec.Transcript()
	if err != nil || text != "F" || len(got) > 0 || rec.WorkerMetadata().Audio.ReceivedSamples != len(pcm) {
		t.Fatalf("late preview escaped or altered final %q %v", text, err)
	}
}

func TestCaptionColdArrivalAndRevocation(t *testing.T) {
	for _, revoke := range []string{"none", "unsubscribe", "release", "close", "coldRelease", "decoderError"} {
		t.Run(revoke, func(t *testing.T) {
			active, release := context.WithCancel(t.Context())
			defer release()
			c := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "final", nil })
			defer c.Close()
			ready := make(chan struct{})
			started := make(chan int, 1)
			gate := make(chan struct{})
			got := make(chan string, 2)
			p := &captionPreview{ready: ready, decode: func(ctx context.Context, b []byte) (string, error) {
				started <- len(b) / 2
				select {
				case <-ctx.Done():
				case <-gate:
				}
				if revoke == "decoderError" {
					return "", errors.New("preview unavailable")
				}
				return "draft", nil
			}}
			c.caption = p
			c.partial = func(a, b string) { got <- a + b }
			c.planning = active
			pcm := make([]int16, SampleRate)
			pcm[0] = 'S'
			for i := 0; i < 3; i++ {
				testutil.NoError(t, c.TryWrite(pcm))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if revoke == "coldRelease" {
				release()
			}
			close(ready)
			if revoke != "coldRelease" {
				select {
				case count := <-started:
					if count != 3*SampleRate {
						t.Fatalf("cold snapshot=%d", count)
					}
				case <-ctx.Done():
					t.Fatal("no preview")
				}
			}
			switch revoke {
			case "unsubscribe":
				testutil.NoError(t, (&Recognizer{Sink: c}).SetPartialHandler(nil))
			case "release":
				release()
			case "close":
				testutil.NoError(t, c.Close())
			}
			close(gate)
			waitPreview(t, ctx, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return p.cancel == nil })
			if (len(got) == 1) != (revoke == "none") || len(started) != 0 {
				t.Fatalf("unexpected caption count %d, queued=%d", len(got), len(started))
			}
			if revoke != "close" {
				testutil.NoError(t, c.Drain(ctx))
				s, final, e := c.Transcript()
				if e != nil || !final || s != "final" {
					t.Fatal(s, final, e)
				}
			}
		})
	}
}

func TestCaptionCoalescesAndFinishesAcrossQuietBoundary(t *testing.T) {
	c := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "final", nil })
	defer c.Close()
	ready := make(chan struct{})
	close(ready)
	first, resume := make(chan struct{}), make(chan struct{})
	got := make(chan string, 4)
	p := &captionPreview{ready: ready, decode: func(ctx context.Context, b []byte) (string, error) {
		if len(b) == 2*SampleRate {
			close(first)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-resume:
			}
			return "partial", nil
		}
		return "word", nil
	}}
	c.caption = p
	c.partial = func(a, b string) { got <- a + b }
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	pcm := make([]int16, SampleRate)
	pcm[len(pcm)-1] = 'W'
	testutil.NoError(t, c.TryWrite(pcm))
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal("no preview")
	}
	clear(pcm)
	testutil.NoError(t, c.TryWrite(pcm))
	close(resume)
	idle := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return p.cancel == nil }
	waitPreview(t, ctx, idle)
	if len(got) != 2 || <-got != "partial" || <-got != "word" {
		t.Fatal("last quiet snapshot did not complete the word")
	}
	testutil.NoError(t, c.TryWrite(pcm))
	waitPreview(t, ctx, idle)
	if len(got) != 0 {
		t.Fatal("repeated silent work")
	}
}

func TestCaptionWindowAvoidsLeadingHalfWord(t *testing.T) {
	c := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "final", nil })
	defer c.Close()
	ready := make(chan struct{})
	close(ready)
	counts := make(chan int, 1)
	c.caption = &captionPreview{ready: ready, decode: func(_ context.Context, pcm []byte) (string, error) {
		counts <- len(pcm) / 2
		return "second", nil
	}}
	c.partial = func(string, string) {}
	pcm := make([]int16, captionWindow+SampleRate)
	for i := range pcm {
		if i < SampleRate+SampleRate/2 || i >= len(pcm)-SampleRate {
			pcm[i] = 1000
		}
	}
	testutil.NoError(t, c.TryWrite(pcm))
	select {
	case n := <-counts:
		if n > captionWindow-SampleRate/2 || n < captionWindow-2*SampleRate {
			t.Fatalf("preview retained leading half word or lost next phrase: %d samples", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing draft")
	}
	testutil.NoError(t, c.Drain(t.Context()))
	if c.coveredSamples != int64(len(pcm)) {
		t.Fatal("caption cut changed final coverage")
	}
}

func TestCaptionHungAfterCutRecoversOnlySuffix(t *testing.T) {
	rt, path, dir := previewFixture(t, "hung")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	press, release := context.WithCancel(ctx)
	defer release()
	rec, err := rt.Open(ctx, path)
	testutil.NoError(t, err)
	defer rec.Close()
	rec.BindPiecePlanning(press, false)
	testutil.NoError(t, rec.SetPartialHandler(func(string, string) {}))
	data := make([]int16, 61*SampleRate)
	for i := range data {
		data[i] = 0x4141
		if i >= 32*SampleRate && i < 34*SampleRate {
			data[i] = 'A'
		}
	}
	data[55*SampleRate] = 'P'
	testutil.NoError(t, rec.TryWrite(data[:60*SampleRate]))
	c := rec.Sink.(*continuousSink)
	waitTailConsumer(t, c, ctx)
	first := rec.WorkerMetadata()
	if first.Audio.ReceivedSamples == 0 {
		t.Fatal("missing first cut")
	}
	testutil.NoError(t, rec.TryWrite(data[60*SampleRate:]))
	waitPreview(t, ctx, func() bool { _, e := os.Stat(filepath.Join(dir, "entered")); return e == nil })
	release()
	testutil.NoError(t, rec.Drain(ctx))
	final, done, err := rec.Transcript()
	meta := rec.WorkerMetadata()
	if err != nil || !done || strings.Count(final, "A") != 2 || meta.Audio.ReceivedSamples != len(data) || meta.RecoveryFrom != first.Generation {
		t.Fatalf("suffix=%q %v %+v", final, err, meta)
	}
}

func TestCaptionHandsOffAlignedWindowOnly(t *testing.T) {
	for _, tc := range []struct {
		label, prompt string
		want          bool
	}{{"plain", "", true}, {"prompt", "term", false}} {
		t.Run(tc.label, func(t *testing.T) {
			rt, path := jsonRuntime(t, strings.Replace(previewReady, `"protocol":3`, `"protocol":3,"prefix_windows":1`, 1))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			rec, err := rt.OpenWithOptions(ctx, path, RequestOptions{Prompt: tc.prompt})
			testutil.NoError(t, err)
			defer rec.Close()
			testutil.NoError(t, rec.EnableEarlySegmentation())
			var latest string
			testutil.NoError(t, rec.SetPartialHandler(func(_, draft string) {
				if draft != "" {
					latest = draft
				}
			}))
			c := rec.Sink.(*continuousSink)
			fullPrefetch := make(chan struct{}, 1)
			if prefetch := c.prefetch; prefetch != nil {
				c.prefetch = func(ctx context.Context, start int64, pcm []byte) {
					if len(pcm)/2 >= tailWindowSamples {
						select {
						case fullPrefetch <- struct{}{}:
						default:
						}
					}
					prefetch(ctx, start, pcm)
				}
			}
			data := earlyTestPCM(22, [2]int{12 * SampleRate, 13 * SampleRate})
			testutil.NoError(t, rec.TryWrite(data[:20*SampleRate]))
			waitTailConsumer(t, c, ctx)
			for i := 20; i < 22; i++ {
				testutil.NoError(t, rec.TryWrite(data[i*SampleRate:(i+1)*SampleRate]))
				waitPreview(t, ctx, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.caption.cancel == nil && c.running == nil })
			}
			// A new pause qualifies for a full acoustic prefetch by itself.
			// The preceding aligned decode already requested this window.
			quiet := make([]int16, earlyPiecePauseSamples)
			testutil.NoError(t, rec.TryWrite(quiet))
			waitTailConsumer(t, c, ctx)
			if len(fullPrefetch) != 0 {
				t.Fatal("pause duplicated the aligned caption's window request")
			}
			testutil.NoError(t, rec.Drain(ctx))
			got, err := rec.FinalText()
			testutil.NoError(t, err)
			encoded, err := json.Marshal(latest)
			testutil.NoError(t, err)
			if strings.Contains(got, `"draft":`) != tc.want || (tc.want && (latest == "" || !strings.Contains(got, `"draft":`+string(encoded)))) {
				t.Fatalf("aligned caption draft want=%v, wire %q", tc.want, got)
			}
			if tc.prompt != "" && !strings.Contains(got, `"prompt":"term"`) {
				t.Fatal("lost foreground terms", got)
			}
			if !strings.Contains(got, `"window_parent":"3"`) || rec.WorkerMetadata().Audio.ReceivedSamples != len(data)+len(quiet) {
				t.Fatal(got)
			}
		})
	}
}

func TestCaptionDraftBoundToItsWindow(t *testing.T) {
	const start = 12 * SampleRate
	const n = 9 * SampleRate
	for _, tc := range []struct {
		name   string
		change func(*workerRequest)
		want   string
	}{
		{"extended", func(*workerRequest) {}, "candidate"},
		{"next cut", func(r *workerRequest) { r.audio.ReceivedSamples++ }, ""},
		{"shorter final", func(r *workerRequest) { r.preview.samples = n + 4 }, ""},
		{"missing window", func(r *workerRequest) { r.preview.windowID, r.tail.id = "", "" }, ""},
		{"different prefix", func(r *workerRequest) { r.tail.start++ }, ""},
		{"stale draft", func(r *workerRequest) { r.preview.generation++ }, ""},
		{"replaced window", func(r *workerRequest) { r.tail.id = "new" }, ""},
		{"replaced generation", func(r *workerRequest) { r.tail.generation++ }, ""},
		{"prompt", func(r *workerRequest) { r.options.Prompt = "词" }, ""},
		{"native speculation", func(r *workerRequest) { r.tail.shortSamples = shortTailMinSamples }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := workerRequest{preview: pauseDraft{start: start, generation: 7, samples: n, text: "candidate", windowID: "w"}, tail: tailWindow{start: start, generation: 7, id: "w"}}
			r.audio.ReceivedSamples = start
			tc.change(&r)
			if got := r.takePreview(7, n+3).text; got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			if got := r.takePreview(7, n+3).text; got != "" {
				t.Fatal("draft reused twice")
			}
		})
	}
	for _, invalid := range []string{"", string([]byte{0xff}), "a\x00", strings.Repeat("a", maxDraftBytes+1)} {
		if validPreviewDraft(invalid) {
			t.Fatal("invalid draft accepted")
		}
	}
}

// Keep the initial delay relative to the signal, independent of packet size.
// A punctuation-only hypothesis must not flash an empty sentence on screen.
func TestCaptionOnsetAndSecondDecode(t *testing.T) {
	c := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "final", nil })
	defer c.Close()
	ready := make(chan struct{})
	close(ready)
	decoded := make(chan int, 4)
	got := make(chan string, 4)
	c.caption = &captionPreview{ready: ready, decode: func(_ context.Context, b []byte) (string, error) {
		decoded <- len(b) / 2
		if len(b)/2 < SampleRate {
			return "。", nil
		}
		return "完整首句。", nil
	}}
	c.partial = func(_, draft string) { got <- draft }
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	write := func(pcm []int16) {
		t.Helper()
		testutil.NoError(t, c.TryWrite(pcm))
		waitPreview(t, ctx, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.caption.cancel == nil })
	}
	const lead = SampleRate/2 + 3
	write(make([]int16, lead))
	first := make([]int16, 3*SampleRate/10)
	first[0] = 1
	write(first[:len(first)-1])
	if len(decoded) != 0 {
		t.Fatal("preview before the first 300 ms of signal")
	}
	write(first[len(first)-1:])
	if len(decoded) != 1 || <-decoded != lead+len(first) {
		t.Fatal("missing onset preview")
	}
	if len(got) != 0 {
		t.Fatal("punctuation-only draft reached the display")
	}
	more := make([]int16, SampleRate)
	more[0] = 1
	write(more[:len(more)-1])
	if len(decoded) != 0 {
		t.Fatal("more than one refresh per second")
	}
	write(more[len(more)-1:])
	if len(decoded) != 1 || <-decoded != lead+len(first)+len(more) || len(got) != 1 || <-got != "完整首句。" {
		t.Fatal("missing second decode")
	}
}

// A silent interval must not keep a periodic decode loop alive or trigger
// an immediate decode on a few samples from the following utterance.
func TestCaptionSilentIntervalRearmsOnFreshSignal(t *testing.T) {
	c := newContinuousSink(t.Context(), func(context.Context, []byte) (string, error) { return "final", nil })
	defer c.Close()
	ready := make(chan struct{})
	close(ready)
	decoded := make(chan int, 5)
	c.caption = &captionPreview{ready: ready, decode: func(_ context.Context, b []byte) (string, error) {
		decoded <- len(b)
		return "word", nil
	}}
	c.partial = func(string, string) {}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	write := func(pcm []int16) {
		t.Helper()
		testutil.NoError(t, c.TryWrite(pcm))
		waitPreview(t, ctx, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.caption.cancel == nil })
	}
	write(earlyTestPCM(1))
	write(make([]int16, 2*SampleRate))
	write(make([]int16, SampleRate-1))
	write([]int16{1})
	if len(decoded) != 1 {
		t.Fatal("decoded a single sample after silence")
	}
	write(make([]int16, SampleRate-1))
	if len(decoded) != 2 {
		t.Fatal("did not resume on fresh audio")
	}
}
