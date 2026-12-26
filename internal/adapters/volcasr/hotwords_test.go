package volcasr

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/websocket"
)

func TestEmptyHotwordsReuseOriginalFrame(t *testing.T) {
	want := encodeRequest(fullClient, 1, []byte(startRequest))
	for _, words := range [][]string{nil, {}, {"", " ", "\x00", "\n", "a\tb", "\u0085", "\u202e", "\xff"}, {strings.Repeat("词", 40), "skip"}} {
		got := sessionStartFrame(words)
		if !bytes.Equal(got, want) || !bytes.Equal(got, startFrame()) {
			t.Fatal("empty selection changed the default frame")
		}
	}
}

func decodeHotwords(t *testing.T, frame []byte) ([]string, int) {
	t.Helper()
	if len(frame) < 12 || !bytes.Equal(frame[:8], []byte{0x11, 0x11, 0x11, 0, 0, 0, 0, 1}) ||
		int(binary.BigEndian.Uint32(frame[8:12])) != len(frame)-12 {
		t.Fatal("invalid first frame header or sequence")
	}
	z, err := gzip.NewReader(bytes.NewReader(frame[12:]))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	payload, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	var got, baseline map[string]any
	if json.Unmarshal(payload, &got) != nil || json.Unmarshal([]byte(startRequest), &baseline) != nil {
		t.Fatal("invalid outer JSON")
	}
	request, _ := got["request"].(map[string]any)
	corpus, _ := request["corpus"].(map[string]any)
	context, ok := corpus["context"].(string)
	delete(request, "corpus")
	if !ok || len(corpus) != 1 || !reflect.DeepEqual(got, baseline) {
		t.Fatal("expected only a corpus.context string added to the original request")
	}
	var inner struct {
		Hotwords []struct {
			Word string `json:"word"`
		} `json:"hotwords"`
	}
	decoder := json.NewDecoder(strings.NewReader(context))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&inner); err != nil || !json.Valid([]byte(context)) {
		t.Fatalf("invalid inner JSON: %v", err)
	}
	var words []string
	for _, entry := range inner.Hotwords {
		words = append(words, entry.Word)
	}
	return words, len(context)
}

func TestHotwordContext(t *testing.T) {
	words := []string{"中文", "bad\nword", "R&D", "中文", "\x7f", "MiMac", "a\u2028b", "x\u200by"}
	got, cost := decodeHotwords(t, sessionStartFrame(words))
	if !slices.Equal(got, []string{"中文", "R&D", "MiMac"}) || cost > 100 {
		t.Fatalf("decoded %q, cost %d", got, cost)
	}
}

func TestHotwordContextBudget(t *testing.T) {
	for _, size := range []int{99, 100, 101} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			const skeleton = `{"hotwords":[{"word":""},{"word":"中文"}]}`
			first := strings.Repeat("a", size-len(skeleton))
			want := []string{first, "中文"}
			if size > 100 {
				want = want[:1]
			}
			got, cost := decodeHotwords(t, sessionStartFrame([]string{first, "中文", "x"}))
			if !slices.Equal(got, want) || cost > 100 || size <= 100 && cost != size {
				t.Fatalf("decoded %q, cost %d", got, cost)
			}
		})
	}
}

func TestConcurrentHotwordFrames(t *testing.T) {
	baseline := bytes.Clone(startFrame())
	t.Cleanup(func() {
		if !bytes.Equal(startFrame(), baseline) {
			t.Error("shared frame changed")
		}
	})
	for i := range 16 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			words := []string{fmt.Sprintf("独立%d", i)}
			got, _ := decodeHotwords(t, sessionStartFrame(words))
			if !slices.Equal(got, words) || !bytes.Equal(sessionStartFrame(nil), baseline) {
				t.Fatal("cross-session contamination")
			}
		})
	}
}

func TestHotwordDestinations(t *testing.T) {
	for _, tc := range []struct {
		resource string
		want     bool
	}{
		{"volc.seedasr.sauc.duration", true}, {"volc.seedasr.sauc.concurrent", true},
		{"volc.bigasr.sauc.duration", false}, {"other", false},
	} {
		cfg := Config{Endpoint: DefaultEndpoint, ResourceID: tc.resource}
		if cfg.supportsHotwords() != tc.want {
			t.Errorf("resource %s: expected support %v", tc.resource, tc.want)
		}
	}
	cfg := mockStream(t, func(ws *websocket.Conn) {
		payload, ok := readClientFrame(t, ws, 0x11, 1)
		if !ok || string(payload) != startRequest {
			t.Error("unexpected hotwords for custom endpoint")
		}
		_ = websocket.Message.Send(ws, serverFrame(0x91, 1, []byte(`{}`), true))
	})
	sink, err := OpenWithHotwords(t.Context(), cfg, Credentials{AppID: "test-app", AccessToken: "test-token"}, []string{"private"})
	if err != nil {
		t.Fatal(err)
	}
	_ = sink.Close()
}
