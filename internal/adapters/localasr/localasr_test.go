package localasr

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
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

func workerManifest(t *testing.T, mode string) (Manifest, string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the external worker fixture")
	}
	script, err := filepath.Abs("testdata/worker.py")
	if err != nil {
		t.Fatal(err)
	}
	pidPath := filepath.Join(t.TempDir(), "pid")
	return Manifest{ID: "fixture", DisplayName: "Fixture", SampleRate: 16000,
		Transport: "stdio_jsonl", Command: python, Args: []string{script, mode, pidPath}, Streaming: true}, pidPath
}

func fixtureAudio() []int16 {
	pcm := make([]int16, 16000)
	for i := range pcm {
		pcm[i] = int16(i - 8000)
	}
	return pcm
}

func startFixture(t *testing.T, ctx context.Context, manifest Manifest, partials bool) (*Plugin, Recognizer) {
	t.Helper()
	root := pluginFixture(t, manifest)
	plugin, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := plugin.Open(ctx, partials)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	return plugin, sink
}

func waitPID(t *testing.T, ctx context.Context, path string) int {
	t.Helper()
	for {
		raw, _ := os.ReadFile(path)
		if pid, err := strconv.Atoi(string(raw)); err == nil {
			return pid
		}
		select {
		case <-ctx.Done():
			t.Fatal("worker did not record PID")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func requireReaped(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("worker %d remains after cleanup: %v", pid, err)
	}
}

func TestStdioDraftBeforeDrainAndCheckedFinal(t *testing.T) {
	m, pidPath := workerManifest(t, "clean")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, sink := startFixture(t, ctx, m, true)
	drafts := make(chan string, 1)
	if err := sink.SetPartialHandler(func(_ string, tentative string) { drafts <- tentative }); err != nil {
		t.Fatal(err)
	}
	pcm := fixtureAudio()
	if err := sink.TryWrite(pcm[:8000]); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-drafts:
		if got != "离线草稿" {
			t.Fatalf("draft = %q", got)
		}
	case <-ctx.Done():
		t.Fatal("draft did not arrive while still recording")
	}
	if err := sink.TryWrite(pcm[8000:]); err != nil {
		t.Fatal(err)
	}
	if err := sink.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := sink.FinalText(); got != "离线定稿" || err != nil {
		t.Fatalf("final = %q, %v", got, err)
	}
	requireReaped(t, waitPID(t, ctx, pidPath))
}

func TestStdioCancelAndKillReapsWorker(t *testing.T) {
	m, pidPath := workerManifest(t, "stubborn")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, sink := startFixture(t, ctx, m, false)
	if err := sink.TryWrite(fixtureAudio()[:8000]); err != nil {
		t.Fatal(err)
	}
	pid := waitPID(t, ctx, pidPath)
	start := time.Now()
	cancel()
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cleanup took %v", elapsed)
	}
	requireReaped(t, pid)
	if got, err := sink.FinalText(); got != "" || err == nil {
		t.Fatalf("cancelled final = %q, %v", got, err)
	}
}

func TestStdioCrashAndDuplicateFinalAreRecoverable(t *testing.T) {
	for _, mode := range []string{"crash", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			m, pidPath := workerManifest(t, mode)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			plugin, sink := startFixture(t, ctx, m, false)
			send := func(sink Recognizer) error {
				pcm := fixtureAudio()
				if err := sink.TryWrite(pcm[:8000]); err != nil {
					return err
				}
				if err := sink.TryWrite(pcm[8000:]); err != nil {
					return err
				}
				return sink.Drain(ctx)
			}
			if err := send(sink); err == nil || ctx.Err() != nil {
				t.Fatalf("expected worker failure before timeout, got %v", err)
			}
			if err := sink.Close(); err != nil {
				t.Fatal(err)
			}
			requireReaped(t, waitPID(t, ctx, pidPath))
			m.Args[1] = "clean"
			writeManifest(t, plugin.Path, m)
			reopened, err := plugin.Open(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if err := send(reopened); err != nil {
				t.Fatal(err)
			}
			if text, err := reopened.FinalText(); err != nil || text != "离线定稿" {
				t.Fatalf("recovered final = %q, %v", text, err)
			}
		})
	}
}

func TestPreflightListsAllMissingAndRejectsChangedModelBeforeExec(t *testing.T) {
	m, pidPath := workerManifest(t, "clean")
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
	if sink, err := plugin.Open(ctx, true); sink != nil || !errors.Is(err, ErrAssets) {
		t.Fatalf("invalid asset opened: %v", err)
	}
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worker launched despite failed preflight: %v", err)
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
	_, sink := startFixture(t, ctx, m, true)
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
	_, blocked := startFixture(t, ctx, m, false)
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
	if sink, err := first.Open(ctx, false); sink != nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed plugin still opened: %v", err)
	}
}
