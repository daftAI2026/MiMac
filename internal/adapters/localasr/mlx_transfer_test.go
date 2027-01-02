// [INPUT] Isolated HTTPS fixtures for independent model and shared VAD data.
// [OUTPUT] Resume, negative paths, and deletion isolation for verified data.
// [POS] Adapter-level installer. No production service or model required.
package localasr

import (
	"context"
	"errors"
	"mimac.local/mimac/internal/testutil"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestMLXAssetTransferResumesAndVerifiesBeforeSelection(t *testing.T) {
	const id = "qwen3-asr-0-6b"
	var requests atomic.Int32
	var bad atomic.Bool
	bad.Store(true)
	data := map[string][]byte{"a.bin": []byte("first"), "b.bin": []byte("second")}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if bad.Load() && r.URL.Path == "/b.bin" {
			_, _ = w.Write([]byte("broken"))
			return
		}
		_, _ = w.Write(data[filepath.Base(r.URL.Path)])
	}))
	defer server.Close()
	original := mlxPinnedModels[id]
	defer func() { mlxPinnedModels[id] = original }()
	model := original
	model.main = downloadFiles(server.URL, data)
	mlxPinnedModels[id] = model
	root := filepath.Join(t.TempDir(), "models")
	run := func(ctx context.Context) error {
		return DownloadMLXWithClient(ctx, root, id, MLXAssetMain, server.Client(), nil)
	}
	if err := run(t.Context()); err == nil {
		t.Fatal("bad checksum accepted")
	}
	dir := mlxDataDirectory(root, id, MLXAssetMain)
	if b, err := os.ReadFile(filepath.Join(dir, "a.bin")); err != nil || string(b) != "first" {
		t.Fatal("completed file was discarded", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid file was published")
	}
	bad.Store(false)
	testutil.NoError(t, run(t.Context()))
	testutil.NoError(t, run(t.Context()))
	if got := requests.Load(); got != 3 {
		t.Fatalf("unexpected requests: %d", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(run(ctx), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
	if _, err := os.Stat(filepath.Join(root, "selected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("transfer selected a model")
	}
	if _, err := os.Stat(mlxDataDirectory(root, id, MLXAssetDraft)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("transfer installed unrequested draft")
	}
}

func TestMLXAssetTransferProtectsSharedVADAndRedirectedParent(t *testing.T) {
	const id = "qwen3-asr-0-6b"
	root := t.TempDir()
	files := downloadFiles("https://models.example", map[string][]byte{"model.bin": []byte("verified")})
	original := mlxPinnedVAD
	mlxPinnedVAD = files
	defer func() { mlxPinnedVAD = original }()
	dir, err := prepareMLXDirectory(root, id, MLXAssetVAD)
	testutil.NoError(t, err)
	testutil.NoError(t, os.WriteFile(filepath.Join(dir, "model.bin"), []byte("verified"), 0600))
	tried := false
	remove := func() error {
		return RemoveMLXAsset(t.Context(), root, id, MLXAssetVAD, func(path string) error {
			tried = true
			if path != dir {
				t.Fatal("wrong trash path")
			}
			return nil
		})
	}
	other := mlxDataDirectory(root, "qwen3-asr-1-7b", MLXAssetMain)
	testutil.NoError(t, os.MkdirAll(other, 0700))
	testutil.NoError(t, os.WriteFile(filepath.Join(other, "model.safetensors"), []byte("in use"), 0600))
	if err := remove(); err == nil || tried {
		t.Error("allowed deletion while a second model uses the detector")
	}
	testutil.NoError(t, os.RemoveAll(other))
	tried = false
	testutil.NoError(t, remove())
	if !tried {
		t.Error("sole installation cannot remove its own optional VAD")
	}
	testutil.NoError(t, os.Rename(filepath.Join(root, "MLX"), filepath.Join(root, "other")))
	testutil.NoError(t, os.Symlink(filepath.Join(root, "other"), filepath.Join(root, "MLX")))
	tried = false
	if err := remove(); err == nil || tried {
		t.Error("redirected parent reached trash")
	}
}

func TestMLXAssetTransferRepairsCorruptInstalledFile(t *testing.T) {
	const id = "qwen3-asr-0-6b"
	want := []byte("verified")
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write(want)
	}))
	defer server.Close()

	original := mlxPinnedModels[id]
	defer func() { mlxPinnedModels[id] = original }()
	model := original
	model.main = downloadFiles(server.URL, map[string][]byte{"model.bin": want})
	mlxPinnedModels[id] = model

	root := filepath.Join(t.TempDir(), "models")
	dir, err := prepareMLXDirectory(root, id, MLXAssetMain)
	testutil.NoError(t, err)
	// Preserve the expected byte count so this exercises digest corruption,
	// not just a missing or truncated file.
	testutil.NoError(t, os.WriteFile(filepath.Join(dir, "model.bin"), []byte("corrupt!"), 0600))
	if err := DownloadMLXWithClient(t.Context(), root, id, MLXAssetMain, server.Client(), nil); err != nil {
		t.Fatalf("repair corrupt installed asset: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "model.bin"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("repaired asset = %q, %v", got, err)
	}
	if requests.Load() != 1 {
		t.Fatalf("corrupt asset repair requests = %d, want 1", requests.Load())
	}
}

func TestMLXAssetTransferCancelsMidstreamAndCanRetry(t *testing.T) {
	const id = "qwen3-asr-0-6b"
	want := []byte("verified model data")
	var requests atomic.Int32
	started := make(chan struct{})
	stopped := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Length", "19")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(want[:5])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(started)
			<-r.Context().Done()
			close(stopped)
			return
		}
		_, _ = w.Write(want)
	}))
	defer server.Close()

	original := mlxPinnedModels[id]
	defer func() { mlxPinnedModels[id] = original }()
	model := original
	model.main = downloadFiles(server.URL, map[string][]byte{"model.bin": want})
	mlxPinnedModels[id] = model

	root := filepath.Join(t.TempDir(), "models")
	ctx, cancel := context.WithCancel(t.Context())
	progressed := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		result <- DownloadMLXWithClient(ctx, root, id, MLXAssetMain, server.Client(), func(p DownloadProgress) {
			if p.DownloadedBytes > 0 {
				select {
				case progressed <- struct{}{}:
				default:
				}
			}
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("MLX download request did not start")
	}
	select {
	case <-progressed:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("MLX download did not consume response bytes")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled MLX download error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled MLX download did not return")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not observe MLX cancellation")
	}
	dir := mlxDataDirectory(root, id, MLXAssetMain)
	entries, err := os.ReadDir(dir)
	testutil.NoError(t, err)
	if len(entries) != 0 {
		t.Fatalf("cancelled MLX download left unverified files: %v", entries)
	}
	testutil.NoError(t, DownloadMLXWithClient(t.Context(), root, id, MLXAssetMain, server.Client(), nil))
	got, err := os.ReadFile(filepath.Join(dir, "model.bin"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("retried MLX asset = %q, %v", got, err)
	}
	if requests.Load() != 2 {
		t.Fatalf("MLX retry requests = %d, want 2", requests.Load())
	}
}

func TestMLXAssetComponentsDownloadAndReuseIndependently(t *testing.T) {
	const id = "qwen3-asr-0-6b"
	data := map[string][]byte{"main.bin": []byte("main"), "vad.bin": []byte("vad"), "draft.bin": []byte("draft")}
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write(data[filepath.Base(r.URL.Path)])
	}))
	defer server.Close()

	originalModel, originalVAD := mlxPinnedModels[id], mlxPinnedVAD
	defer func() { mlxPinnedModels[id], mlxPinnedVAD = originalModel, originalVAD }()
	model := originalModel
	model.main = downloadFiles(server.URL, map[string][]byte{"main.bin": data["main.bin"]})
	model.draft = downloadFiles(server.URL, map[string][]byte{"draft.bin": data["draft.bin"]})
	mlxPinnedModels[id] = model
	mlxPinnedVAD = downloadFiles(server.URL, map[string][]byte{"vad.bin": data["vad.bin"]})

	root := filepath.Join(t.TempDir(), "models")
	installed := make(map[MLXAssetKind]bool, 3)
	for _, asset := range []MLXAssetKind{MLXAssetVAD, MLXAssetDraft, MLXAssetMain} {
		testutil.NoError(t, DownloadMLXWithClient(t.Context(), root, id, asset, server.Client(), nil))
		installed[asset] = true
		for _, candidate := range []MLXAssetKind{MLXAssetMain, MLXAssetVAD, MLXAssetDraft} {
			dir := mlxDataDirectory(root, id, candidate)
			if installed[candidate] {
				if err := verifyMLXDirectory(t.Context(), dir, mlxFilesFor(id, candidate)); err != nil {
					t.Fatalf("installed %s asset did not verify: %v", candidate, err)
				}
			} else {
				if _, err := os.Stat(dir); err == nil {
					t.Fatalf("installing %s also created %s", asset, candidate)
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("inspect unrequested %s asset: %v", candidate, err)
				}
			}
		}
	}
	for _, asset := range []MLXAssetKind{MLXAssetMain, MLXAssetVAD, MLXAssetDraft} {
		testutil.NoError(t, DownloadMLXWithClient(t.Context(), root, id, asset, server.Client(), nil))
	}
	if requests.Load() != 3 {
		t.Fatalf("independent/reused MLX assets made %d requests, want 3", requests.Load())
	}
}
