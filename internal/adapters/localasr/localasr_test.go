// [INPUT] Catalog data, loopback HTTP and isolated model directories.
// [OUTPUT] Regression coverage for manifests, model selection and recognition.
// [POS] Local ASR adapter tests. Update CLAUDE.md when the covered contract changes.
package localasr

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pluginFixture(t *testing.T, manifest Manifest) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, manifest.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, filepath.Join(dir, "plugin.json"), manifest)
	return root
}

func writeManifest(t *testing.T, path string, m Manifest) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func httpManifest(endpoint string) Manifest {
	return Manifest{ID: "fixture", DisplayName: "Fixture", SampleRate: 16000,
		Transport: "local_http", Endpoint: endpoint + "/v1/audio/transcriptions"}
}

func fixtureAudio() []int16 {
	pcm := make([]int16, 16000)
	for i := range pcm {
		pcm[i] = int16(i - 8000)
	}
	return pcm
}

func startFixture(t *testing.T, ctx context.Context, manifest Manifest) *Recognizer {
	t.Helper()
	plugin, err := Discover(ctx, pluginFixture(t, manifest))
	if err != nil {
		t.Fatal(err)
	}
	sink, err := Open(ctx, plugin.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	return sink
}

func TestPreflightListsAllMissingAndRejectsChangedModelBeforeRequest(t *testing.T) {
	m := httpManifest("http://127.0.0.1:9001")
	m.ModelFiles = []ModelFile{
		{Path: "weights.bin", Bytes: 3, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("abc")))},
		{Path: "tokens.txt", Bytes: 1},
	}
	root := pluginFixture(t, m)
	ctx := context.Background()
	if _, err := Discover(ctx, root); !errors.Is(err, ErrAssets) || !strings.Contains(err.Error(), "weights.bin") || !strings.Contains(err.Error(), "tokens.txt") {
		t.Fatalf("missing files: %v", err)
	}
	for name, text := range map[string]string{"weights.bin": "abc", "tokens.txt": "t"} {
		if err := os.WriteFile(filepath.Join(root, m.ID, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plugin, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, m.ID, "weights.bin"), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if sink, err := Open(ctx, plugin.Path); sink != nil || !errors.Is(err, ErrAssets) {
		t.Fatalf("invalid asset opened: %v", err)
	}
}

func TestHTTPLoopbackWAVAndNoRedirect(t *testing.T) {
	var redirected atomic.Bool
	outside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer outside.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" || r.Method != http.MethodPost || r.FormValue("model") != "fixture" {
			t.Errorf("unexpected ASR request: %s %s model=%s", r.Method, r.URL.Path, r.FormValue("model"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		wav, err := io.ReadAll(file)
		if err != nil || len(wav) != 32044 || string(wav[:4]) != "RIFF" ||
			binary.LittleEndian.Uint32(wav[24:28]) != 16000 || int16(binary.LittleEndian.Uint16(wav[44:46])) != -8000 {
			t.Errorf("invalid WAV, size=%d err=%v", len(wav), err)
		}
		_, _ = io.WriteString(w, `{"text":"本机 HTTP"}`)
	}))
	defer server.Close()
	m := Manifest{ID: "fixture", DisplayName: "Fixture", SampleRate: 16000, Transport: "local_http", Endpoint: server.URL + "/v1/audio/transcriptions"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Setenv("HTTP_PROXY", outside.URL)
	sink := startFixture(t, ctx, m)
	if err := sink.TryWrite(fixtureAudio()); err != nil {
		t.Fatal(err)
	}
	if err := sink.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if text, err := sink.FinalText(); err != nil || text != "本机 HTTP" {
		t.Fatalf("HTTP final = %q, %v", text, err)
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, outside.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	m.Endpoint = redirect.URL + "/v1/audio/transcriptions"
	blocked := startFixture(t, ctx, m)
	if err := blocked.TryWrite(fixtureAudio()); err != nil {
		t.Fatal(err)
	}
	if err := blocked.Drain(ctx); err == nil || redirected.Load() {
		t.Fatalf("redirect accepted: %v, called=%v", err, redirected.Load())
	}
	for _, endpoint := range []string{
		"http://192.0.2.1", "http://127.0.0.1.example.com", "http://localhost",
		"http://127.0.0.1@192.0.2.1", "http://127.0.0.1:0",
	} {
		m.Endpoint = endpoint + "/v1/audio/transcriptions"
		if _, err := Discover(ctx, pluginFixture(t, m)); !errors.Is(err, ErrManifest) {
			t.Errorf("accepted endpoint %q: %v", endpoint, err)
		}
	}
}

func TestDiscoveryRequiresExplicitChoiceAndPinsInFlightPlugin(t *testing.T) {
	m := Manifest{ID: "fixture", DisplayName: "Fixture", SampleRate: 16000, Transport: "local_http",
		Endpoint: "http://127.0.0.1:9001/v1/audio/transcriptions"}
	root := pluginFixture(t, m)
	ctx := context.Background()
	first, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	m.ID = "alternate"
	secondDir := filepath.Join(root, m.ID)
	if err := os.Mkdir(secondDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, filepath.Join(secondDir, "plugin.json"), m)
	if _, err := Discover(ctx, root); !errors.Is(err, ErrChoose) {
		t.Fatalf("ambiguous plugin installation: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "selected"), []byte("alternate\n"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := Discover(ctx, root)
	if err != nil || second.ID != "alternate" || first.ID != "fixture" {
		t.Fatalf("selection changed existing plugin or failed: first=%+v second=%+v err=%v", first, second, err)
	}
	if err := os.Remove(first.Path); err != nil {
		t.Fatal(err)
	}
	if sink, err := Open(ctx, first.Path); sink != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed plugin still opened: %v", err)
	}
}

func TestObsoletePrivateTransportRejected(t *testing.T) {
	m := httpManifest("http://127.0.0.1:9001")
	m.Transport = "stdio_jsonl"
	if _, err := Discover(context.Background(), pluginFixture(t, m)); !errors.Is(err, ErrManifest) {
		t.Fatalf("private transport exposed: %v", err)
	}
}

func TestCancellationInterruptsLoopbackUpload(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(5 * time.Second):
			t.Error("request was not cancelled")
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := startFixture(t, ctx, httpManifest(server.URL))
	if err := sink.TryWrite(fixtureAudio()); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	go func() { result <- sink.Drain(deadline) }()
	select {
	case <-started:
	case <-deadline.Done():
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled drain: %v", err)
		}
	case <-deadline.Done():
		t.Fatal("drain did not cancel")
	}
	select {
	case <-stopped:
	case <-deadline.Done():
		t.Fatal("server did not see cancellation")
	}
	if text, err := sink.FinalText(); text != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled transcript: %q, %v", text, err)
	}
}

func TestInspectMergesRecommendationsWithLocalManifest(t *testing.T) {
	asset := filepath.Join(t.TempDir(), "custom-weights")
	if err := os.WriteFile(asset, []byte("local model"), 0600); err != nil {
		t.Fatal(err)
	}
	root := pluginFixture(t, Manifest{
		ID: "custom", DisplayName: "My offline model", Transport: "local_http",
		Endpoint: "http://127.0.0.1:8764/v1/audio/transcriptions", SampleRate: SampleRate,
		ModelFiles: []ModelFile{{Path: asset}},
	})
	got, err := Inspect(context.Background(), root)
	if err != nil || got.SelectedID != "custom" || len(got.Models) != CatalogModelCount()+1 ||
		got.Models[len(got.Models)-1].ID != "custom" || !got.Models[len(got.Models)-1].Ready {
		t.Fatalf("merged catalog = %+v, %v", got, err)
	}
}

func TestInspectRecommendedAssetsCannotBeBypassedByManifest(t *testing.T) {
	ctx := context.Background()
	model, ok := RecommendedModel("sherpa-paraformer-zh")
	if !ok {
		t.Fatal("Paraformer recommendation is missing")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "selected"), []byte(model.ID+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Inspect(ctx, root)
	if !errors.Is(err, ErrAssetMissing) || got.Plugin != nil || got.SelectedID != model.ID {
		t.Fatalf("missing assets = %+v, %v", got, err)
	}

	manifest := model.ManifestTemplate()
	manifest.ModelFiles = nil
	dir := filepath.Join(root, model.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "plugin.json")
	writeManifest(t, path, manifest)
	got, err = Inspect(ctx, root)
	if !errors.Is(err, ErrAssetMissing) || got.Plugin != nil || len(got.Models) != CatalogModelCount() {
		t.Fatalf("incomplete recommendation was duplicated or marked ready = %+v, %v", got, err)
	}
	modelPath := filepath.Join(dir, model.Files[0].Path)
	if err := os.WriteFile(modelPath, []byte{1}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(modelPath, model.Files[0].Bytes); err != nil {
		t.Fatal(err)
	}
	got, err = Inspect(ctx, root)
	if !errors.Is(err, ErrAssets) || errors.Is(err, ErrAssetMissing) ||
		!strings.Contains(err.Error(), "SHA-256 mismatch") || got.Plugin != nil {
		t.Fatalf("same-size corrupted asset = %+v, %v", got, err)
	}
	if sink, err := Open(ctx, path); sink != nil || !errors.Is(err, ErrAssets) {
		t.Fatalf("opening corrupted model returned %v, %v", sink, err)
	}
}

func TestCatalogModelsComplete(t *testing.T) {
	if len(recommendations) != 12 {
		t.Fatalf("recommendations = %d, want 12", len(recommendations))
	}
	seen := make(map[string]bool)
	groups := make(map[string]int)
	for _, model := range recommendations {
		if !pluginID.MatchString(model.ID) || seen[model.ID] {
			t.Fatalf("invalid or duplicate recommendation ID %q", model.ID)
		}
		seen[model.ID] = true
		source, err := url.Parse(model.SourceURL)
		if err != nil || source.Scheme != "https" || source.Host == "" ||
			model.Name == "" || model.Languages == "" || model.Size == "" || model.Use == "" ||
			model.Runtime == "" || len(model.Files) == 0 {
			t.Fatalf("incomplete recommendation %q", model.ID)
		}
		switch model.Family {
		case FamilyQwen, FamilyWhisper, FamilyParakeet, FamilyOther:
			groups[model.Family]++
		default:
			t.Fatalf("invalid recommendation group %q", model.Family)
		}
		files := make(map[string]bool)
		for _, file := range model.Files {
			digest, err := hex.DecodeString(file.SHA256)
			if err != nil || len(digest) != sha256.Size || file.Bytes <= 0 || file.Path == "" || files[file.Path] {
				t.Fatalf("invalid asset for %q: %+v", model.ID, file)
			}
			files[file.Path] = true
		}
		template := model.ManifestTemplate()
		if template.ID != model.ID || template.Model == "" ||
			template.Endpoint != "http://127.0.0.1:8764/v1/audio/transcriptions" {
			t.Fatalf("invalid service template for %q: %+v", model.ID, template)
		}
	}
	if len(groups) != 4 {
		t.Fatalf("catalog groups = %v", groups)
	}
}

func TestNewCatalogIDsPreserveExistingImports(t *testing.T) {
	for _, id := range []string{"whisper-medium", "qwen3-asr-0-6b"} {
		t.Run(id, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, id)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			entry, ok := RecommendedModel(id)
			if !ok {
				t.Fatal("catalog entry missing")
			}
			preset := entry.ManifestTemplate()
			file := preset.ModelFiles[0].Path
			custom := Manifest{ID: id, DisplayName: "Previously imported", Transport: "local_http",
				Endpoint: "http://127.0.0.1:9001/own/audio/transcriptions", SampleRate: SampleRate,
				Model: "own-model", ModelFiles: []ModelFile{{Path: file, Bytes: 5}}}
			if err := os.WriteFile(filepath.Join(dir, file), []byte("owned"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "selected"), []byte(id), 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "plugin.json")
			writeManifest(t, path, custom)
			got, err := Inspect(t.Context(), root)
			if err != nil || got.Plugin == nil || got.Plugin.Model != "own-model" ||
				got.Plugin.Endpoint != custom.Endpoint || got.SelectedID != id || len(got.Models) != CatalogModelCount() {
				t.Fatalf("existing import no longer resolves: %+v, %v", got, err)
			}
			index := slices.IndexFunc(got.Models, func(model ModelChoice) bool { return model.ID == id })
			if index < 0 || got.Models[index] != (ModelChoice{ID: id, DisplayName: custom.DisplayName, Imported: true, Installed: true, Ready: true}) {
				t.Fatalf("existing import presented as built-in: %+v", got.Models)
			}
			writeManifest(t, path, preset)
			got, err = Inspect(t.Context(), root)
			if !errors.Is(err, ErrAssets) || got.Plugin != nil || got.Models[index].Imported {
				t.Fatalf("pinned preset accepted the custom weights: %+v, %v", got, err)
			}
		})
	}
}

func TestRecommendedModelFilesWithoutAValidManifestNeedConfiguration(t *testing.T) {
	recommendation := Recommendation{ID: "qwen3-asr-0-6b", Name: "Qwen3-ASR 0.6B",
		Files: []ModelFile{{Path: "weights.onnx", Bytes: 3}}}
	for _, manifest := range []struct {
		name, content string
	}{
		{name: "missing"},
		{name: "invalid", content: "{"},
	} {
		t.Run(manifest.name, func(t *testing.T) {
			root := t.TempDir()
			directory := filepath.Join(root, recommendation.ID)
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "weights.onnx"), []byte("abc"), 0600); err != nil {
				t.Fatal(err)
			}
			if manifest.content != "" {
				if err := os.WriteFile(filepath.Join(directory, "plugin.json"), []byte(manifest.content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			choice, err := inspectRecommendedModel(t.Context(), root, recommendation)
			if err != nil || !choice.Installed || choice.Ready || !choice.NeedsManifest {
				t.Fatalf("model with files and %s manifest = %+v, %v", manifest.name, choice, err)
			}
		})
	}
}

func TestR13SelectionsRemainCompatible(t *testing.T) {
	for _, id := range []string{"sherpa-paraformer-zh", "sherpa-sensevoice-small", "whisper-large-v3-turbo", "qwen3-asr-1-7b"} {
		t.Run(id, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "selected"), []byte(id+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := Inspect(context.Background(), root)
			if !errors.Is(err, ErrAssetMissing) || got.SelectedID != id || got.Plugin != nil {
				t.Fatalf("persisted model %q = %+v, %v", id, got, err)
			}
			model, ok := RecommendedModel(id)
			if !ok || model.ManifestTemplate().Model != id {
				t.Fatalf("legacy model template changed for %q", id)
			}
		})
	}
}
