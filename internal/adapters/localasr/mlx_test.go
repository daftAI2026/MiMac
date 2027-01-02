// [INPUT] Synthetic managed models, staged workers and their handshake.
// [OUTPUT] Route selection, capability separation and failover before PCM.
// [POS] MLX is optional. Routine tests require neither a Python runtime nor a model.
package localasr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

const mlxHello = `"backend":"mlx","model_id":"qwen3-asr-0-6b","prefix_windows":1,"tail_prefetch":1,`

func TestMLXReady(t *testing.T) {
	ready := strings.Replace(promptReady, `"protocol"`, mlxHello+`"protocol"`, 1)
	for _, tc := range []struct {
		name, reply    string
		mode           backendChoice
		valid, windows bool
	}{
		{"separate acoustic capability", ready, mlxBackend, true, true},
		{"wrong provider", strings.Replace(ready, "mlx", "other", 1), mlxBackend, false, false},
		{"wrong model", strings.Replace(ready, "0-6b", "1-7b", 1), mlxBackend, false, false},
		{"missing identity", promptReady, mlxBackend, false, false},
		{"untrusted capability", ready, bundledBackend, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := modelWorker{backend: tc.mode, lines: bufio.NewScanner(strings.NewReader(tc.reply))}
			err := w.ready("qwen3-asr-0-6b")
			if (err == nil) != tc.valid || w.supportsWindows != tc.windows || w.supportsTail != tc.windows || w.supportsDraft || w.supportsShort {
				t.Fatalf("ready=%v windows=%t tail=%t draft=%t short=%t", err, w.supportsWindows, w.supportsTail, w.supportsDraft, w.supportsShort)
			}
		})
	}
}

func TestMLXPlatform(t *testing.T) {
	root := t.TempDir()
	model, _ := RecommendedModel("qwen3-asr-0-6b")
	if mlxCommand("darwin", "arm64", root, model) != nil {
		t.Fatal("missing files accepted")
	}
	testutil.NoError(t, os.Mkdir(filepath.Join(root, "model"), 0700))
	testutil.NoError(t, os.Mkdir(filepath.Join(root, "bin"), 0700))
	testutil.NoError(t, os.WriteFile(filepath.Join(root, "bin", "python"), []byte("unused"), 0700))
	for _, tc := range []struct {
		system, arch, dir, id string
		ok                    bool
	}{
		{"darwin", "arm64", root, model.ID, true},
		{"darwin", "amd64", root, model.ID, false},
		{"darwin", "arm64", root, "qwen3-asr-1-7b", false},
		{"linux", "arm64", root, model.ID, false},
		{"darwin", "arm64", "relative", model.ID, false},
	} {
		selected, _ := RecommendedModel(tc.id)
		cmd := mlxCommand(tc.system, tc.arch, tc.dir, selected)
		if (cmd != nil) != tc.ok {
			t.Fatal(tc)
		}
		if cmd != nil && (len(cmd.Args) < 3 || cmd.Args[len(cmd.Args)-3] != "--cache-limit-mb" || cmd.Args[len(cmd.Args)-2] != "512") {
			t.Fatal("managed MLX speech must bound freed buffers at 512 MiB")
		}
		if cmd != nil && (cmd.Path != filepath.Join(root, "bin", "python") || cmd.Args[1] != "-I" || cmd.Args[len(cmd.Args)-1] != filepath.Join(root, "model")) {
			t.Fatal("not isolated")
		}
	}
	model.Runtime = "local_http"
	if mlxCommand("darwin", "arm64", root, model) != nil {
		t.Fatal("HTTP plugin rerouted")
	}
}

func TestMLXFallbackFence(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("native selection")
	}
	root := t.TempDir()
	for _, d := range []string{"bin", "model", "OfflineASR"} {
		testutil.NoError(t, os.Mkdir(filepath.Join(root, d), 0700))
	}
	write := func(name, reply string) {
		file := filepath.Join(root, name)
		testutil.NoError(t, os.WriteFile(file, []byte("#!/bin/sh\necho started >> \"$0.log\"\necho '"+reply+"'\nread line\n"), 0700))
	}
	write("OfflineASR/speech", legacyReady)
	write("bin/python", legacyReady)
	model, _ := RecommendedModel("qwen3-asr-0-6b")
	load := &workerLoad{plugin: &Plugin{Path: filepath.Join(root, "plugin.json")}, model: model}
	r := NewRuntime(root, nil)
	defer r.Close()
	start := func(pin backendChoice, want backendChoice) {
		t.Helper()
		load.pin = pin
		w, err := r.start(t.Context(), load, root)
		if w != nil {
			defer w.close()
		}
		if want == autoBackend {
			if err == nil || w != nil {
				t.Fatal("recovered request silently switched backends")
			}
		} else if err != nil || w == nil || w.backend != want {
			t.Fatalf("route %d failed: %v", want, err)
		}
	}
	start(autoBackend, bundledBackend)
	start(mlxBackend, autoBackend)
	write("bin/python", strings.Replace(promptReady, `"protocol"`, mlxHello+`"protocol"`, 1))
	start(bundledBackend, bundledBackend)
	start(autoBackend, mlxBackend)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if w, err := r.start(ctx, load, root); !errors.Is(err, context.Canceled) || w != nil {
		t.Fatal("cancelled launch retried")
	}
	for path, want := range map[string]int{"bin/python.log": 3, "OfflineASR/speech.log": 2} {
		b, err := os.ReadFile(filepath.Join(root, path))
		testutil.NoError(t, err)
		if strings.Count(string(b), "started") != want {
			t.Errorf("unexpected launches %s: %q", path, b)
		}
	}
}

func TestPackagedMLXRoute(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("native arm64")
	}
	model, _ := RecommendedModel("qwen3-asr-0-6b")
	if !mlxHostSupported() {
		t.Skip("requires macOS 15")
	}
	for _, tc := range []struct {
		mode, backend string
		fallback      bool
	}{
		{"ready", "mlx", false}, {"wrong_identity", "gguf", true}, {"missing", "gguf", false}, {"symlink", "gguf", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			root := t.TempDir()
			for _, d := range []string{"OfflineMLX/bin", "OfflineMLX/model", "OfflineASR"} {
				testutil.NoError(t, os.MkdirAll(filepath.Join(root, d), 0700))
			}
			write := func(name, reply string) {
				testutil.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("#!/bin/sh\necho '"+reply+"'\nread line\n"), 0700))
			}
			write("OfflineASR/speech", legacyReady)
			write("OfflineMLX/bin/python", strings.Replace(promptReady, `"protocol"`, mlxHello+`"protocol"`, 1))
			python := filepath.Join(root, "OfflineMLX/bin/python")
			switch tc.mode {
			case "wrong_identity":
				write("OfflineMLX/bin/python", legacyReady)
			case "missing":
				testutil.NoError(t, os.Remove(python))
			case "symlink":
				testutil.NoError(t, os.Remove(python))
				testutil.NoError(t, os.Symlink(filepath.Join(root, "OfflineASR/speech"), python))
			}
			r := NewRuntime(root, nil)
			defer r.Close()
			load := r.warm(t.Context(), &Plugin{Path: filepath.Join(root, "plugin.json")}, model)
			<-load.done
			testutil.NoError(t, load.err)
			r.mu.Lock()
			meta := r.workerMetadataLocked(load, nil)
			r.mu.Unlock()
			if meta.Backend != tc.backend || meta.MLXFallback != tc.fallback {
				t.Fatalf("route=%s fallback=%t", meta.Backend, meta.MLXFallback)
			}
		})
	}
}

func TestMLXSystemVersion(t *testing.T) {
	for v, want := range map[string]bool{"14.2": false, "14.9.1": false, "15.0": true, "26.1": true, "27.2.1": true, "": false, "unknown": false} {
		if mlxSystemVersionSupported(v) != want {
			t.Errorf("version %q", v)
		}
	}
}

func TestMLXDecoderOwnership(t *testing.T) {
	var press, other workerRequest
	first := &workerRequest{refreshOwner: &press}
	second := &workerRequest{refreshOwner: &press}
	owner, a := first.decoderLink("1", true)
	_, b := second.decoderLink("2", true)
	_, c := press.decoderLink("3", false)
	_, d := first.decoderLink("4", true)
	_, e := other.decoderLink("5", false)
	if owner != &press || a.key != "1" || b.key != a.key || c.key != a.key || !a.preview || c.preview || d.key != "4" || e.key != "5" {
		t.Fatal("decoder prefix escaped its segment")
	}
	if _, link := (&workerRequest{}).decoderLink("6", true); link != nil {
		t.Fatal("unowned preview acquired a key")
	}
}

func TestMLXDecoderWire(t *testing.T) {
	for _, tc := range []struct {
		backend backendChoice
		enabled bool
	}{{mlxBackend, true}, {mlxBackend, false}, {bundledBackend, false}} {
		backend := tc.backend
		in, out, err := os.Pipe()
		testutil.NoError(t, err)
		w := modelWorker{input: out, lines: bufio.NewScanner(in), backend: backend, supportsDecoder: tc.enabled}
		d := &decoderLink{key: "17", preview: true}
		_, err = w.send(t.Context(), "19", []byte{1, 0}, RequestOptions{decoder: d})
		testutil.NoError(t, err)
		out.Close()
		buf, err := io.ReadAll(in)
		in.Close()
		testutil.NoError(t, err)
		for _, field := range []string{`"decode_owner":"17"`, `"preview":true`} {
			if strings.Contains(string(buf), field) != tc.enabled {
				t.Fatalf("wrong backend handoff: %s", buf)
			}
		}
	}
}

func TestMLXDecoderCounts(t *testing.T) {
	var d decoderLink
	for _, msg := range []string{`null`, `{"prefilled":8,"kv_reused":7}`, `{"guess_checked":2,"shadow_checked":3}`, `{"dflash_accepted":1}`, `{"guess_checked":-1}`, `{"dflash_failed":3}`} {
		d.record([]byte(msg))
		if d.stats.Reports != 0 {
			t.Fatal(msg)
		}
	}
	d.record([]byte(`{"kv_reused":113,"prefilled":113,"guess_checked":7,"guess_accepted":4,"shadow_checked":7,"dflash_proposed":14,"dflash_accepted":9}`))
	var combined DecoderStats
	combined.add(d.stats)
	combined.add(d.stats)
	if combined.Reports != 2 || combined.DFlashAccepted != 18 || combined.Prefilled != 226 || combined.GuessAccepted != 8 || combined.ShadowChecked != 14 {
		t.Fatal(combined)
	}
}

func TestMLXLargeAdmission(t *testing.T) {
	for _, n := range []uint64{0, 4, 8, 16, 32} {
		if mlxLargeMemorySupported(n<<30) != (n > 8) {
			t.Errorf("wrong admission for %d GiB", n)
		}
	}
}

func TestMLXLargeIsolatedWeights(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"bin", "model"} {
		testutil.NoError(t, os.Mkdir(filepath.Join(root, d), 0700))
	}
	testutil.NoError(t, os.WriteFile(filepath.Join(root, "bin", "python"), []byte("unused"), 0700))
	model, _ := RecommendedModel("qwen3-asr-1-7b")
	if mlxCommand("darwin", "arm64", root, model) != nil {
		t.Fatal("large reused the smaller model")
	}
	large := filepath.Join(filepath.Dir(root), "OfflineMLXLarge")
	testutil.NoError(t, os.Mkdir(large, 0700))
	cmd := mlxCommand("darwin", "arm64", root, model)
	if cmd == nil || cmd.Args[len(cmd.Args)-1] != large || !strings.Contains(strings.Join(cmd.Args[len(cmd.Args)-6:], " "), "qwen3-asr-1-7b") {
		t.Fatal("paired 1.7B weights bypassed")
	}
	if mlxCommand("darwin", "amd64", root, model) != nil {
		t.Fatal("Intel was rerouted")
	}
}

func TestMLXFinalPromptAndHints(t *testing.T) {
	for _, model := range []struct {
		id, size string
		n        int
	}{{"qwen3-asr-0-6b", "0.6B", 30}, {"qwen3-asr-1-7b", "1.7B", 500}} {
		ready := strings.NewReplacer("0.6B", model.size, "qwen3-asr-0-6b", model.id).Replace(strings.Replace(promptReady, `"protocol"`, mlxHello+`"decoder_prefix":1,"protocol"`, 1))
		for _, mode := range []string{"final", "aligned", "rolling", "prefetch", "gguf"} {
			w := modelWorker{backend: mlxBackend, lines: bufio.NewScanner(strings.NewReader(ready))}
			if mode == "gguf" {
				w.backend = bundledBackend
				w.lines = bufio.NewScanner(strings.NewReader(strings.Replace(promptReady, "0.6B", model.size, 1)))
			}
			testutil.NoError(t, w.ready(model.id))
			terms := RequestOptions{Prompt: "short", LocalContext: strings.Repeat("术语\n", 500) + "结尾"}
			if mode == "gguf" {
				if w.promptFor(terms) != "short" {
					t.Fatal("legacy budget bypassed")
				}
			} else {
				if w.promptFor(terms) != strings.TrimSuffix(strings.Repeat("术语\n", model.n), "\n") {
					t.Fatalf("%s wrong term budget", model.id)
				}
				for _, invalid := range []string{strings.Repeat("字", MaxContextChars+1), "<|audio_pad|>", "\xff", "\n"} {
					terms.LocalContext = invalid
					if w.promptFor(terms) != "" {
						t.Error("invalid local hints reached decoder")
					}
				}
			}
			input, output, e := os.Pipe()
			testutil.NoError(t, e)
			w.input = output
			o := RequestOptions{Prompt: "short"}
			if mode == "rolling" || mode == "aligned" || mode == "prefetch" {
				o.decoder = &decoderLink{preview: true, key: "1"}
				o.retainWindows = mode == "aligned"
				o.prefetch = mode == "prefetch"
			}
			_, e = w.send(t.Context(), "2", []byte{1, 0}, o)
			testutil.NoError(t, e)
			output.Close()
			b, e := io.ReadAll(input)
			input.Close()
			testutil.NoError(t, e)
			msg := map[string]any{}
			testutil.NoError(t, json.Unmarshal([]byte(strings.Split(string(b), "\n")[1]), &msg))
			switch mode {
			case "aligned":
				if msg["prompt"] != nil || msg["final_prompt"] != "short" || msg["retain_windows"] != true {
					t.Error("aligned caption lost isolated final prompt")
				}
			case "rolling":
				if msg["prompt"] != nil || msg["final_prompt"] != nil {
					t.Error("rolling caption received a dictionary")
				}
			case "prefetch":
				if msg["prompt"] != "short" || msg["prefetch"] != true {
					t.Error("idle prefill lost prompt or changed into foreground")
				}
			default:
				if msg["prompt"] != "short" || msg["final_prompt"] != nil {
					t.Error("wrong final")
				}
			}
		}
	}
}
