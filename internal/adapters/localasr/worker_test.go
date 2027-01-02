// [INPUT] Synthetic PCM, controlled helper processes and lease transitions.
// [OUTPUT] Startup, silent batch activity, failure attribution, serialization and reclamation checks.
// [POS] Local recognition worker lifecycle tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/testutil"
)

func TestManagedCatalogDispatch(t *testing.T) {
	for _, model := range RecommendedModels() {
		t.Run(model.ID, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), model.ID, "plugin.json")
			plugin := Plugin{Path: path, Manifest: model.ManagedManifest()}
			testutil.NoError(t, plugin.validate())
			if _, managed := plugin.managedModel(); !managed {
				t.Fatal("downloaded model did not select a managed runtime")
			}
			if _, _, err := workerCommand("/app/resources", &plugin, model, startupForPress); err != nil {
				t.Fatal(err)
			}
			if model.hadLegacyDownload() {
				testutil.NoError(t, os.Mkdir(filepath.Dir(path), 0700))
				legacy := model.ManifestTemplate()
				writeManifest(t, path, legacy)
				installed, err := readManifest(t.Context(), path)
				testutil.NoError(t, err)
				if !installed.IsManaged() {
					t.Fatal("legacy download did not select a managed runtime")
				}
				manual, err := json.MarshalIndent(legacy, "", "  ")
				testutil.NoError(t, err)
				testutil.NoError(t, os.WriteFile(path, manual, 0600))
				imported, err := readManifest(t.Context(), path)
				testutil.NoError(t, err)
				if imported.IsManaged() {
					t.Fatal("manually formatted HTTP import changed transport")
				}
			}
			plugin.Manifest = model.ManifestTemplate()
			plugin.Endpoint = "http://127.0.0.1:4567/v1/audio/transcriptions"
			if _, managed := plugin.managedModel(); managed {
				t.Fatal("custom endpoint replaced by a managed runtime")
			}
			testutil.NoError(t, plugin.validate())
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
	runtime := NewRuntime(t.TempDir(), nil)
	installFixtureWorker(runtime)
	t.Cleanup(func() { _ = runtime.Close() })
	currentWorker := func() *modelWorker {
		runtime.mu.Lock()
		defer runtime.mu.Unlock()
		return runtime.load.worker
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	run := func(ctx context.Context, text byte) {
		t.Helper()
		load, release, err := runtime.beginPress(ctx, plugin, model)
		if err != nil {
			t.Fatalf("open press %c: %v", text, err)
		}
		got, err := runtime.transcribe(ctx, []byte{text, 0}, load)
		release()
		if got != string(text) || err != nil {
			t.Fatalf("transcribe %c = %q, %v", text, got, err)
		}
	}
	run(ctx, 'A')
	first := currentWorker()
	run(ctx, 'B')
	if currentWorker() != first {
		t.Fatal("same model did not stay warm")
	}
	cancelled, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	defer stop()
	load, release, err := runtime.beginPress(cancelled, plugin, model)
	testutil.NoError(t, err)
	_, err = runtime.transcribe(cancelled, []byte{'!', 0}, load)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled transcription returned %v", err)
	}
	select {
	case <-first.done:
	default:
		t.Fatal("cancellation returned before the worker was reaped")
	}
	runtime.idleTimeout = 100 * time.Millisecond
	run(ctx, 'C')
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
	run(ctx, 'D')
	third := currentWorker()
	if third == second {
		t.Fatal("idle process was reused")
	}
	drained := make(chan error, 1)
	go func() {
		load, release, err := runtime.beginPress(ctx, plugin, model)
		if err == nil {
			_, err = runtime.transcribe(ctx, []byte{'!', 0}, load)
			release()
		}
		drained <- err
	}()
	// Wait until the request owns the runtime. Close must cancel it even
	// though its caller's context is still live.
	for runtime.requestMu.TryLock() {
		runtime.requestMu.Unlock()
		if ctx.Err() != nil {
			t.Fatal("request did not acquire the runtime")
		}
		time.Sleep(time.Millisecond)
	}
	testutil.NoError(t, runtime.Close())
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
	if os.Getenv("MIMAC_TEST_ASR_EXIT_AFTER_READY") == "1" {
		time.Sleep(20 * time.Millisecond)
		os.Exit(7)
	}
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
		if pcm[0] == 'X' {
			os.Exit(6)
		}
		if pcm[0] == 'Q' {
			emit(map[string]any{"version": 3, "type": "cancelled", "id": request.ID})
			continue
		}
		if pcm[0] == '!' {
			time.Sleep(time.Minute)
		}
		emit(map[string]any{"version": 3, "type": "result", "id": request.ID, "text": string(pcm[0])})
	}
}

func TestManagedWorkerExitAfterReadyIsNotReportedAsCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1", "MIMAC_TEST_ASR_EXIT_AFTER_READY=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	load, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	defer release()
	select {
	case <-load.done:
	case <-ctx.Done():
		t.Fatal("worker did not finish startup")
	}
	select {
	case <-load.worker.done:
	case <-ctx.Done():
		t.Fatal("ready worker did not exit")
	}

	// Match the saved 286800-frame recording size with synthetic PCM only.
	pcm := make([]byte, 286800*2)
	request := &workerRequest{}
	if _, err := runtime.transcribeRequest(ctx, pcm, load, request); errors.Is(err, context.Canceled) {
		t.Fatalf("ready worker exit was misreported as cancellation: %v", err)
	} else if err == nil {
		t.Fatal("unexpectedly exited worker returned a transcript")
	} else if !errors.Is(err, ErrWorkerExited) {
		t.Fatalf("ready worker exit = %v, want ErrWorkerExited", err)
	} else if metadata, ok := FailureInfo(err); !ok || metadata.Generation != load.generation || metadata.RequestIssued || metadata.ExitReason != WorkerExitReasonUnexpected {
		t.Fatalf("ready worker failure metadata = %+v, %t", metadata, ok)
	}
}

func TestManagedReclaimFencesReuseAndStaleGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	old, releaseOld, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	defer releaseOld()
	select {
	case <-old.done:
	case <-ctx.Done():
		t.Fatal("old worker did not become ready")
	}

	reclaim := runtime.BindReclaim()
	current, releaseCurrent, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	defer releaseCurrent()
	if current == old || current.generation <= old.generation {
		t.Fatal("press reused a generation fenced for reclamation")
	}
	select {
	case <-current.done:
	case <-ctx.Done():
		t.Fatal("replacement worker did not become ready")
	}

	// The bound callback is stale now. It must not kill the new load, even
	// though the new load serves the same plugin and model.
	reclaim()
	if current.worker.exited() {
		t.Fatal("old reclaim callback killed the replacement worker")
	}
	if text, err := runtime.transcribe(ctx, []byte{'N', 0}, current); err != nil || text != "N" {
		t.Fatalf("replacement worker transcript = %q, %v", text, err)
	}

	request := &workerRequest{}
	if _, err := runtime.transcribeRequest(ctx, []byte{'S', 0}, old, request); !errors.Is(err, ErrWorkerGenerationInvalid) || errors.Is(err, context.Canceled) {
		t.Fatalf("stale generation returned %v", err)
	} else if metadata, ok := FailureInfo(err); !ok || metadata.Generation != old.generation || metadata.RequestIssued || metadata.ExitReason != WorkerExitReasonReclaimed {
		t.Fatalf("stale generation metadata = %+v, %t", metadata, ok)
	}
}

func TestManagedReclaimTurnsStaleStartupCancelIntoGenerationFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	started := make(chan struct{}, 1)
	var launches atomic.Int32
	runtime.command = func(ctx context.Context, _ *Plugin, _ Recommendation) (*exec.Cmd, bool, error) {
		if launches.Add(1) == 1 {
			started <- struct{}{}
			<-ctx.Done()
			return nil, false, ctx.Err()
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	old := runtime.warm(ctx, plugin, model)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("old startup did not begin")
	}
	reclaim := runtime.BindReclaim()
	current, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	defer release()
	reclaim()
	select {
	case <-current.done:
	case <-ctx.Done():
		t.Fatal("new generation did not become ready")
	}

	if old.err == nil || !errors.Is(old.err, context.Canceled) {
		t.Fatalf("retired startup error = %v, want cancellation", old.err)
	}
	if _, err := runtime.transcribe(ctx, []byte{'S', 0}, old); !errors.Is(err, ErrWorkerGenerationInvalid) || errors.Is(err, context.Canceled) {
		t.Fatalf("stale startup returned %v", err)
	}
}

func TestManagedRecognizerPreservesCancellationCauseAndMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, cancelSession := context.WithCancelCause(ctx)
	defer cancelSession(nil)
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	load, release, err := runtime.beginPress(session, plugin, model)
	testutil.NoError(t, err)
	defer release()
	select {
	case <-load.done:
	case <-ctx.Done():
		t.Fatal("worker did not become ready")
	}
	request := &workerRequest{}
	recognizer := &Recognizer{
		Sink: openaispeech.NewBatchSink(func(ctx context.Context, pcm []byte) (string, error) {
			return runtime.transcribeRequest(ctx, pcm, load, request)
		}),
		session: session, runtime: runtime, load: load, request: request,
	}
	reclaim := runtime.BindReclaim()
	cause := errors.New("synthetic pressure reclaim")
	cancelSession(cause)
	reclaim()
	err = recognizer.Drain(ctx)
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Drain lost context cause: %v", err)
	}
	metadata, ok := FailureInfo(err)
	if !ok || metadata.Generation != load.generation || metadata.RequestIssued || metadata.ExitReason != WorkerExitReasonReclaimed {
		t.Fatalf("canceled recognizer metadata = %+v, %t", metadata, ok)
	}
}

func TestManagedRecognizerTimeoutAndProtocolCancellationAreDistinct(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	newRecognizer := func() (*Recognizer, func()) {
		load, release, err := runtime.beginPress(ctx, plugin, model)
		testutil.NoError(t, err)
		select {
		case <-load.done:
		case <-ctx.Done():
			t.Fatal("worker did not become ready")
		}
		request := &workerRequest{}
		return &Recognizer{
			Sink: openaispeech.NewBatchSink(func(ctx context.Context, pcm []byte) (string, error) {
				return runtime.transcribeRequest(ctx, pcm, load, request)
			}),
			session: ctx, runtime: runtime, load: load, request: request,
		}, release
	}

	timed, releaseTimed := newRecognizer()
	ctxTimeout, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	testutil.NoError(t, timed.TryWrite([]int16{'!'}))
	err := timed.Drain(ctxTimeout)
	releaseTimed()
	metadata, ok := FailureInfo(err)
	if !ok || !errors.Is(err, context.DeadlineExceeded) || !metadata.RequestIssued || metadata.ExitReason != WorkerExitReasonDeadlineExceeded {
		t.Fatalf("timed request = %v, failure metadata %+v, recognizer metadata %+v, load reason %q, none %q, %t", err, metadata, timed.WorkerMetadata(), timed.load.exitReason, WorkerExitReasonNone, ok)
	}

	protocol, releaseProtocol := newRecognizer()
	testutil.NoError(t, protocol.TryWrite([]int16{'Q'}))
	err = protocol.Drain(ctx)
	releaseProtocol()
	metadata, ok = FailureInfo(err)
	if !ok || !errors.Is(err, ErrWorkerProtocolCancelled) || errors.Is(err, context.Canceled) || !metadata.RequestIssued || metadata.ExitReason != WorkerExitReasonProtocolCancelled {
		t.Fatalf("protocol cancellation = %v, metadata %+v, %t", err, metadata, ok)
	}
}

func TestManagedWorkerSharedLaunchAndReclaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	started := make(chan struct{}, 2)
	allowReady := make(chan struct{}, 2)
	runtime.command = func(ctx context.Context, _ *Plugin, _ Recommendation) (*exec.Cmd, bool, error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-allowReady:
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	warm := runtime.warm(ctx, plugin, model)
	select {
	case <-ctx.Done():
		t.Fatal("background warmup did not launch")
	case <-started:
	}
	load, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	defer release()
	runtime.ReclaimIdle()
	allowReady <- struct{}{}
	if text, err := runtime.transcribe(ctx, []byte{'A', 0}, load); err != nil || text != "A" {
		t.Fatalf("joined transcription: %q %v", text, err)
	}
	if load.reason != startupForWarmup {
		t.Fatalf("press changed the shared startup reason to %v", load.reason)
	}
	select {
	case <-started:
		t.Fatal("drain launched a second worker")
	default:
	}
	runtime.Reclaim()
	if !warm.worker.exited() {
		t.Fatal("memory pressure returned before reaping")
	}
	release()
	_, press, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	select {
	case <-ctx.Done():
		t.Fatal("press did not relaunch the worker")
	case <-started:
	}
	press()
	if runtime.load != nil {
		t.Fatal("cancelled press retained the unfinished launch")
	}
	allowReady <- struct{}{}
	restarted := runtime.warm(ctx, plugin, model)
	select {
	case <-ctx.Done():
		t.Fatal("worker did not finish warming")
	case <-restarted.done:
	}
	runtime.ReclaimIdle()
	if restarted.worker == nil || !restarted.worker.exited() {
		t.Fatal("sleep did not reap an idle worker")
	}
}

func TestQwenStartupReasonControlsWarmup(t *testing.T) {
	model, ok := RecommendedModel("qwen3-asr-0-6b")
	if !ok {
		t.Fatal("Qwen recommendation missing")
	}
	plugin := &Plugin{Path: filepath.Join(t.TempDir(), model.ID, "plugin.json"), Manifest: model.ManagedManifest()}
	warm, speechWire, err := workerCommand("/bundle", plugin, model, startupForWarmup)
	if err != nil || !speechWire {
		t.Fatalf("warmup command = %v, %t, %v", warm, speechWire, err)
	}
	press, speechWire, err := workerCommand("/bundle", plugin, model, startupForPress)
	if err != nil || !speechWire {
		t.Fatalf("press command = %v, %t, %v", press, speechWire, err)
	}
	if slices.Contains(warm.Args, "--no-warmup") {
		t.Fatalf("background Qwen startup skipped upstream warmup: %v", warm.Args)
	}
	if !slices.Contains(press.Args, "--no-warmup") {
		t.Fatalf("press fallback did not retain no-warmup: %v", press.Args)
	}
}

func TestManagedWorkerActivityAndEmptyPCM(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	warmReleased := make(chan struct{})
	var eventsMu sync.Mutex
	var events []string
	runtime := NewRuntime(t.TempDir(), func(reason string) func() {
		eventsMu.Lock()
		events = append(events, "begin:"+reason)
		eventsMu.Unlock()
		return func() {
			eventsMu.Lock()
			events = append(events, "end:"+reason)
			eventsMu.Unlock()
			if reason == activityForWarmup {
				close(warmReleased)
			}
		}
	})
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	warm := runtime.warm(ctx, plugin, model)
	select {
	case <-warm.done:
	case <-ctx.Done():
		t.Fatal("background worker did not become ready")
	}
	// Ready is published before startup activity is released. Observe both
	// events before asserting the activity order for subsequent presses.
	select {
	case <-warmReleased:
	case <-ctx.Done():
		t.Fatal("warmup activity did not end")
	}
	load, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	transcribeCalls := 0
	recognizer := &Recognizer{
		Sink: openaispeech.NewBatchSink(func(ctx context.Context, pcm []byte) (string, error) {
			transcribeCalls++
			return runtime.transcribe(ctx, pcm, load)
		}),
		session: ctx, release: release,
	}
	testutil.NoError(t, recognizer.Drain(ctx))
	if transcribeCalls != 0 {
		t.Fatalf("empty PCM made %d inference calls", transcribeCalls)
	}
	for _, pcm := range [][]byte{nil, {0, 0}} {
		if text, err := runtime.transcribe(ctx, pcm, load); err != nil || text != "" {
			t.Fatalf("empty or all-zero batch produced text or an error: %v", err)
		}
	}
	worker := load.worker
	runtime.ReclaimIdle()
	if worker.exited() {
		t.Fatal("idle sleep reclaim killed a worker while a press was active")
	}
	testutil.NoError(t, recognizer.Close())

	load, release, err = runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	if text, err := runtime.transcribe(ctx, []byte{'A', 0}, load); err != nil || text != "A" {
		t.Fatalf("active inference = %q, %v", text, err)
	}
	release()

	eventsMu.Lock()
	gotEvents := slices.Clone(events)
	eventsMu.Unlock()
	wantEvents := []string{
		"begin:" + activityForWarmup, "end:" + activityForWarmup,
		"begin:" + activityForDecode, "end:" + activityForDecode,
	}
	if !slices.Equal(gotEvents, wantEvents) {
		t.Fatalf("activity transitions = %v, want %v", gotEvents, wantEvents)
	}
}

func TestManagedWorkerPressureCancelsActiveInferenceAndNextPressRecovers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	load, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	select {
	case <-load.done:
	case <-ctx.Done():
		t.Fatal("worker did not become ready")
	}
	oldLoad := load
	worker := load.worker
	result := make(chan error, 1)
	go func() {
		_, err := runtime.transcribe(ctx, []byte{'!', 0}, load)
		result <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		runtime.mu.Lock()
		decoding := runtime.decoding
		runtime.mu.Unlock()
		if decoding {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recognition did not become active")
		}
		time.Sleep(time.Millisecond)
	}
	runtime.Reclaim() // WARN/CRITICAL synchronously kills even an active worker.
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("pressure-reclaimed inference returned success")
		}
	case <-ctx.Done():
		t.Fatal("active inference did not leave after pressure reclamation")
	}
	select {
	case <-worker.done:
	default:
		t.Fatal("pressure callback returned before reaping the worker")
	}
	release()

	load, release, err = runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	if load == nil || load == oldLoad {
		t.Fatal("new press did not establish an owned worker load")
	}
	select {
	case <-load.done:
	case <-ctx.Done():
		t.Fatal("press did not recover after pressure")
	}
	if text, err := runtime.transcribe(ctx, []byte{'B', 0}, load); err != nil || text != "B" {
		t.Fatalf("recovered inference = %q, %v", text, err)
	}
	release()
}

func TestManagedWorkerCrashThenPressRecoversWithoutOrphan(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	runtime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	first, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	if _, err := runtime.transcribe(ctx, []byte{'X', 0}, first); err == nil {
		t.Fatal("crashed worker returned a transcript")
	}
	release()
	select {
	case <-first.worker.done:
	case <-ctx.Done():
		t.Fatal("crashed worker was not reaped")
	}
	for {
		runtime.mu.Lock()
		current := runtime.load
		runtime.mu.Unlock()
		if current == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("crashed worker load remained owned")
		case <-time.After(time.Millisecond):
		}
	}
	second, release, err := runtime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	if second == first {
		t.Fatal("press reused the crashed worker load")
	}
	if text, err := runtime.transcribe(ctx, []byte{'B', 0}, second); err != nil || text != "B" {
		t.Fatalf("recovered transcript = %q, %v", text, err)
	}
	release()
	select {
	case <-first.worker.done:
	default:
		t.Fatal("old worker became an orphan after recovery")
	}
}

func TestRouteCloseRetiresWarmupBeforeReplacementOwnerStarts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	oldRuntime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = oldRuntime.Close() })
	oldStarted := make(chan struct{}, 2)
	oldRuntime.command = func(ctx context.Context, _ *Plugin, _ Recommendation) (*exec.Cmd, bool, error) {
		oldStarted <- struct{}{}
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	plugin := &Plugin{Path: "/models/fixture/plugin.json"}
	model := Recommendation{ID: "fixture"}
	oldLoad := oldRuntime.warm(ctx, plugin, model)
	select {
	case <-oldStarted:
	case <-ctx.Done():
		t.Fatal("old route warmup did not start")
	}
	testutil.NoError(t, oldRuntime.Close())
	select {
	case <-oldLoad.done:
	default:
		t.Fatal("retired route returned before startup settled")
	}
	if oldRuntime.load != nil {
		t.Fatal("retired route still owns a model load")
	}
	select {
	case <-oldStarted:
		t.Fatal("retired route restarted after cancellation")
	default:
	}

	newRuntime := NewRuntime(t.TempDir(), nil)
	t.Cleanup(func() { _ = newRuntime.Close() })
	newRuntime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	newLoad, release, err := newRuntime.beginPress(ctx, plugin, model)
	testutil.NoError(t, err)
	select {
	case <-newLoad.done:
	case <-ctx.Done():
		t.Fatal("replacement route did not load")
	}
	if text, err := newRuntime.transcribe(ctx, []byte{'N', 0}, newLoad); err != nil || text != "N" {
		t.Fatalf("replacement route transcript = %q, %v", text, err)
	}
	release()
}

func TestManagedWarmupReleaseDoesNotBlockSynchronousReclaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	releaseEntered := make(chan struct{})
	allowRelease := make(chan struct{})
	runtime := NewRuntime(t.TempDir(), func(string) func() {
		return func() {
			close(releaseEntered)
			<-allowRelease
		}
	})
	t.Cleanup(func() { _ = runtime.Close() })
	runtime.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	warm := runtime.warm(ctx, &Plugin{Path: "/models/fixture/plugin.json"}, Recommendation{ID: "fixture"})
	select {
	case <-releaseEntered:
	case <-ctx.Done():
		t.Fatal("warmup activity did not reach release")
	}
	claimed := make(chan struct{})
	go func() { runtime.ReclaimIdle(); close(claimed) }()
	select {
	case <-claimed:
	case <-time.After(time.Second):
		t.Fatal("synchronous idle reclaim waited for KeepRunning release")
	}
	close(allowRelease)
	if warm.worker == nil || !warm.worker.exited() {
		t.Fatal("reclaim returned before the warm worker was reaped")
	}
}

func TestManagedCloseJoinsActivityReleaseWithoutHoldingRuntimeLock(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	r := NewRuntime(t.TempDir(), func(string) func() { return func() { close(entered); <-resume } })
	r.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	load := r.warm(t.Context(), &Plugin{Path: "/models/fixture/plugin.json"}, Recommendation{ID: "fixture"})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("missing startup")
	}
	joined := make(chan struct{})
	go func() { _ = r.Close(); close(joined) }()
	<-load.worker.done
	r.mu.Lock()
	r.mu.Unlock()
	select {
	case <-joined:
		t.Error("Close left a pending synchronous activity release")
	default:
	}
	close(resume)
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("close did not finish")
	}
}

func TestManagedReplacementNeverOverlapsPreviousProcess(t *testing.T) {
	r := NewRuntime(t.TempDir(), nil)
	defer r.Close()
	var previous *modelWorker
	r.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		if previous != nil && !previous.exited() {
			t.Error("old worker still alive")
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	for _, id := range []string{"a", "a", "b", "a"} {
		load, release, err := r.beginPress(t.Context(), &Plugin{Path: "/models/" + id + "/plugin.json"}, Recommendation{ID: "fixture"})
		testutil.NoError(t, err)
		<-load.done
		if load.err != nil {
			t.Fatal(load.err)
		}
		previous = load.worker
		release()
	}
}

// Observe the previous child at the next launch, including a switch back to
// the live model after a recorded job loaded a different manifest.
func TestManagedWorkerChangeModelReapsBeforeLaunch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	r := NewRuntime(t.TempDir(), nil)
	defer r.Close()
	var previous *modelWorker
	r.command = func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error) {
		if previous != nil {
			select {
			case <-previous.done:
			default:
				return nil, false, errors.New("previous model still running")
			}
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestManagedWorkerHelper$")
		cmd.Env = append(os.Environ(), "MIMAC_TEST_ASR_HELPER=1")
		return cmd, false, nil
	}
	for _, id := range []string{"live", "manual", "manual", "live"} {
		plugin := &Plugin{Path: filepath.Join(r.resources, id, "plugin.json")}
		load, release, err := r.beginPress(ctx, plugin, Recommendation{ID: "fixture"})
		testutil.NoError(t, err)
		text, err := r.transcribe(ctx, []byte{'K', 0}, load)
		release()
		if err != nil || text != "K" {
			t.Fatalf("%s: %q %v", id, text, err)
		}
		previous = load.worker
	}
}

func TestReleasedStartupCannotReportAReadyWorkerCrash(t *testing.T) {
	r := NewRuntime(t.TempDir(), nil)
	defer r.Close()
	r.command = func(ctx context.Context, _ *Plugin, _ Recommendation) (*exec.Cmd, bool, error) {
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	load, release, err := r.beginPress(t.Context(), &Plugin{Path: "/fixture/plugin.json"}, Recommendation{ID: "fixture"})
	testutil.NoError(t, err)
	release()
	_, err = r.transcribe(t.Context(), []byte{1, 0}, load)
	if !errors.Is(err, ErrWorkerGenerationInvalid) || errors.Is(err, context.Canceled) {
		t.Fatalf("released startup returned %v", err)
	}
}

func TestBindIdleReclaimCannotCrossPress(t *testing.T) {
	r, path := jsonRuntime(t, promptReady)
	for _, outcome := range []string{"silent", "canceled", "normal"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rec, err := r.Open(ctx, path)
			testutil.NoError(t, err)
			old := rec.load
			if r.BindIdleReclaim() != nil {
				t.Fatal("pressure fenced an active press")
			}
			switch outcome {
			case "canceled":
				cancel()
			case "silent":
				testutil.NoError(t, rec.TryWrite([]int16{0}))
				testutil.NoError(t, rec.Drain(t.Context()))
			default:
				testutil.NoError(t, rec.TryWrite([]int16{1}))
				testutil.NoError(t, rec.Drain(t.Context()))
			}
			testutil.NoError(t, rec.Close())
			release := r.BindIdleReclaim()
			if release == nil {
				t.Fatal("missing idle worker")
			}
			if outcome == "normal" {
				if !release() || release() || !old.worker.exited() {
					t.Fatal("idle worker not joined exactly once")
				}
				return
			}
			next, err := r.Open(t.Context(), path)
			testutil.NoError(t, err)
			defer next.Close()
			if next.load == old || release() || !old.worker.exited() {
				t.Fatal("stale idle callback reached successor")
			}
			testutil.NoError(t, next.TryWrite([]int16{1}))
			testutil.NoError(t, next.Drain(t.Context()))
		})
	}
}

func TestWorkerTimingExcludesPreviewSilenceAndOtherPresses(t *testing.T) {
	r, path := jsonRuntime(t, promptReady)
	s, err := r.Open(t.Context(), path)
	testutil.NoError(t, err)
	if m := s.WorkerMetadata().Timing; m.Startup <= 0 || m.Requests != 0 {
		t.Fatal(m)
	}
	r.mu.Lock()
	req, err := r.previewRequestLocked(t.Context(), s.load, maxPreviewGrace)
	r.mu.Unlock()
	testutil.NoError(t, err)
	_, err = r.transcribeRequest(t.Context(), []byte{1, 0}, s.load, req)
	testutil.NoError(t, err)
	for i, v := range []byte{1, 2, 0} {
		_, err = r.transcribeRequest(t.Context(), []byte{v, 0}, s.load, s.request)
		testutil.NoError(t, err)
		m := s.WorkerMetadata().Timing
		if m.Requests != min(i+1, 2) || m.Tail <= 0 || m.Decode < m.Tail || i >= 1 && m.Decode == m.Tail {
			t.Fatalf("step %d timing %+v", i, m)
		}
	}
	testutil.NoError(t, s.Close())
	next, err := r.Open(t.Context(), path)
	testutil.NoError(t, err)
	defer next.Close()
	if m := next.WorkerMetadata().Timing; m.Requests != 0 || m.Decode != 0 || m.Tail != 0 || m.Startup == 0 {
		t.Fatal(m)
	}
}

func TestWorkerExitReasonForInferenceReply(t *testing.T) {
	if got := exitReasonFor(errWorkerInference); got != "inference_failed" {
		t.Fatalf("inference reply reported as %q", got)
	}
	if got := exitReasonFor(ErrWorkerExited); got != WorkerExitReasonUnexpected {
		t.Fatalf("worker exit reported as %q", got)
	}
}
