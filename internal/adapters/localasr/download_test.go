// [INPUT] Isolated HTTPS responses for pinned catalog model files.
// [OUTPUT] Regression coverage for safe download, verification and removal.
// [POS] Local ASR download tests. Update CLAUDE.md when the covered contract changes.
package localasr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func replaceRecommendedFiles(t *testing.T, id string, files []ModelFile) {
	t.Helper()
	index := slices.IndexFunc(recommendations, func(model Recommendation) bool { return model.ID == id })
	if index < 0 {
		t.Fatalf("recommended model %q not found", id)
	}
	original := recommendations[index]
	replacement := original
	replacement.Files = slices.Clone(files)
	recommendations[index] = replacement
	t.Cleanup(func() { recommendations[index] = original })
}

func downloadFiles(baseURL string, contents map[string][]byte) []ModelFile {
	files := make([]ModelFile, 0, len(contents))
	for name, contents := range contents {
		digest := sha256.Sum256(contents)
		files = append(files, ModelFile{
			Path: name, Bytes: int64(len(contents)), SHA256: hex.EncodeToString(digest[:]),
			DownloadURL: baseURL + "/" + name,
		})
	}
	slices.SortFunc(files, func(a, b ModelFile) int { return strings.Compare(a.Path, b.Path) })
	return files
}

func TestDownloadMultipleFilesReportsProgressAndCreatesReadyManifest(t *testing.T) {
	contents := map[string][]byte{
		"encoder.int8.onnx": []byte("encoder test weights"),
		"tokens.txt":        []byte("token list"),
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		data, ok := contents[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, contents)
	replaceRecommendedFiles(t, "sherpa-parakeet-tdt-v3", files)
	root := t.TempDir()
	var progress []DownloadProgress
	if err := DownloadWithClient(context.Background(), root, "sherpa-parakeet-tdt-v3", server.Client(), func(value DownloadProgress) {
		progress = append(progress, value)
	}); err != nil {
		t.Fatal(err)
	}

	var total int64
	for _, file := range files {
		total += file.Bytes
		path := filepath.Join(root, "sherpa-parakeet-tdt-v3", file.Path)
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(contents[file.Path]) {
			t.Fatalf("downloaded %q = %q, %v", file.Path, got, err)
		}
		digest := sha256.Sum256(got)
		if hex.EncodeToString(digest[:]) != file.SHA256 {
			t.Fatalf("downloaded %q has wrong SHA-256", file.Path)
		}
	}
	if len(progress) == 0 {
		t.Fatal("download did not report progress")
	}
	var previousBytes int64
	var previousPercent int
	for _, value := range progress {
		if value.ModelID != "sherpa-parakeet-tdt-v3" || value.TotalBytes != total ||
			value.DownloadedBytes < previousBytes || value.Percent < previousPercent ||
			value.DownloadedBytes < 0 || value.DownloadedBytes > total || value.Percent < 0 || value.Percent > 100 {
			t.Fatalf("invalid or decreasing progress: %+v after %d bytes / %d%%", value, previousBytes, previousPercent)
		}
		previousBytes, previousPercent = value.DownloadedBytes, value.Percent
	}
	if last := progress[len(progress)-1]; last.DownloadedBytes != total || last.Percent != 100 {
		t.Fatalf("final progress = %+v, want %d bytes / 100%%", last, total)
	}

	manifestPath := filepath.Join(root, "sherpa-parakeet-tdt-v3", "plugin.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "download_url") {
		t.Fatalf("download-only URLs leaked into plugin.json: %s", raw)
	}
	var manifest Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "sherpa-parakeet-tdt-v3" || manifest.Transport != managedTransport || len(manifest.ModelFiles) != len(files) {
		t.Fatalf("generated manifest = %+v", manifest)
	}
	got, err := Inspect(context.Background(), root)
	if err != nil {
		t.Fatalf("Inspect after download: %v", err)
	}
	index := slices.IndexFunc(got.Models, func(model ModelChoice) bool { return model.ID == manifest.ID })
	if index < 0 || !got.Models[index].Installed || !got.Models[index].Ready || got.Plugin == nil || got.Plugin.ID != manifest.ID {
		t.Fatalf("downloaded recommendation is not ready: %+v", got)
	}
}

func TestDownloadSkipsExistingValidFile(t *testing.T) {
	contents := []byte("already verified")
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write(contents)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	directory := filepath.Join(root, "whisper-tiny")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, files[0].Path)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	if err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatalf("valid file was downloaded again: %d requests", requests.Load())
	}
	choice, err := Inspect(t.Context(), root)
	if err != nil || choice.Plugin == nil || choice.Plugin.Transport != managedTransport {
		t.Fatalf("completion with existing weights returned %+v, %v", choice.Plugin, err)
	}
	manifest := filepath.Join(directory, "plugin.json")
	broken := []byte("{")
	if err := os.WriteFile(manifest, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if err := DownloadWithClient(t.Context(), root, "whisper-tiny", server.Client(), nil); !errors.Is(err, ErrManifest) {
		t.Fatalf("invalid existing manifest returned %v", err)
	}
	if raw, err := os.ReadFile(manifest); err != nil || !bytes.Equal(raw, broken) {
		t.Fatalf("invalid existing manifest was replaced: %q, %v", raw, err)
	}
}

func TestDownloadPreservesExistingImportedFilesAndManifest(t *testing.T) {
	catalogContents := []byte("catalog model weights")
	importedContents := []byte("user imported model weights")
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write(catalogContents)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": catalogContents})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	directory := filepath.Join(root, "whisper-tiny")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	modelFile := filepath.Join(directory, files[0].Path)
	if err := os.WriteFile(modelFile, importedContents, 0600); err != nil {
		t.Fatal(err)
	}
	custom := Manifest{
		ID: "whisper-tiny", DisplayName: "My imported model", Transport: "local_http",
		Endpoint: "http://127.0.0.1:9001/custom/audio/transcriptions", Model: "custom-model",
		SampleRate: SampleRate, ModelFiles: []ModelFile{{Path: files[0].Path, Bytes: int64(len(importedContents))}},
	}
	manifestPath := filepath.Join(directory, "plugin.json")
	manifestBytes, err := json.Marshal(custom)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, manifestBytes, 0600); err != nil {
		t.Fatal(err)
	}
	manifestBefore, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil); err == nil {
		t.Fatal("download replaced a manually imported model file")
	}
	got, err := os.ReadFile(modelFile)
	if err != nil || !bytes.Equal(got, importedContents) {
		t.Fatalf("imported file after download = %q, %v", got, err)
	}
	manifestAfter, err := os.ReadFile(manifestPath)
	if err != nil || !bytes.Equal(manifestAfter, manifestBefore) {
		t.Fatalf("custom manifest after download = %q, %v", manifestAfter, err)
	}
	if requests.Load() != 0 {
		t.Fatalf("download requested catalog data before detecting the existing import: %d requests", requests.Load())
	}
}

func TestDownloadCancellationRemovesTemporaryFile(t *testing.T) {
	var started, stopped atomic.Bool
	var requests atomic.Int32
	startedCh := make(chan struct{})
	stoppedCh := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > 1 {
			_, _ = w.Write(bytesOf('x', 1024))
			return
		}
		started.Store(true)
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytesOf('x', 512))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(startedCh)
		<-r.Context().Done()
		stopped.Store(true)
		close(stoppedCh)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": bytesOf('x', 1024)})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	progressed := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		result <- DownloadWithClient(ctx, root, "whisper-tiny", server.Client(), func(value DownloadProgress) {
			if value.DownloadedBytes > 0 {
				select {
				case progressed <- struct{}{}:
				default:
				}
			}
		})
	}()
	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("download request did not start")
	}
	select {
	case <-progressed:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not report consumed response bytes")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled download error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled download did not return")
	}
	select {
	case <-stoppedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not observe cancellation")
	}
	if !started.Load() || !stopped.Load() {
		t.Fatal("cancellation fixture did not complete its request lifecycle")
	}
	if err := assertNoDownloadTemporaryFiles(t, root, "whisper-tiny"); err != nil {
		t.Fatalf("temporary files remain after cancellation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "whisper-tiny", files[0].Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled download polluted target file: %v", err)
	}
	if err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil); err != nil {
		t.Fatalf("retry after cancellation: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "whisper-tiny", files[0].Path)); err != nil || !bytes.Equal(got, bytesOf('x', 1024)) {
		t.Fatalf("retried model = %d bytes, %v", len(got), err)
	}
	if err := assertNoDownloadTemporaryFiles(t, root, "whisper-tiny"); err != nil {
		t.Fatalf("temporary files remain after retry: %v", err)
	}
}

func TestConcurrentDownloadsUseIndependentTemporaryFiles(t *testing.T) {
	contents := []byte("shared verified model")
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		_, _ = w.Write(contents)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil)
		}()
	}
	for range 2 {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("both concurrent download requests did not start")
		}
	}
	close(release)
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Errorf("concurrent download failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent download did not finish")
		}
	}
	got, err := os.ReadFile(filepath.Join(root, "whisper-tiny", files[0].Path))
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("concurrent download result = %q, %v", got, err)
	}
	installed, err := Inspect(context.Background(), root)
	if err != nil || installed.Plugin == nil || installed.Plugin.ID != "whisper-tiny" {
		t.Fatalf("concurrent downloads did not leave a ready manifest: %+v, %v", installed, err)
	}
	if err := assertNoDownloadTemporaryFiles(t, root, "whisper-tiny"); err != nil {
		t.Fatalf("temporary files remain after concurrent downloads: %v", err)
	}
}

func TestDownloadFailureCleansTemporaryFileAndCanRetry(t *testing.T) {
	contents := []byte("retryable model contents")
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(contents)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	if err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil); err == nil {
		t.Fatal("first failed download unexpectedly succeeded")
	}
	if err := assertNoDownloadTemporaryFiles(t, root, "whisper-tiny"); err != nil {
		t.Fatalf("temporary files remain after failed download: %v", err)
	}
	if err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil); err != nil {
		t.Fatalf("retry after HTTP failure: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(root, "whisper-tiny", files[0].Path)); err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("retried model = %q, %v", got, err)
	}
}

func TestDownloadRejectsSHA256MismatchAndCleansTemporaryFile(t *testing.T) {
	contents := []byte("wrong digest")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(contents)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	files[0].SHA256 = strings.Repeat("0", 64)
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "sha-256") {
		t.Fatalf("SHA mismatch error = %v", err)
	}
	assertNoDownloadOutput(t, root, "whisper-tiny", files[0].Path)
}

func TestDownloadRejectsOversizedResponseAndCleansTemporaryFile(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "four")
	}))
	defer server.Close()
	payload := []byte("123")
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": payload})
	digest := sha256.Sum256(payload)
	files[0].SHA256 = hex.EncodeToString(digest[:])
	files[0].Bytes = 3
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "size") {
		t.Fatalf("oversized response error = %v", err)
	}
	assertNoDownloadOutput(t, root, "whisper-tiny", files[0].Path)
}

func TestDownloadRejectsPlainHTTP(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "payload")
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": []byte("payload")})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	if DownloadSupported("whisper-tiny") {
		t.Fatal("plain HTTP model was reported as downloadable")
	}
	err := DownloadWithClient(context.Background(), t.TempDir(), "whisper-tiny", server.Client(), nil)
	if err == nil || requests.Load() != 0 {
		t.Fatalf("plain HTTP was not rejected before request: err=%v requests=%d", err, requests.Load())
	}
}

func TestDownloadFollowsHTTPSRedirect(t *testing.T) {
	contents := []byte("redirected model bytes")
	var requests atomic.Int32
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		name := filepath.Base(r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/redirect/") {
			http.Redirect(w, r, server.URL+"/asset/"+name, http.StatusFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/asset/") {
			_, _ = w.Write(contents)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	files := downloadFiles(server.URL+"/redirect", map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	if err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatalf("request count after HTTPS redirect = %d, want 2", requests.Load())
	}
	got, err := os.ReadFile(filepath.Join(root, "whisper-tiny", files[0].Path))
	if err != nil || string(got) != string(contents) {
		t.Fatalf("redirected model = %q, %v", got, err)
	}
}

func TestDownloadRejectsHTTPSRedirectToPlainHTTP(t *testing.T) {
	var plaintextRequests atomic.Int32
	plainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plaintextRequests.Add(1)
		_, _ = io.WriteString(w, "payload")
	}))
	defer plainServer.Close()
	redirectServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plainServer.URL, http.StatusFound)
	}))
	defer redirectServer.Close()
	files := downloadFiles(redirectServer.URL, map[string][]byte{"ggml-tiny-q5_1.bin": []byte("payload")})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	err := DownloadWithClient(context.Background(), root, "whisper-tiny", redirectServer.Client(), nil)
	if err == nil || plaintextRequests.Load() != 0 {
		t.Fatalf("redirect was followed: err=%v plaintext requests=%d", err, plaintextRequests.Load())
	}
	assertNoDownloadOutput(t, root, "whisper-tiny", files[0].Path)
}

func TestDownloadSupportedMatchesPinnedDirectDownloadURLs(t *testing.T) {
	for _, model := range RecommendedModels() {
		if !DownloadSupported(model.ID) {
			t.Errorf("DownloadSupported(%q) = false for a built-in model", model.ID)
		}
	}
	if DownloadSupported("../../outside") || DownloadSupported("unknown-model") {
		t.Fatal("unknown or path-traversing model was reported as downloadable")
	}

	for id, wantCommit := range map[string]string{
		"whisper-tiny":            "5359861c739e955e79d9a303bcbc70fb988958b1",
		"whisper-base":            "5359861c739e955e79d9a303bcbc70fb988958b1",
		"whisper-small":           "5359861c739e955e79d9a303bcbc70fb988958b1",
		"whisper-medium":          "5359861c739e955e79d9a303bcbc70fb988958b1",
		"whisper-large-v3-turbo":  "5359861c739e955e79d9a303bcbc70fb988958b1",
		"whisper-large-v3":        "5359861c739e955e79d9a303bcbc70fb988958b1",
		"qwen3-asr-0-6b":          "e6744a19008a6296a361d58868077101e85d210b",
		"qwen3-asr-1-7b":          "81e2423d24073cdeeccb5951df16accc89e075a2",
		"sherpa-sensevoice-small": "8383e9e195c9159795370bcc46613f49aeb98134",
		"sherpa-parakeet-tdt-v3":  "ed5d745623472f97cfc2e6c2916ee248798fc5a8",
	} {
		model, _ := RecommendedModel(id)
		for _, file := range model.Files {
			if !strings.Contains(file.DownloadURL, "/resolve/"+wantCommit+"/") {
				t.Errorf("%s %s URL is not pinned to %s: %q", id, file.Path, wantCommit, file.DownloadURL)
			}
		}
	}
}

func TestRemoveUsesTrashOnlyForUnmodifiedModelDirectory(t *testing.T) {
	root := t.TempDir()
	id := "whisper-tiny"
	contents := []byte("verified catalog fixture")
	files := downloadFiles("https://models.example", map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	replaceRecommendedFiles(t, id, files)
	directory := filepath.Join(root, id)
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	model, ok := RecommendedModel(id)
	if !ok {
		t.Fatal(id)
	}
	if err := writeManifestIfMissing(t.Context(), directory, model); err != nil {
		t.Fatal(err)
	}
	for _, file := range model.Files {
		if err := os.WriteFile(filepath.Join(directory, file.Path), contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "selected"), []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(directory, "personal.txt")
	if err := os.WriteFile(extra, nil, 0600); err != nil {
		t.Fatal(err)
	}
	trash := func(path string) error {
		if path != directory {
			t.Fatalf("unexpected trash path %q", path)
		}
		return os.Rename(path, filepath.Join(root, "mock-trash"))
	}
	if err := Remove(context.Background(), root, id, trash); err == nil {
		t.Fatal("moved extra user files")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := Remove(context.Background(), root, id, func(string) error { return os.ErrPermission }); err == nil {
		t.Fatal("ignored trash failure")
	}
	if _, err := os.Stat(filepath.Join(root, "selected")); err != nil {
		t.Fatal("trash failure cleared selection")
	}
	if err := Remove(context.Background(), root, id, trash); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "selected")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale selection")
	}
	if _, err := os.Stat(filepath.Join(root, "mock-trash", "plugin.json")); err != nil {
		t.Fatal("no restorable copy")
	}
}

func TestRemovePreservesModifiedCatalogAsset(t *testing.T) {
	root := t.TempDir()
	id := "whisper-tiny"
	contents := []byte("verified catalog fixture")
	files := downloadFiles("https://models.example", map[string][]byte{"ggml-tiny-q5_1.bin": contents})
	replaceRecommendedFiles(t, id, files)
	directory := filepath.Join(root, id)
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	model, _ := RecommendedModel(id)
	if err := writeManifestIfMissing(t.Context(), directory, model); err != nil {
		t.Fatal(err)
	}
	modelPath := filepath.Join(directory, files[0].Path)
	modified := []byte("user modified this file")
	if err := os.WriteFile(modelPath, modified, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "selected"), []byte(id), 0600); err != nil {
		t.Fatal(err)
	}
	trashCalled := false
	err := Remove(context.Background(), root, id, func(string) error {
		trashCalled = true
		return nil
	})
	if err == nil || trashCalled {
		t.Fatalf("Remove accepted a modified catalog asset: err=%v trash=%v", err, trashCalled)
	}
	if got, err := os.ReadFile(modelPath); err != nil || !bytes.Equal(got, modified) {
		t.Fatalf("modified asset after Remove = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, "selected")); err != nil {
		t.Fatalf("selection was changed after refused removal: %v", err)
	}
}

func TestRemoveRejectsPathTraversal(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "outside-model")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	if err := Remove(context.Background(), root, "../outside-model", os.Remove); err == nil {
		t.Fatal("path traversal model ID was accepted")
	}
	if info, err := os.Stat(outside); err != nil || !info.IsDir() {
		t.Fatalf("path traversal removed outside directory: %v", err)
	}
}

func TestDownloadAndRemoveRequireAbsoluteRoot(t *testing.T) {
	if err := Download(context.Background(), "relative-root", "whisper-tiny", nil); err == nil {
		t.Fatal("download accepted a relative root")
	}
	if err := Remove(context.Background(), "relative-root", "whisper-tiny", os.Remove); err == nil {
		t.Fatal("remove accepted a relative root")
	}
}

func assertNoDownloadOutput(t *testing.T, root, modelID, file string) {
	t.Helper()
	directory := filepath.Join(root, modelID)
	for _, name := range []string{file, "plugin.json"} {
		if _, err := os.Stat(filepath.Join(directory, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected output %q after failed download: %v", name, err)
		}
	}
	if err := assertNoDownloadTemporaryFiles(t, root, modelID); err != nil {
		t.Errorf("temporary file remains after failed download: %v", err)
	}
}

func assertNoDownloadTemporaryFiles(t *testing.T, root, modelID string) error {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, modelID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".download-") {
			return fmt.Errorf("found %q", entry.Name())
		}
	}
	return nil
}

func bytesOf(value byte, count int) []byte {
	return bytes.Repeat([]byte{value}, count)
}

func TestDownloadErrorIncludesModelAndFile(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	files := downloadFiles(server.URL, map[string][]byte{"ggml-tiny-q5_1.bin": []byte("missing")})
	replaceRecommendedFiles(t, "whisper-tiny", files)
	root := t.TempDir()
	err := DownloadWithClient(context.Background(), root, "whisper-tiny", server.Client(), nil)
	if err == nil || !strings.Contains(err.Error(), "whisper-tiny") || !strings.Contains(err.Error(), files[0].Path) {
		t.Fatalf("download error lacks model/file context: %v", err)
	}
	assertNoDownloadOutput(t, root, "whisper-tiny", files[0].Path)
}
