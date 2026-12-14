package localasr

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestManagedCatalogDispatch(t *testing.T) {
	for _, model := range RecommendedModels() {
		t.Run(model.ID, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), model.ID, "plugin.json")
			plugin := Plugin{Path: path, Manifest: model.ManagedManifest()}
			if err := plugin.validate(); err != nil {
				t.Fatal(err)
			}
			if _, managed := plugin.managedModel(); !managed {
				t.Fatal("downloaded model did not select a managed runtime")
			}
			if _, _, err := workerCommand("/app/resources", &plugin, model); err != nil {
				t.Fatal(err)
			}
			if model.hadLegacyDownload() {
				if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				legacy := model.ManifestTemplate()
				writeManifest(t, path, legacy)
				installed, err := readManifest(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				if _, managed := installed.managedModel(); !managed {
					t.Fatal("legacy download did not select a managed runtime")
				}
				manual, err := json.MarshalIndent(legacy, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, manual, 0600); err != nil {
					t.Fatal(err)
				}
				imported, err := readManifest(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				if _, managed := imported.managedModel(); managed {
					t.Fatal("manually formatted HTTP import changed transport")
				}
			}
			plugin.Manifest = model.ManifestTemplate()
			plugin.Endpoint = "http://127.0.0.1:4567/v1/audio/transcriptions"
			if _, managed := plugin.managedModel(); managed {
				t.Fatal("custom endpoint replaced by a managed runtime")
			}
			if err := plugin.validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedWorkerReuseCancelIdleAndClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	installFixtureWorker := func(runtime *Runtime) {
		runtime.command = func(ctx context.Context, p *Plugin, m Recommendation) (*exec.Cmd, bool, error) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
			cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
			return cmd, false, nil
		}
	}
	runtime := NewRuntime(t.TempDir())
	installFixtureWorker(runtime)
	t.Cleanup(func() { _ = runtime.Close() })
	currentWorker := func() *modelWorker {
		runtime.mu.Lock()
		defer runtime.mu.Unlock()
		return runtime.worker
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	run := func(text byte) {
		t.Helper()
		if got, err := runtime.transcribe(ctx, plugin, model, []byte{text, 0}); got != string(text) || err != nil {
			t.Fatalf("transcribe %c = %q, %v", text, got, err)
		}
	}
	run('A')
	first := currentWorker()
	run('B')
	if currentWorker() != first {
		t.Fatal("same model did not stay warm")
	}
	cancelled, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	defer stop()
	if _, err := runtime.transcribe(cancelled, plugin, model, []byte{'!', 0}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled transcription returned %v", err)
	}
	select {
	case <-first.done:
	default:
		t.Fatal("cancellation returned before the worker was reaped")
	}
	runtime.idleTimeout = 100 * time.Millisecond
	run('C')
	second := currentWorker()
	if second == first {
		t.Fatal("cancelled process was reused")
	}
	select {
	case <-second.done:
	case <-ctx.Done():
		t.Fatal("idle worker did not exit")
	}
	runtime.idleTimeout = workerIdleTimeout
	run('D')
	third := currentWorker()
	if third == second {
		t.Fatal("idle process was reused")
	}
	drained := make(chan error, 1)
	go func() {
		_, err := runtime.transcribe(ctx, plugin, model, []byte{'!', 0})
		drained <- err
	}()
	// Wait until the request owns the runtime. Close must cancel it even
	// though its caller's context is still live.
	for runtime.mu.TryLock() {
		runtime.mu.Unlock()
		if ctx.Err() != nil {
			t.Fatal("request did not acquire the runtime")
		}
		time.Sleep(time.Millisecond)
	}
	if err := runtime.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-drained; !errors.Is(err, context.Canceled) {
		t.Fatalf("closing active route returned %v", err)
	}
	select {
	case <-third.done:
	default:
		t.Fatal("route close returned before the worker was reaped")
	}
}

func TestManagedWorkerHelper(t *testing.T) {
	if os.Getenv("MIMAC_TEST_ASR_HELPER") != "1" {
		return
	}
	reader := bufio.NewReader(os.Stdin)
	emit := func(response map[string]any) {
		raw, _ := json.Marshal(response)
		if err := binary.Write(os.Stdout, binary.BigEndian, uint32(len(raw))); err != nil {
			os.Exit(3)
		}
		if _, err := os.Stdout.Write(raw); err != nil {
			os.Exit(4)
		}
	}
	emit(map[string]any{"version": 3, "type": "ready", "model_id": "fixture"})
	for {
		var length uint32
		if err := binary.Read(reader, binary.BigEndian, &length); err != nil {
			os.Exit(0)
		}
		raw := make([]byte, length)
		_, _ = io.ReadFull(reader, raw)
		var request struct {
			ID     string `json:"id"`
			Frames int    `json:"frames"`
		}
		if json.Unmarshal(raw, &request) != nil || request.Frames != 1 {
			os.Exit(5)
		}
		pcm := make([]byte, 2)
		_, _ = io.ReadFull(reader, pcm)
		if pcm[0] == '!' {
			time.Sleep(time.Minute)
		}
		emit(map[string]any{"version": 3, "type": "result", "id": request.ID, "text": string(pcm[0])})
	}
}
