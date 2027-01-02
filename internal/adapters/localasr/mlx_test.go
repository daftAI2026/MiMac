// [INPUT] Synthetic managed models, staged workers and their handshake.
// [OUTPUT] Route selection, capability separation and failover before PCM.
// [POS] MLX is optional. Routine tests require neither a Python runtime nor a model.
package localasr

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func sha256Hex(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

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

func TestMLXReadyBindsDFlashWorkerIdentity(t *testing.T) {
	base := strings.Replace(promptReady, `"protocol"`, mlxHello+`"dflash_requested":false,"dflash_loaded":false,"protocol"`, 1)
	for _, tc := range []struct {
		name      string
		requested bool
		reply     string
		valid     bool
	}{
		{"disabled", false, base, true},
		{"enabled", true, strings.Replace(base, `"dflash_requested":false,"dflash_loaded":false`, `"dflash_requested":true,"dflash_loaded":true`, 1), true},
		{"wrong request identity", true, base, false},
		{"not loaded remains optional", true, strings.Replace(base, `"dflash_requested":false,"dflash_loaded":false`, `"dflash_requested":true,"dflash_loaded":false`, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := modelWorker{backend: mlxBackend, lines: bufio.NewScanner(strings.NewReader(tc.reply))}
			err := w.readyWithOptions("qwen3-asr-0-6b", tc.requested)
			if (err == nil) != tc.valid {
				t.Fatalf("DFlash handshake ready=%v, want valid=%v", err, tc.valid)
			}
		})
	}
}

func TestDFlashChoiceCannotReplaceAnActivePressWorker(t *testing.T) {
	model, _ := RecommendedModel("qwen3-asr-0-6b")
	plugin := &Plugin{Path: filepath.Join(t.TempDir(), model.ID, "plugin.json"), Manifest: model.ManagedManifest()}
	load := &workerLoad{plugin: plugin, model: model, dflashEnabled: false}
	r := &Runtime{load: load, presses: 1}
	if _, _, err := r.beginPressWithOptions(t.Context(), plugin, model, true); !errors.Is(err, ErrWorkerConfigurationConflict) {
		t.Fatalf("option change did not preserve active worker: %v", err)
	}
	if r.load != load || r.presses != 1 || load.dflashEnabled {
		t.Fatal("new DFlash setting mutated the active press")
	}
}

func TestMLXExternalCatalogAndIndependentDirectories(t *testing.T) {
	for _, tc := range []struct {
		id                        string
		main, draft, vad          []ModelFile
		memoryGated, downloadable bool
	}{
		{"qwen3-asr-0-6b", mlxMainFiles("qwen3-asr-0-6b"), mlxDraftFiles("qwen3-asr-0-6b"), mlxVADFiles(), false, true},
		{"qwen3-asr-1-7b", mlxMainFiles("qwen3-asr-1-7b"), mlxDraftFiles("qwen3-asr-1-7b"), mlxVADFiles(), true, true},
	} {
		if len(tc.main) != 9 || len(tc.draft) != 2 || len(tc.vad) != 2 ||
			mlxModelMemoryGated(tc.id) != tc.memoryGated || MLXDownloadSupported(tc.id, MLXAssetMain) != tc.downloadable {
			t.Fatalf("unexpected fixed MLX catalog for %s: main=%d draft=%d vad=%d", tc.id, len(tc.main), len(tc.draft), len(tc.vad))
		}
		for _, files := range [][]ModelFile{tc.main, tc.draft, tc.vad} {
			if err := validatePinnedFiles(files, false); err != nil {
				t.Fatalf("invalid pinned MLX files for %s: %v", tc.id, err)
			}
		}
	}
	if MLXDownloadSupported("qwen3-asr-0-6b", MLXAssetDraft) != true ||
		MLXDownloadSupported("qwen3-asr-0-6b", MLXAssetVAD) != true ||
		MLXDownloadSupported("qwen3-asr-0-6b", MLXAssetKind("other")) {
		t.Fatal("MLX components are not independently catalogued")
	}
}

func TestMLXExternalDirectoryValidation(t *testing.T) {
	data := []byte("pinned file")
	files := []ModelFile{{Path: "weights.bin", Bytes: int64(len(data)), SHA256: sha256Hex(data)}}
	root := t.TempDir()
	dir := filepath.Join(root, "model")
	testutil.NoError(t, os.Mkdir(dir, 0700))
	testutil.NoError(t, os.WriteFile(filepath.Join(dir, "weights.bin"), data, 0600))
	if err := verifyMLXDirectory(t.Context(), dir, files); err != nil {
		t.Fatalf("valid external directory: %v", err)
	}
	if err := verifyMLXDirectory(t.Context(), dir, []ModelFile{{Path: "weights.bin", Bytes: int64(len(data)), SHA256: strings.Repeat("0", 64)}}); err == nil {
		t.Fatal("same-size corrupt external weight was accepted")
	}
	testutil.NoError(t, os.Remove(filepath.Join(dir, "weights.bin")))
	testutil.NoError(t, os.Symlink(filepath.Join(root, "missing"), filepath.Join(dir, "weights.bin")))
	if err := verifyMLXDirectory(t.Context(), dir, files); err == nil {
		t.Fatal("symlinked external weight was accepted")
	}
}

func TestMLXCommandUsesOnlyAppRuntimeAndSkipsDisabledDraft(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"bin", "model", "draft", "vad"} {
		testutil.NoError(t, os.Mkdir(filepath.Join(root, dir), 0700))
	}
	python := filepath.Join(root, "bin", "python")
	testutil.NoError(t, os.WriteFile(python, []byte("unused"), 0700))
	model, _ := RecommendedModel("qwen3-asr-0-6b")
	for _, enabled := range []bool{false, true} {
		cmd := mlxCommandForAssets("darwin", "arm64", root, filepath.Join(root, "model"), filepath.Join(root, "draft"), filepath.Join(root, "vad"), model, enabled)
		if cmd == nil || cmd.Path != python {
			t.Fatalf("command did not use signed app runtime: %#v", cmd)
		}
		args := strings.Join(cmd.Args, " ")
		if strings.Contains(args, "--dflash-enabled true") != enabled || strings.Contains(args, "--dflash-enabled false") == enabled ||
			!strings.Contains(args, filepath.Join(root, "model")) || !strings.Contains(args, filepath.Join(root, "vad")) {
			t.Fatalf("wrong MLX asset args: %q", args)
		}
		if strings.Contains(args, filepath.Join(root, "draft")) != enabled {
			t.Fatalf("disabled draft path was passed to worker: %q", args)
		}
	}
	outside := t.TempDir()
	testutil.NoError(t, os.Mkdir(filepath.Join(outside, "bin"), 0700))
	testutil.NoError(t, os.WriteFile(filepath.Join(outside, "bin", "python"), []byte("unused"), 0700))
	if cmd := mlxCommandForAssets("darwin", "arm64", outside, filepath.Join(root, "model"), "", "", model, false); cmd == nil || cmd.Path != filepath.Join(outside, "bin", "python") {
		t.Fatal("app resource root did not control the interpreter path")
	}
}

func TestMLXInspectRetainsGGUFAndExternalStatusSeparately(t *testing.T) {
	choice := ModelChoice{
		ID: "qwen3-asr-0-6b", Installed: true, Ready: true,
		GGUFInstalled: false, GGUFReady: false,
		MLX: MLXModelStatus{Supported: true, RuntimeReady: true, BackendReady: true,
			Main: MLXAssetStatus{Source: MLXAssetSourceExternal, Present: true, Verified: true},
			VAD:  MLXAssetStatus{Source: MLXAssetSourceBundle, Present: true, Verified: true}},
	}
	if !choice.Ready || choice.GGUFReady || !choice.MLX.BackendReady || choice.MLX.Main.Source != MLXAssetSourceExternal || choice.MLX.VAD.Source != MLXAssetSourceBundle {
		t.Fatal("aggregate readiness lost backend or asset provenance")
	}
}

func stageSyntheticMLXRoute(t *testing.T, reply string) (*Runtime, *Plugin, string, Recommendation) {
	t.Helper()
	modelID := "qwen3-asr-0-6b"
	gguf := []byte("small GGUF fixture")
	modelFiles := []ModelFile{{Path: "fixture.gguf", Bytes: int64(len(gguf)), SHA256: sha256Hex(gguf), DownloadURL: "https://models.example/fixture.gguf"}}
	replaceRecommendedFiles(t, modelID, modelFiles)
	original := mlxPinnedModels[modelID]
	modified := original
	mlxWeights := []byte("small MLX fixture")
	modified.main = []ModelFile{{Path: "weights.bin", Bytes: int64(len(mlxWeights)), SHA256: sha256Hex(mlxWeights)}}
	mlxPinnedModels[modelID] = modified
	t.Cleanup(func() { mlxPinnedModels[modelID] = original })

	model, _ := RecommendedModel(modelID)
	resources := t.TempDir()
	modelRoot := t.TempDir()
	modelDir := filepath.Join(modelRoot, modelID)
	testutil.NoError(t, os.Mkdir(modelDir, 0700))
	testutil.NoError(t, os.WriteFile(filepath.Join(modelDir, "fixture.gguf"), gguf, 0600))
	plugin := &Plugin{Path: filepath.Join(modelDir, "plugin.json"), Manifest: model.ManagedManifest()}
	writeManifest(t, plugin.Path, plugin.Manifest)

	for _, dir := range []string{"OfflineMLX/bin", "OfflineMLX/model", "OfflineASR"} {
		testutil.NoError(t, os.MkdirAll(filepath.Join(resources, dir), 0700))
	}
	testutil.NoError(t, os.WriteFile(filepath.Join(resources, "OfflineMLX/model/weights.bin"), mlxWeights, 0600))
	write := func(path, output string) {
		t.Helper()
		testutil.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho '"+output+"'\nread line\n"), 0700))
	}
	write(filepath.Join(resources, "OfflineASR/speech"), legacyReady)
	python := filepath.Join(resources, "OfflineMLX/bin/python")
	write(python, reply)
	return NewRuntime(resources, nil), plugin, python, model
}

func mlxReadyReply() string {
	return strings.Replace(promptReady, `"protocol":3`, `"backend":"mlx","model_id":"qwen3-asr-0-6b","dflash_requested":false,"dflash_loaded":false,"protocol":3`, 1)
}

// Isolate command-line construction from asset verification in platform tests.
func mlxCommand(goos, arch, root string, model Recommendation) *exec.Cmd {
	main := filepath.Join(root, "model")
	if model.ID == "qwen3-asr-1-7b" {
		main = mlxBundleDirectory(filepath.Dir(root), model.ID, MLXAssetMain)
	}
	return mlxCommandForAssets(goos, arch, root, main, "", "", model, false)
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
	r, plugin, python, model := stageSyntheticMLXRoute(t, mlxReadyReply())
	defer r.Close()
	load := &workerLoad{plugin: plugin, model: model}
	w, err := r.start(t.Context(), load, r.mlxDirectory(load))
	if err != nil || w == nil || w.backend != mlxBackend || load.pin != mlxBackend {
		t.Fatalf("automatic route = %v / %v, pin=%d", w, err, load.pin)
	}
	w.close()
	load.pin = mlxBackend
	testutil.NoError(t, os.WriteFile(python, []byte("#!/bin/sh\necho '"+legacyReady+"'\nread line\n"), 0700))
	if w, err := r.start(t.Context(), load, r.mlxDirectory(load)); err == nil || w != nil {
		t.Fatal("recovered MLX request silently switched backends")
	}
	load.pin = bundledBackend
	w, err = r.start(t.Context(), load, "")
	if err != nil || w == nil || w.backend != bundledBackend {
		t.Fatalf("explicit GGUF pin failed: %v", err)
	}
	w.close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if w, err := r.start(ctx, load, ""); !errors.Is(err, context.Canceled) || w != nil {
		t.Fatal("cancelled launch retried")
	}
}

func TestPackagedMLXRoute(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("native arm64")
	}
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
			r, plugin, python, model := stageSyntheticMLXRoute(t, mlxReadyReply())
			defer r.Close()
			switch tc.mode {
			case "wrong_identity":
				testutil.NoError(t, os.WriteFile(python, []byte("#!/bin/sh\necho '"+legacyReady+"'\nread line\n"), 0700))
			case "missing":
				testutil.NoError(t, os.Remove(python))
			case "symlink":
				testutil.NoError(t, os.Remove(python))
				testutil.NoError(t, os.Symlink(filepath.Join(r.resources, "OfflineASR/speech"), python))
			}
			load := r.warm(t.Context(), plugin, model)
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

func TestMLXOnlyBundledReceiptFlowsThroughInspectWarmAndOpen(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" || !mlxHostSupported() {
		t.Skip("requires supported macOS arm64")
	}
	r, plugin, _, model := stageSyntheticMLXRoute(t, mlxReadyReply())
	defer r.Close()
	testutil.NoError(t, os.Remove(plugin.Path))
	root := filepath.Dir(filepath.Dir(plugin.Path))
	testutil.NoError(t, os.Remove(filepath.Join(root, model.ID, "fixture.gguf")))
	catalog, err := InspectWithResources(t.Context(), root, r.resources)
	if err != nil || catalog.Plugin == nil || catalog.SelectedID != model.ID {
		t.Fatalf("bundled MLX-only inspect = %+v, %v", catalog, err)
	}
	index := slices.IndexFunc(catalog.Models, func(choice ModelChoice) bool { return choice.ID == model.ID })
	if index < 0 {
		t.Fatal("missing MLX choice")
	}
	choice := catalog.Models[index]
	if !choice.Ready || choice.GGUFReady || choice.MLX.Main.Source != MLXAssetSourceBundle || !choice.MLX.BackendReady {
		t.Fatalf("bundle-only choice = %+v", choice)
	}
	verified, err := InspectModelWithResources(t.Context(), root, r.resources, model.ID)
	if err != nil || verified == nil || !verified.IsManaged() {
		t.Fatalf("bundle-only model inspect = %+v, %v", verified, err)
	}
	if err := r.WarmVerifiedWithOptions(t.Context(), verified, RequestOptions{}); err != nil {
		t.Fatal(err)
	}
	recognizer, err := r.OpenVerifiedWithOptions(t.Context(), verified, RequestOptions{})
	if err != nil || recognizer == nil {
		t.Fatalf("bundle-only open = %v, %v", recognizer, err)
	}
	testutil.NoError(t, recognizer.Close())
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
