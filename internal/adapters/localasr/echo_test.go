// [INPUT] Frozen synthetic speech and replies on both local wire formats.
// [OUTPUT] The only text allowed out of a confirmed piece.
// [POS] Final recognition tests, including no-replay controls.
package localasr

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDictionaryReviewWire(t *testing.T) {
	const hints = "Orbit\nCloud Kit\nNode.js"
	for _, tc := range []struct {
		name, first, plain, want string
		check                    bool
	}{
		{"list", "开会。Orbit，Cloud Kit。", "开会。", "开会。", true},
		{"spoken", "开会。Orbit。", "开会。Orbit。", "开会。Orbit。", true},
		{"part of speech", "我们用 Orbit。", "", "我们用 Orbit。", false},
		{"in enumeration", "我说两个词，Orbit、Cloud Kit。", "", "我说两个词，Orbit、Cloud Kit。", false},
		{"trailing sentence", "继续。Node.js。Orbit。", "继续。Node.js。", "继续。Node.js。", true},
		{"single", "现在开始。Orbit。", "现在开始。", "现在开始。", true},
		{"duplicate spoken", "先用 Orbit。Orbit。", "先用 Orbit。Orbit。", "先用 Orbit。Orbit。", true},
		{"duplicate invented", "先用 Orbit。Orbit。", "先用 Orbit。", "先用 Orbit。", true},
		{"normal width", "安排好了！ ＯＲＢＩＴ，CloudKit。", "安排好了！", "安排好了！", true},
		{"ambiguous", "安排好了。Cloud Kit。", "安排好了。克劳德。", "安排好了。Cloud Kit。", true},
		{"standalone name", "Orbit。", "奥比特。", "Orbit。", true},
		{"all invented", "Orbit。Cloud Kit。", "", "", true},
		{"not a suffix", "请说。XOrbit。", "", "请说。XOrbit。", false},
		{"keep sentence", "请用 Node.js。", "", "请用 Node.js。", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var replies strings.Builder
			enc := json.NewEncoder(&replies)
			enc.Encode(map[string]any{"type": "end", "id": "17", "text": tc.first})
			enc.Encode(map[string]any{"type": "end", "id": "17-plain", "text": tc.plain})
			w, read := dictionaryWorker(t, replies.String())
			text, issued, err := w.transcribe("17", []byte{1, 2, 3, 4}, RequestOptions{Prompt: hints})
			if err != nil || !issued || text != tc.want {
				t.Fatalf("got %q issued=%v err=%v, want %q", text, issued, err, tc.want)
			}
			messages := read()
			count := 2
			if tc.check {
				count = 4
			}
			if len(messages) != count || messages[1]["prompt"] != hints {
				t.Fatalf("unexpected wire: %v", messages)
			}
			if tc.check && (messages[2]["pcm"] != messages[0]["pcm"] || messages[3]["prompt"] != nil || messages[3]["window_parent"] != nil || messages[3]["draft"] != nil || messages[3]["decode_owner"] != nil) {
				t.Fatalf("plain recheck reused context: %v", messages)
			}
		})
	}
}

func dictionaryWorker(t *testing.T, replies string) (*modelWorker, func() []map[string]any) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "wire")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return &modelWorker{input: file, lines: bufio.NewScanner(strings.NewReader(replies)), supportsPrompt: true}, func() []map[string]any {
		if _, err := file.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(file)
		var out []map[string]any
		for sc.Scan() {
			var v map[string]any
			if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func TestReviewMLXExchange(t *testing.T) {
	for _, c := range []struct {
		name               string
		candidate, primary string
		evidence           string
		want               string
		check, fail        bool
	}{
		{"same features", "开会。Orbit。", "开会。Orbit。", `"开会。"`, "开会。", true, false},
		{"already heard", "Orbit。", "Orbit。", `"Orbit。"`, "Orbit。", true, false},
		{"not a list", "试试 Orbit。", "试试 Orbit。", "null", "试试 Orbit。", false, false},
		{"no voice evidence", "", "Orbit。", "null", "Orbit。", false, false},
		{"plain failed", "讨论。Orbit。", "讨论。Orbit。", "null", "讨论。Orbit。", true, false},
		{"empty plain", "Orbit。", "Orbit。", `""`, "", true, false},
		{"candidate changed", "Orbit。", "别的。", `""`, "", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf strings.Builder
			enc := json.NewEncoder(&buf)
			if c.candidate != "" {
				enc.Encode(map[string]any{"id": "9", "type": "candidate", "text": c.candidate})
			}
			enc.Encode(map[string]any{"id": "9", "type": "end", "text": c.primary, "plain": json.RawMessage(c.evidence)})
			w, read := dictionaryWorker(t, buf.String())
			w.backend = mlxBackend
			w.contextTerms = 30
			var stats WorkerTiming
			text, _, err := w.transcribe("9", []byte{1, 2}, RequestOptions{LocalContext: "Orbit", timing: &stats})
			if (err != nil) != c.fail || text != c.want {
				t.Fatalf("text=%q error=%v", text, err)
			}
			wire := read()
			if len(wire) < 2 || wire[1]["review_echo"] != true || wire[1]["prompt"] != "Orbit" {
				t.Fatal(wire)
			}
			if c.candidate == "" {
				if len(wire) != 2 {
					t.Fatal(wire)
				}
			} else if len(wire) != 3 || wire[2]["type"] != "review" || wire[2]["id"] != "9" || wire[2]["plain"] != c.check || len(wire[2]) != 3 {
				t.Fatal(wire)
			}
			if stats.Reviews > 1 || stats.Trimmed > stats.Reviews {
				t.Fatal(stats)
			}
		})
	}
}

func TestReviewSkipsBackgroundAndInvalidHints(t *testing.T) {
	for _, opt := range []RequestOptions{
		{}, {Prompt: "<|unsafe"}, {Prompt: "Orbit", prefetch: true}, {Prompt: "Orbit", decoder: &decoderLink{preview: true}, retainWindows: true},
	} {
		w, read := dictionaryWorker(t, `{"id":"1","type":"end","text":"Orbit。"}`)
		w.backend = mlxBackend
		w.supportsDecoder = true
		w.supportsWindows = true
		w.supportsTail = true
		text, _, err := w.transcribe("1", []byte{1, 0}, opt)
		got := read()
		if err != nil || text != "Orbit。" || len(got) != 2 || got[1]["review_echo"] != nil {
			t.Fatalf("%q %v %v", text, err, got)
		}
	}
}

func TestReviewRejectsStaleOrRepeatedResponses(t *testing.T) {
	const candidate = `{"id":"1","type":"candidate","text":"Orbit。"}` + "\n"
	for _, bad := range []string{candidate, `{"id":"2","type":"end","text":"Orbit。","plain":""}`, `{"id":"1","type":"cancelled"}`} {
		w, _ := dictionaryWorker(t, candidate+bad)
		w.backend = mlxBackend
		text, _, err := w.transcribe("1", []byte{1, 0}, RequestOptions{Prompt: "Orbit"})
		if err == nil || text != "" {
			t.Fatalf("accepted bad terminal: %q %v", text, err)
		}
	}
}

func TestReviewAttachedList(t *testing.T) {
	const prompt = "请打开 Clear Key\nOrbit\nCloud Kit"
	for _, tc := range []struct{ first, plain, want string }{
		{"请打开 Clear Key Orbit Cloud Kit。", "请打开 Clear Key。", "请打开 Clear Key。"},
		{"对比Mica和Mica Orbit Cloud Kit。", "对比，Mica，和Mica。", "对比Mica和Mica。"},
		{"Run build Orbit Cloud Kit.", "Run build.", "Run build."},
		{"Run build Orbit Cloud Kit.", "Run build Orbit Cloud Kit.", "Run build Orbit Cloud Kit."},
		{"Run build Orbit Cloud Kit.", "Run build or bit.", "Run build Orbit Cloud Kit."},
		{"Run build Orbit Cloud Kit.", "", "Run build Orbit Cloud Kit."},
		{"Run build Orbit.", "Run build.", "Run build Orbit."},
		{"Run build Cloud Kit Orbit.", "Run build.", "Run build Cloud Kit Orbit."},
		{"先列出，Orbit，Cloud Kit。", "先列出。", "先列出，Orbit，Cloud Kit。"},
	} {
		got := tc.first
		if plan := dictionaryTail(got, prompt); plan != nil {
			got = plan.resolve(tc.plain)
		}
		if got != tc.want {
			t.Errorf("%q plain %q got %q want %q", tc.first, tc.plain, got, tc.want)
		}
	}
}

func TestReviewPrecedesPieceAndFinalPublication(t *testing.T) {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	for i, s := range []string{"前一句。", "后一句。"} {
		id := strconv.Itoa(i + 1)
		enc.Encode(map[string]any{"id": id, "type": "end", "text": s + "Orbit，Cloud Kit。"})
		enc.Encode(map[string]any{"id": id + "-plain", "type": "end", "text": s})
	}
	w, _ := dictionaryWorker(t, buf.String())
	var segments, samples int
	var stats WorkerTiming
	s := newContinuousSink(t.Context(), func(ctx context.Context, pcm []byte) (string, error) {
		segments++
		samples += len(pcm) / 2
		text, _, err := w.transcribe(strconv.Itoa(segments), pcm, RequestOptions{Prompt: "Orbit\nCloud Kit", timing: &stats})
		return text, err
	})
	defer s.Close()
	partial := make(chan string, 2)
	if err := s.enableEarlyPieces(func(text string, _, _ int64) { partial <- text }); err != nil {
		t.Fatal(err)
	}
	input := make([]int16, 20*SampleRate)
	for i := range input {
		if i < 15*SampleRate || i >= 16*SampleRate {
			input[i] = 1500
		}
	}
	if err := s.TryWrite(input); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-partial:
		if v != "前一句。" {
			t.Fatalf("published unreviewed text %q", v)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("no confirmed piece")
	}
	if err := s.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	text, final, err := s.Transcript()
	if err != nil || !final || text != "前一句。后一句。" || segments != 2 || samples != len(input) || stats.Reviews != 2 || stats.Trimmed != 2 || len(partial) != 0 {
		t.Fatalf("text=%q final=%v err=%v segments=%d samples=%d stats=%+v", text, final, err, segments, samples, stats)
	}
}

func TestReviewUsesOnlySelectedTerms(t *testing.T) {
	w, read := dictionaryWorker(t, `{"id":"7","type":"end","text":"正文。Excluded。"}`)
	w.contextTerms = 1
	text, _, err := w.transcribe("7", []byte{1, 0}, RequestOptions{LocalContext: "First\nExcluded"})
	if err != nil || text != "正文。Excluded。" || len(read()) != 2 {
		t.Fatal(text, err)
	}
}

func TestReviewTraditionalTailPreservesOriginal(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses the system Chinese transform")
	}
	p := dictionaryTail("這裡是原文。語音識別、會議轉寫。", "语音识别\n会议转写")
	if p == nil || p.resolve("这里是原文。") != "這裡是原文。" {
		t.Fatal("the retained text must preserve its original spelling")
	}
	if p.resolve("这里是原文。语音识别、会议转写。") != p.original {
		t.Fatal("removed spoken names")
	}
}

func TestReviewOptionalErrorVersusLostWire(t *testing.T) {
	const first = `{"id":"1","type":"end","text":"保留。Orbit。"}` + "\n"
	for _, tc := range []struct {
		last string
		keep bool
	}{
		{`{"id":"1-plain","type":"error"}`, true},
		{`{"id":"1-plain","type":"cancelled"}`, false},
		{`{"id":"wrong","type":"error"}`, false},
		{"", false},
	} {
		w, _ := dictionaryWorker(t, first+tc.last)
		got, _, err := w.transcribe("1", []byte{1, 0}, RequestOptions{Prompt: "Orbit"})
		if tc.keep {
			if err != nil || got != "保留。Orbit。" {
				t.Errorf("lost primary on optional error: %q %v", got, err)
			}
		} else if err == nil || got != "" {
			t.Errorf("invalid terminal accepted: %q %v", got, err)
		}
	}
}
