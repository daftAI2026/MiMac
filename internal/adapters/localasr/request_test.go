// [INPUT] Synthetic PCM and JSON Lines worker handshakes.
// [OUTPUT] Per-press silence, prompt isolation, draft counters and wire compatibility checks.
// [POS] Managed local recognition request tests.
package localasr

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

const (
	promptOption = `{"name":"prompt","type":"string","required":false,"steers":true,"default":""}`
	promptReady  = `{"type":"ready","protocol":3,"defaults":{},"model":{"architecture":"qwen3-asr","size_label":"0.6B","sample_rate":16000,"options":[{"name":"language","type":"string","default":"auto"},` + promptOption + `]}}`
	legacyReady  = `{"type":"ready","protocol":3}`
)

func TestPromptHandshake(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		supported           bool
	}{
		{"declared", "", "", true},
		{"missing", "," + promptOption, "", false},
		{"duplicate", promptOption, promptOption + "," + promptOption, false},
		{"wrong type", `"type":"string","required"`, `"type":"number","required"`, false},
		{"required", `"required":false`, `"required":true`, false},
		{"no steering", `"steers":true`, `"steers":false`, false},
		{"invalid options", `"options":`, `"options":42,"other":`, false},
		{"incompatible model", `"model":`, `"model":false,"other":`, false},
		{"conflicting model", `"model":`, `"model_id":"other","model":`, false},
		{"invalid defaults", `"defaults":{}`, `"defaults":{"language":null}`, false},
		{"wrong size", "0.6B", "1.7B", false},
		{"wrong rate", "16000", "8000", false},
		{"forced language", "auto", "en", false},
		{"startup prompt", `"defaults":{}`, `"defaults":{"prompt":"seed"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := strings.Replace(promptReady, tc.before, tc.after, 1)
			w := modelWorker{lines: bufio.NewScanner(strings.NewReader(ready))}
			testutil.NoError(t, w.ready("qwen3-asr-0-6b"))
			if w.supportsPrompt != tc.supported {
				t.Fatalf("prompt support = %t", w.supportsPrompt)
			}
		})
	}
	w := modelWorker{lines: bufio.NewScanner(strings.NewReader(strings.Replace(promptReady, "0.6B", "1.7B", 1)))}
	testutil.NoError(t, w.ready("qwen3-asr-1-7b"))
	if !w.supportsPrompt {
		t.Fatal("missing prompt capability for larger model")
	}
	w = modelWorker{lines: bufio.NewScanner(strings.NewReader(strings.Replace(promptReady, `"protocol":3`, `"protocol":2`, 1)))}
	if w.ready("qwen3-asr-0-6b") == nil {
		t.Fatal("incompatible protocol accepted")
	}
}

// The child reports the digest of all chunks since the last request and the
// exact final line. Extra chunks, dropped samples and stale hints are observable.
func TestJSONWorkerHelper(t *testing.T) {
	ready := os.Getenv("MIMAC_TEST_JSON_READY")
	if ready == "" {
		return
	}
	fmt.Println(ready)
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(nil, workerMessageLimit)
	out := json.NewEncoder(os.Stdout)
	digest := sha256.New()
	for lines.Scan() {
		var msg struct {
			Type, ID string
			PCM      []byte
			Prompt   json.RawMessage
		}
		if json.Unmarshal(lines.Bytes(), &msg) != nil {
			os.Exit(2)
		}
		switch msg.Type {
		case "chunk":
			if msg.Prompt != nil {
				os.Exit(3)
			}
			digest.Write(msg.PCM)
		case "transcribe":
			text := fmt.Sprintf("%x %s", digest.Sum(nil), lines.Text())
			response := map[string]any{"type": "end", "id": msg.ID, "text": text}
			if os.Getenv("MIMAC_TEST_WINDOW_COUNTERS") == "1" {
				response["reused_windows"] = 1 // Also sent without a parent to test attribution.
			}
			if os.Getenv("MIMAC_TEST_TAIL_COUNTERS") == "1" {
				// Also send on unrelated requests. Only the short parent can count.
				response["draft_checked"], response["draft_kept"] = 8, 7
			}
			if out.Encode(response) != nil {
				os.Exit(4)
			}
			digest.Reset()
		default:
			os.Exit(5)
		}
	}
	os.Exit(0)
}

func managedFixture(t *testing.T) (*Runtime, string) {
	t.Helper()
	model, _ := RecommendedModel("qwen3-asr-0-6b")
	data := []byte("fixture")
	model.Files[0].Bytes = int64(len(data))
	model.Files[0].SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	replaceRecommendedFiles(t, model.ID, model.Files)
	root := pluginFixture(t, model.ManagedManifest())
	testutil.NoError(t, os.WriteFile(filepath.Join(root, model.ID, model.Files[0].Path), data, 0600))
	path := filepath.Join(root, model.ID, "plugin.json")
	r := NewRuntime(root, nil)
	t.Cleanup(func() { _ = r.Close() })
	return r, path
}

func jsonRuntime(t *testing.T, ready string) (*Runtime, string) {
	t.Helper()
	r, path := managedFixture(t)
	r.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestJSONWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_JSON_READY="+ready)
		return cmd, true, nil
	}
	testutil.NoError(t, r.Warm(t.Context(), path))
	return r, path
}

func TestManagedAudioAndPromptWire(t *testing.T) {
	r, path := jsonRuntime(t, promptReady)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mixed := make([]int16, 12*SampleRate)
	mixed[len(mixed)-1] = -1
	const plain = `{"id":"%d","sample_rate":16000,"type":"transcribe"}`
	const hinted = `{"id":"%d","prompt":%s,"sample_rate":16000,"type":"transcribe"}`
	id := 0
	for _, tc := range []struct {
		name             string
		pcm              []int16
		prompt           string
		skip, sendPrompt bool
	}{
		{"no packet", nil, "seed", true, false},
		{"silence", make([]int16, 20*SampleRate), "seed", true, false},
		{"one silent sample", []int16{0}, "", true, false},
		{"weak tail", mixed, "甲\n乙", false, true},
		{"mixed", []int16{1, 0, 0, 0, -1}, "again", false, true},
		{"weak single", []int16{1}, "", false, false},
		{"high byte only", []int16{0, 256, 0}, "other", false, true},
		{"limit", []int16{-1}, strings.Repeat("x", 128), false, true},
		{"eight terms", []int16{1}, strings.Repeat("x\n", 7) + "y", false, true},
		{"blank", []int16{1}, "  ", false, false},
		{"invalid UTF-8", []int16{1}, "\xff", false, false},
		{"over budget", []int16{1}, strings.Repeat("词", 43), false, false},
		{"too many terms", []int16{1}, strings.Repeat("a\n", 8) + "b", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := RequestOptions{Prompt: tc.prompt}
			s, err := r.OpenWithOptions(ctx, path, options)
			testutil.NoError(t, err)
			defer s.Close()
			options.Prompt = "replacement"
			testutil.NoError(t, s.TryWrite(tc.pcm))
			testutil.NoError(t, s.Drain(ctx))
			text, final, err := s.Transcript()
			testutil.NoError(t, err)
			metadata := s.WorkerMetadata()
			stats := AudioStats{ReceivedSamples: len(tc.pcm), HasNonZeroPCM: !tc.skip}
			if tc.skip && len(tc.pcm) > 0 {
				stats.DigitalZeroSkips = 1
			}
			if !final || metadata.Generation != 1 || metadata.RequestIssued == tc.skip || metadata.Audio != stats {
				t.Fatalf("final=%t metadata=%+v", final, metadata)
			}
			if tc.skip {
				if text != "" {
					t.Fatal("unexpected transcript")
				}
				return
			}
			id++
			line := fmt.Sprintf(plain, id)
			if tc.sendPrompt {
				raw, err := json.Marshal(tc.prompt)
				testutil.NoError(t, err)
				line = fmt.Sprintf(hinted, id, raw)
			}
			pcm, err := binary.Append(nil, binary.LittleEndian, tc.pcm)
			testutil.NoError(t, err)
			if text != fmt.Sprintf("%x %s", sha256.Sum256(pcm), line) {
				t.Fatal("PCM or final request bytes changed")
			}
		})
	}
}

func TestLegacyWorkerIgnoresPrompt(t *testing.T) {
	r, path := jsonRuntime(t, legacyReady)
	s, err := r.OpenWithOptions(t.Context(), path, RequestOptions{Prompt: "seed"})
	testutil.NoError(t, err)
	defer s.Close()
	testutil.NoError(t, s.TryWrite([]int16{1}))
	testutil.NoError(t, s.Drain(t.Context()))
	text, err := s.FinalText()
	testutil.NoError(t, err)
	if !strings.HasSuffix(text, ` {"id":"1","sample_rate":16000,"type":"transcribe"}`) {
		t.Fatal("legacy request changed")
	}
}

func TestConcurrentPromptIsolationAndCancellation(t *testing.T) {
	r, path := jsonRuntime(t, promptReady)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range 12 {
		prompt := fmt.Sprintf("term-%d", i)
		s, err := r.OpenWithOptions(ctx, path, RequestOptions{Prompt: prompt})
		testutil.NoError(t, err)
		wg.Go(func() { _ = s.WorkerMetadata() })
		wg.Go(func() {
			defer s.Close()
			if err := s.TryWrite([]int16{int16(i)}); err != nil {
				t.Error(err)
				return
			}
			drain, stop := context.WithCancel(ctx)
			defer stop()
			if i%3 == 0 {
				stop()
			}
			err := s.Drain(drain)
			metadata := s.WorkerMetadata()
			if i%3 == 0 {
				if !errors.Is(err, context.Canceled) || metadata.RequestIssued || metadata.Audio.DigitalZeroSkips != 0 {
					t.Errorf("cancelled drain: %v, %+v", err, metadata)
				}
				return
			}
			text, readErr := s.FinalText()
			if err != nil || readErr != nil || !metadata.RequestIssued || !strings.Contains(text, `"prompt":"`+prompt+`"`) {
				t.Errorf("request %d lost its prompt or failed: %v, %v", i, err, readErr)
			}
		})
	}
	wg.Wait()
}

func TestManagedSilencePreservesFailures(t *testing.T) {
	r, path := jsonRuntime(t, promptReady)
	s, err := r.OpenWithOptions(t.Context(), path, RequestOptions{Prompt: "seed"})
	testutil.NoError(t, err)
	defer s.Close()
	if _, err := r.transcribeRequest(t.Context(), []byte{0}, s.load, s.request); err == nil {
		t.Fatal("incomplete sample accepted as silence")
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("test cancellation")
	cancel(cause)
	if _, err := r.transcribeRequest(ctx, []byte{0, 0}, s.load, s.request); !errors.Is(err, cause) {
		t.Fatalf("lost context cause: %v", err)
	}
	reclaim := r.BindReclaim()
	defer reclaim()
	testutil.NoError(t, s.TryWrite([]int16{0}))
	if err := s.Drain(t.Context()); !errors.Is(err, ErrWorkerGenerationInvalid) {
		t.Fatalf("retired generation returned %v", err)
	}
	if m := s.WorkerMetadata(); m.RequestIssued || m.Audio.DigitalZeroSkips != 0 {
		t.Fatalf("failed batch was counted: %+v", m)
	}
}

func TestIndependentWindowNegotiation(t *testing.T) {
	acoustic := strings.Replace(promptReady, `"protocol":3`, `"protocol":3,"prefix_windows":1,"tail_prefetch":1,"tail_draft":1`, 1)
	for _, tc := range []struct {
		name, reply, id string
		windows, draft  bool
	}{
		{"acoustic only", strings.Replace(acoustic, ","+promptOption, "", 1), "qwen3-asr-0-6b", true, false},
		{"larger", strings.Replace(acoustic, "0.6B", "1.7B", 1), "qwen3-asr-1-7b", true, false},
		{"draft only", previewReady, "qwen3-asr-0-6b", false, true},
		{"wrong rate", strings.Replace(acoustic, "16000", "8000", 1), "qwen3-asr-0-6b", false, false},
		{"unrelated runtime", acoustic, "whisper-base", false, false},
		{"wrong architecture", strings.Replace(acoustic, "qwen3-asr", "other", 1), "qwen3-asr-0-6b", false, false},
		{"wrong identity", strings.Replace(acoustic, `"model":`, `"model_id":"other","model":`, 1), "qwen3-asr-0-6b", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := modelWorker{backend: bundledBackend, lines: bufio.NewScanner(strings.NewReader(tc.reply))}
			testutil.NoError(t, w.ready(tc.id))
			if w.supportsWindows != tc.windows || w.supportsDraft != tc.draft || w.supportsShort || w.supportsTail != tc.windows {
				t.Fatalf("windows=%v draft=%v short=%v tail=%v", w.supportsWindows, w.supportsDraft, w.supportsShort, w.supportsTail)
			}
		})
	}
}

func TestWindowMissReceipt(t *testing.T) {
	for _, tc := range []struct {
		reason, reused, counter string
		parent                  bool
	}{
		{`"features"`, "0", "MissFeatures", true},
		{`"owner"`, "0", "MissOwner", true},
		{`"empty"`, "0", "MissEmpty", true},
		{`"short"`, "0", "MissShort", true},
		{`"features"`, "1", "", true},
		{`"features"`, "null", "", true},
		{`"features"`, "0", "", false},
		{`"untrusted"`, "0", "", true},
		{`{}`, "0", "", true},
	} {
		line := fmt.Sprintf(`{"id":"2","type":"end","text":"done","reused_windows":%s,"window_miss":%s}`, tc.reused, tc.reason)
		w := modelWorker{supportsWindows: true, lines: bufio.NewScanner(strings.NewReader(line))}
		stats := new(AcousticWindowStats)
		options := RequestOptions{windowReceipt: stats}
		if tc.parent {
			options.windowParent = "1"
		}
		text, issued, err := w.result("2", true, options)
		if text != "done" || !issued || err != nil {
			t.Fatal(text, issued, err)
		}
		counters := map[string]uint64{"MissFeatures": stats.MissFeatures, "MissShort": stats.MissShort, "MissEmpty": stats.MissEmpty, "MissOwner": stats.MissOwner}
		for _, name := range []string{"MissFeatures", "MissShort", "MissEmpty", "MissOwner"} {
			var want uint64
			if name == tc.counter {
				want = 1
			}
			if counters[name] != want {
				t.Fatalf("%s %s got %v want %s", tc.reason, tc.reused, counters, tc.counter)
			}
		}
	}
}
