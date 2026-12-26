package openaispeech

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

// Keep the production destination checks intact. Route only the final
// transport to the fixture, even if a regression follows a redirect.
type fixtureTransport struct {
	target *url.URL
	http.RoundTripper
}

func (tr fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	local := r.Clone(r.Context())
	local.URL.Scheme, local.URL.Host = tr.target.Scheme, tr.target.Host
	return tr.RoundTripper.RoundTrip(local)
}

func hotwordClient(t *testing.T, cfg Config, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	testutil.NoError(t, err)
	c, err := NewClient(cfg)
	testutil.NoError(t, err)
	base := fixtureTransport{target, c.asr.Base}
	c.asr.Base, c.probe.Base = base, base
	return c
}

func checkHotwordUpload(t *testing.T, r *http.Request, want []multipartField) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}
	reader, err := r.MultipartReader()
	if err != nil {
		t.Error(err)
		return
	}
	var fields []multipartField
	files := 0
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Error(err)
			return
		}
		data, err := io.ReadAll(part)
		if err != nil {
			t.Error(err)
			return
		}
		if part.FormName() == "file" {
			files++
			checkWAV(t, data)
		} else {
			fields = append(fields, multipartField{part.FormName(), string(data)})
		}
	}
	if files != 1 || !slices.Equal(fields, want) {
		t.Errorf("files=%d, fields=%.160v, want %.160v", files, fields, want)
	}
}

func drainHotwords(t *testing.T, s *Sink) error {
	t.Helper()
	defer s.Close()
	testutil.NoError(t, s.TryWrite([]int16{-32768, 32767}))
	return s.Drain(t.Context())
}

func TestHotwordKeywords(t *testing.T) {
	cfg := Config{OpenAILanguageHints: true, Language: "zh", Prompt: "  原有  提示  "}
	want := []multipartField{{"model", DefaultModel}, {"languages[]", "zh"}, {"prompt", "原有  提示"},
		{"keywords[]", "中文"}, {"keywords[]", "R&D"}, {"keywords[]", "MiMac"}}
	c := hotwordClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
		checkHotwordUpload(t, r, want)
		fmt.Fprint(w, `{"text":"ok"}`)
	})
	opts := HotwordOptions{Words: []string{"中文", "\ninvalid", "中文", "\x00", "\u202e", "\xff", "<tag>", "R&D", "MiMac"}}
	sink := c.NewSinkWithHotwords(opts)
	opts.Words[0] = "changed"
	testutil.NoError(t, drainHotwords(t, sink))
}

func TestHotwordPrompt(t *testing.T) {
	const base = "https://speech.example/v1"
	for _, tc := range []struct {
		name, original, want string
	}{
		{"empty", "", "A、中文、B"},
		{"normalized", "  用户  原文  ", "用户  原文 A、中文、B"},
		{"4095", strings.Repeat("p", 4084), strings.Repeat("p", 4084) + " A、中文"},
		{"4096", strings.Repeat("p", 4085), strings.Repeat("p", 4085) + " A、中文"},
		{"4097", strings.Repeat("p", 4086), strings.Repeat("p", 4086) + " A"},
		{"full", strings.Repeat("p", 4096), strings.Repeat("p", 4096)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{BaseURL: base, Model: "test", Language: "en", Prompt: tc.original}
			c := hotwordClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
				checkHotwordUpload(t, r, []multipartField{{"model", "test"}, {"language", "en"}, {"prompt", tc.want}})
				fmt.Fprint(w, `{"text":"ok"}`)
			})
			opts := HotwordOptions{Words: []string{"A", "bad\tterm", "\u0085", "\u2028", "中文", "B"}, PromptBaseURL: base, PromptModel: "test"}
			testutil.NoError(t, drainHotwords(t, c.NewSinkWithHotwords(opts)))
		})
	}
}

func TestHotwordKeywordBudget(t *testing.T) {
	for _, n := range []int{4092, 4093, 4094, 4096} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			cfg := Config{Prompt: strings.Repeat("p", n)}
			want := []multipartField{{"model", DefaultModel}, {"prompt", cfg.Prompt}}
			if n <= 4093 {
				want = append(want, multipartField{"keywords[]", "词"})
			}
			if n == 4092 {
				want = append(want, multipartField{"keywords[]", "A"})
			}
			c := hotwordClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
				checkHotwordUpload(t, r, want)
				fmt.Fprint(w, `{"text":"ok"}`)
			})
			testutil.NoError(t, drainHotwords(t, c.NewSinkWithHotwords(HotwordOptions{Words: []string{"词", "A", "B"}})))
		})
	}
}

func TestHotwordUnsupportedTarget(t *testing.T) {
	const base = "https://speech.example/v1"
	for _, tc := range []struct {
		name, baseURL, model, approvedURL, approvedModel string
	}{
		{"unknown server", base, DefaultModel, "", ""},
		{"unknown model", DefaultBaseURL, "unknown", "", ""},
		{"wrong path", base, "test", base + "/other", "test"},
		{"wrong model", base, "test", base, "other"},
		{"local", "http://127.0.0.1/v1", "test", "http://127.0.0.1/v1", "test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{BaseURL: tc.baseURL, Model: tc.model, Prompt: "original"}
			c := hotwordClient(t, cfg, func(w http.ResponseWriter, r *http.Request) {
				checkHotwordUpload(t, r, []multipartField{{"model", tc.model}, {"prompt", "original"}})
				fmt.Fprint(w, `{"text":"ok"}`)
			})
			opts := HotwordOptions{Words: []string{"private"}, PromptBaseURL: tc.approvedURL, PromptModel: tc.approvedModel}
			testutil.NoError(t, drainHotwords(t, c.NewSinkWithHotwords(opts)))
		})
	}
	for _, protocol := range []Protocol{ProtocolDeepgram, ProtocolElevenLabs, ProtocolQwen, ProtocolFunASR} {
		cfg, err := (Config{Protocol: protocol}).Normalize()
		testutil.NoError(t, err)
		if cfg.hotwordFields(HotwordOptions{Words: []string{"private"}, PromptBaseURL: cfg.BaseURL, PromptModel: cfg.Model}) != nil {
			t.Errorf("unexpected extension for %s", protocol)
		}
	}
}

func TestHotwordRejectionNeverReplaysAudio(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var requests atomic.Int32
			c := hotwordClient(t, Config{}, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				checkHotwordUpload(t, r, []multipartField{{"model", DefaultModel}, {"keywords[]", "private"}})
				w.Header().Set("Location", "/redirected")
				http.Error(w, "unsupported private keyword", status)
			})
			sink := c.NewSinkWithHotwords(HotwordOptions{Words: []string{"private"}})
			err := drainHotwords(t, sink)
			if !errors.Is(err, ErrRequest) || strings.Contains(err.Error(), "private") || requests.Load() != 1 {
				t.Fatalf("err=%v requests=%d", err, requests.Load())
			}
		})
	}
}

func TestHotwordSessionIsolation(t *testing.T) {
	var calls atomic.Int32
	c := hotwordClient(t, Config{}, func(w http.ResponseWriter, r *http.Request) {
		want := []multipartField{{"model", DefaultModel}}
		switch calls.Add(1) {
		case 1:
			for _, word := range strings.Fields("A B C D E F G H") {
				want = append(want, multipartField{"keywords[]", word})
			}
		case 2:
		case 3:
			want = append(want, multipartField{"keywords[]", "other"})
		default:
			t.Error("unexpected upload")
		}
		checkHotwordUpload(t, r, want)
		fmt.Fprint(w, `{"text":"ok"}`)
	})
	first := c.NewSinkWithHotwords(HotwordOptions{Words: strings.Fields("A B C D E F G H I")})
	plain := c.NewSink()
	last := c.NewSinkWithHotwords(HotwordOptions{Words: []string{"other"}})
	for _, s := range []*Sink{first, plain, last} {
		testutil.NoError(t, drainHotwords(t, s))
	}
	silent := c.NewSinkWithHotwords(HotwordOptions{Words: []string{"silent"}})
	defer silent.Close()
	testutil.NoError(t, silent.TryWrite([]int16{0, 0}))
	testutil.NoError(t, silent.Drain(t.Context()))
	if text, final, err := silent.Transcript(); text != "" || !final || err != nil || calls.Load() != 3 {
		t.Fatalf("silent result final=%v err=%v requests=%d", final, err, calls.Load())
	}
}
