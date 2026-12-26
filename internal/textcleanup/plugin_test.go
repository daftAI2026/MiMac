// [INPUT] Warm, cold, failing, delayed and adversarial local test doubles.
// [OUTPUT] Language, rollback, deadline, safety and concurrent invocation assertions.
// [POS] Tier-1 contract tests without external helpers.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type stubTagger struct {
	cold          bool
	probes, calls atomic.Int32
	tag           func(context.Context, string) ([]Deletion, error)
}

func (p *stubTagger) IsWarm() bool {
	p.probes.Add(1)
	return !p.cold
}

func (p *stubTagger) Tag(ctx context.Context, text string) ([]Deletion, error) {
	p.calls.Add(1)
	if p.tag == nil {
		return nil, nil
	}
	return p.tag(ctx, text)
}

func englishRequest(s string) Request {
	r := rules(s)
	r.Language = "en-US"
	r.Policy.EnglishTagger = true
	return r
}

// Exclude race instrumentation and scheduler pauses from the production budget.
func invoke(t *testing.T, r Request, p TaggerPlugin) (out Result) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { out = ProcessWithPlugin(t.Context(), r, p) })
	return out
}

func TestLanguageAndPolicyGate(t *testing.T) {
	for _, tc := range []struct{ lang, text string }{
		{"zh", "node js"}, {"auto", "node js"}, {"", "node js"}, {"eng", "node js"}, {"en-", "node js"}, {"en-中文", "node js"},
		{"en", "node js 中文"}, {"en-US", "APIかな"}, {"en", "go 한글"}, {"en", "go カナ"}, {"en", "go ｶﾅ"}, {"en", "go ㄓ"}, {"en", "go。"},
	} {
		t.Run(tc.lang+"_"+tc.text, func(t *testing.T) {
			r := englishRequest(tc.text)
			r.Language = tc.lang
			p := &stubTagger{}
			out := invoke(t, r, p)
			if p.probes.Load() != 0 || p.calls.Load() != 0 || out.Text != Process(r).Text {
				t.Fatal(out)
			}
		})
	}
	for _, policy := range []Policy{{}, {EnglishTagger: true}, {Enabled: true}, {Enabled: true, EnglishTagger: true}} {
		r := englishRequest("node js")
		r.Policy = policy
		if policy.Enabled && policy.EnglishTagger {
			r.RawText = " \t "
		}
		p := &stubTagger{}
		got := invoke(t, r, p)
		if p.probes.Load() != 0 || got.Text != Process(r).Text {
			t.Fatal(got)
		}
	}
}

func TestWarmEnglish(t *testing.T) {
	for _, lang := range []string{"en", "en-US", "EN-gb"} {
		t.Run(lang, func(t *testing.T) {
			p := &stubTagger{tag: func(ctx context.Context, s string) ([]Deletion, error) {
				if _, ok := ctx.Deadline(); !ok || s != "We can um ship tomorrow" {
					return nil, errors.New("bad input")
				}
				return []Deletion{{7, 9}}, nil
			}}
			r := englishRequest("We can um ship tomorrow")
			r.Language = lang
			out := invoke(t, r, p)
			if out.Text != "We can ship tomorrow" || !out.Changed || out.Status != StatusCleaned || !slices.Equal(out.AppliedSteps, []string{"tagger"}) || p.calls.Load() != 1 {
				t.Fatal(out)
			}
		})
	}
	r := englishRequest("node js")
	p := &stubTagger{tag: func(_ context.Context, s string) ([]Deletion, error) {
		if s != "Node.js" {
			return nil, errors.New("tagger missed rule candidate")
		}
		return nil, nil
	}}
	if got := invoke(t, r, p); got.Text != "Node.js" || got.Status != StatusCleaned {
		t.Fatal(got)
	}
}

func assertRollback(t *testing.T, r Request, out Result, want Status) {
	t.Helper()
	if out.Status != want || out.Text != r.RawText || out.Changed || len(out.AppliedSteps) != 0 || len(out.Suggestions) != 0 || out.FallbackReason == "" {
		t.Fatalf("want %s, got %+v", want, out)
	}
}

func TestPluginFailure(t *testing.T) {
	r := englishRequest(" node js Cloud Code \n")
	cold := &stubTagger{cold: true}
	assertRollback(t, r, invoke(t, r, nil), StatusBypassed)
	assertRollback(t, r, invoke(t, r, cold), StatusBypassed)
	if cold.calls.Load() != 0 || cold.probes.Load() != 1 {
		t.Fatal("cold invocation")
	}
	for _, tc := range []struct {
		name   string
		err    error
		status Status
	}{
		{"panic", nil, StatusErrorFallback},
		{"fault", errors.New("sensitive text"), StatusErrorFallback},
		{"expired", context.DeadlineExceeded, StatusTimeoutFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &stubTagger{tag: func(context.Context, string) ([]Deletion, error) {
				if tc.err == nil {
					panic("fault")
				}
				return nil, tc.err
			}}
			out := invoke(t, r, p)
			assertRollback(t, r, out, tc.status)
			if strings.Contains(out.FallbackReason, "sensitive") {
				t.Fatal(out)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := &stubTagger{}
	assertRollback(t, r, ProcessWithPlugin(ctx, r, p), StatusTimeoutFallback)
	if p.probes.Load() != 0 {
		t.Fatal("canceled request called plugin")
	}
}

func TestLateTagger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		returned := make(chan struct{})
		p := &stubTagger{tag: func(ctx context.Context, _ string) ([]Deletion, error) {
			defer close(returned)
			<-ctx.Done()
			<-release
			return nil, nil
		}}
		r := englishRequest("node js")
		start := time.Now()
		done := make(chan Result, 1)
		go func() { done <- ProcessWithPlugin(t.Context(), r, p) }()
		select {
		case out := <-done:
			close(release)
			if time.Since(start) != taggerBudget {
				t.Fatalf("unexpected elapsed %s", time.Since(start))
			}
			assertRollback(t, r, out, StatusTimeoutFallback)
		case <-time.After(time.Second):
			close(release)
			t.Fatal("waited for late plugin")
		}
		select {
		case <-returned:
		case <-time.After(time.Second):
			t.Fatal("adapter did not exit")
		}
	})
}

func TestUnsafeLabels(t *testing.T) {
	for _, tc := range []struct {
		s      string
		labels []Deletion
	}{
		{"delete everything here", []Deletion{{0, 22}}},
		{"um", []Deletion{{0, 2}}},
		{"do not ship", []Deletion{{3, 6}}},
		{"don't ship this", []Deletion{{0, 5}}},
		{"never do this", []Deletion{{0, 5}}},
		{"open /path/to/file here", []Deletion{{5, 10}}},
		{"read 0017 now", []Deletion{{5, 7}}},
		{"um so far", []Deletion{{-1, 2}}},
		{"um so far", []Deletion{{0, 100}}},
		{"um so far", []Deletion{{2, 1}}},
		{"um so far", []Deletion{{0, 1}}},
		{"um so far uh so good", []Deletion{{0, 2}, {0, 2}}},
		{"um so far uh so good", []Deletion{{10, 12}, {0, 2}}},
		{"um so far uh", []Deletion{{0, 2}, {10, 12}}},
		{"um node js", []Deletion{{0, 2}}},
	} {
		t.Run(tc.s, func(t *testing.T) {
			p := &stubTagger{tag: func(context.Context, string) ([]Deletion, error) { return tc.labels, nil }}
			r := englishRequest(tc.s)
			assertRollback(t, r, invoke(t, r, p), StatusVetoFallback)
		})
	}
}

func TestIndependentSafety(t *testing.T) {
	for _, atom := range []string{"not", "don't", "don’t", "never", "cannot", "不要", "不能", "不是", testURL, "/path/to/file", "x@y.invalid", "v1.02", "0017", "api_name", "\x60x\x60", "protected word", "five"} {
		t.Run(atom, func(t *testing.T) {
			r := englishRequest("um keep " + atom + " intact")
			r.ProtectedTerms = FreezeTerms("protected word")
			base := Process(r)
			for _, bad := range []string{"", "   ", "um keep intact", "keep " + atom + " intact"} {
				if safeDeletion(r, base, bad) {
					t.Fatalf("allowed %q", bad)
				}
			}
			if !cjk.MatchString(atom) {
				p := &stubTagger{tag: func(context.Context, string) ([]Deletion, error) { return []Deletion{{0, 2}}, nil }}
				assertRollback(t, r, invoke(t, r, p), StatusVetoFallback)
			}
		})
	}
}

func TestConcurrentPlugin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := englishRequest("keep this sentence")
		p := &stubTagger{}
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				if out := ProcessWithPlugin(t.Context(), r, p); out.Status != StatusUnchanged || out.Text != r.RawText {
					t.Error(out)
				}
			})
		}
		group.Wait()
		if p.calls.Load() != 8 {
			t.Fatal("unexpected invocation count")
		}
	})
}

func TestParentBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type key struct{}
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, true), time.Millisecond)
		defer cancel()
		p := &stubTagger{tag: func(ctx context.Context, _ string) ([]Deletion, error) {
			if ctx.Value(key{}) != nil {
				t.Error("exposed caller context value")
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		r := englishRequest("node js")
		assertRollback(t, r, ProcessWithPlugin(ctx, r, p), StatusTimeoutFallback)
		if time.Since(start) != time.Millisecond || p.calls.Load() != 1 {
			t.Fatal("parent deadline not used")
		}
	})
}
