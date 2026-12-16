// [INPUT] A pinned catalog model, route lifecycle, host activity and bounded PCM.
// [OUTPUT] One final transcript or error, with shared warmup and synchronous subprocess reclamation.
// [POS] Host-leased local inference. Update CLAUDE.md when its lifecycle changes.
package localasr

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	workerProtocol     = 3
	workerMessageLimit = 1 << 20
	workerIdleTimeout  = 10 * time.Minute
)

// Runtime belongs to the live route or a standalone recorded task. The host
// exclusively leases it until the recognizer has closed.
type Runtime struct {
	resources   string
	idleTimeout time.Duration
	command     func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error)
	keepRunning func(string) func()

	launches       sync.WaitGroup
	requestMu      sync.Mutex // Only one request may use the worker protocol at a time.
	mu             sync.Mutex
	closed         bool
	load           *workerLoad
	presses        int
	decoding       bool
	timer          *time.Timer
	idleGeneration uint64
	sequence       uint64
}

type startupReason uint8

const (
	startupForPress startupReason = iota + 1
	startupForWarmup
)

const (
	activityForPressStartup = "Starting local speech model for recognition"
	activityForDecode       = "Recognizing with local speech model"
	activityForWarmup       = "Preparing local speech model"
)

// workerLoad owns the sole startup and its process. Closing done publishes
// worker and err, including when retirement interrupted the launch.
type workerLoad struct {
	plugin         *Plugin
	reason         startupReason
	cancel         context.CancelFunc
	done           chan struct{}
	worker         *modelWorker
	err            error
	releaseStartup func()
}

func NewRuntime(resources string, keepRunning func(string) func()) *Runtime {
	return &Runtime{resources: resources, idleTimeout: workerIdleTimeout, keepRunning: keepRunning}
}

func (r *Runtime) Close() error {
	r.mu.Lock()
	r.closed = true
	r.releaseWorker()
	r.mu.Unlock()
	// Startup activity releases marshal to the UI. Only the background owner
	// joins them, after publication is fenced and with no runtime lock held.
	r.launches.Wait()
	return nil
}

// Reclaim interrupts startup or inference and waits for the child to exit.
func (r *Runtime) Reclaim() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseWorker()
}

// ReclaimIdle sheds the model before sleep while preserving a press in progress.
func (r *Runtime) ReclaimIdle() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.presses == 0 && !r.decoding {
		r.releaseWorker()
	}
}

// Warm prepares a managed manifest on its owning route. Loopback imports
// continue to be served by their existing endpoint.
func (r *Runtime) Warm(ctx context.Context, path string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	plugin, err := readManifest(ctx, path)
	if err != nil {
		return err
	}
	if model, managed := plugin.managedModel(); managed {
		load := r.warm(ctx, plugin, model)
		if load == nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			return context.Canceled
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-load.done:
			return load.err
		}
	}
	return ctx.Err()
}

func (r *Runtime) warm(ctx context.Context, plugin *Plugin, model Recommendation) *workerLoad {
	if ctx == nil || ctx.Err() != nil {
		return nil
	}
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return nil
	}
	release := r.acquireActivity(activityForWarmup)
	r.mu.Lock()
	if ctx.Err() != nil || r.closed {
		r.mu.Unlock()
		release()
		return nil
	}
	load, created := r.ensureWorker(plugin, model, startupForWarmup, release)
	r.mu.Unlock()
	if !created {
		release()
	}
	return load
}

func (r *Runtime) beginPress(ctx context.Context, plugin *Plugin, model Recommendation) (*workerLoad, func(), error) {
	r.mu.Lock()
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		return nil, nil, err
	}
	if r.closed {
		r.mu.Unlock()
		return nil, nil, context.Canceled
	}
	if load := r.matchingWorker(plugin); load != nil {
		r.presses++
		r.stopIdleTimer()
		r.mu.Unlock()
		return load, r.pressRelease(ctx), nil
	}
	r.mu.Unlock()

	// KeepRunning marshals synchronously to MyGo's main thread. Acquire before
	// taking Runtime.mu so a suspend callback can always reclaim the route.
	releaseStartup := r.acquireActivity(activityForPressStartup)
	r.mu.Lock()
	if err := ctx.Err(); err != nil {
		r.mu.Unlock()
		releaseStartup()
		return nil, nil, err
	}
	if r.closed {
		r.mu.Unlock()
		releaseStartup()
		return nil, nil, context.Canceled
	}
	r.presses++
	r.stopIdleTimer()
	load, created := r.ensureWorker(plugin, model, startupForPress, releaseStartup)
	r.mu.Unlock()
	if !created {
		releaseStartup()
	}
	return load, r.pressRelease(ctx), nil
}

func (r *Runtime) pressRelease(ctx context.Context) func() {
	var once sync.Once
	releasePress := func() {
		r.mu.Lock()
		r.presses--
		if r.presses == 0 && !r.decoding && r.load != nil {
			select {
			case <-r.load.done:
				r.scheduleIdle()
			default:
				r.releaseWorker()
			}
		}
		r.mu.Unlock()
	}
	release := func() { once.Do(releasePress) }
	stop := context.AfterFunc(ctx, release)
	return func() {
		stop()
		release()
	}
}

func (r *Runtime) acquireActivity(reason string) func() {
	if r.keepRunning == nil {
		return func() {}
	}
	release := r.keepRunning(reason)
	if release == nil {
		return func() {}
	}
	var once sync.Once
	return func() { once.Do(release) }
}

// ensureWorker is called with mu held. A matching press and Drain share the
// same load, including its initialization result, with route warmup.
func (r *Runtime) matchingWorker(plugin *Plugin) *workerLoad {
	load := r.load
	if load == nil || load.plugin.Path != plugin.Path || load.plugin.legacyDownload != plugin.legacyDownload ||
		!sameManifest(load.plugin.Manifest, plugin.Manifest) {
		return nil
	}
	select {
	case <-load.done:
		if load.err != nil || load.worker == nil || load.worker.exited() {
			return nil
		}
	default:
	}
	r.stopIdleTimer()
	return load
}

// ensureWorker is called with mu held and may return an existing matching load.
func (r *Runtime) ensureWorker(plugin *Plugin, model Recommendation, reason startupReason, releaseStartup func()) (*workerLoad, bool) {
	if load := r.matchingWorker(plugin); load != nil {
		return load, false
	}
	r.releaseWorker()
	ctx, cancel := context.WithTimeout(context.Background(), DrainTimeout)
	load := &workerLoad{plugin: plugin, reason: reason, cancel: cancel, done: make(chan struct{}), releaseStartup: releaseStartup}
	r.load = load
	r.launches.Go(func() { r.launch(ctx, load, model) })
	return load, true
}

func (r *Runtime) launch(ctx context.Context, load *workerLoad, model Recommendation) {
	load.worker, load.err = r.start(ctx, load.plugin, model, load.reason)
	releaseStartup := load.releaseStartup
	load.releaseStartup = nil
	close(load.done)
	// Publish completion before releasing through MyGo's synchronous main-thread
	// bridge. A sleep/lock callback may be waiting for done on that thread.
	if releaseStartup != nil {
		releaseStartup()
	}
	r.mu.Lock()
	if r.load == load {
		if load.err != nil {
			r.releaseWorker()
		} else {
			r.scheduleIdle()
		}
	}
	r.mu.Unlock()
	if load.err == nil {
		<-load.worker.done
		r.mu.Lock()
		if r.load == load {
			r.releaseWorker()
		}
		r.mu.Unlock()
	}
}

func (r *Runtime) start(ctx context.Context, plugin *Plugin, model Recommendation, reason startupReason) (*modelWorker, error) {
	if err := plugin.checkAssets(ctx); err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	var speechWire bool
	var err error
	if r.command != nil {
		cmd, speechWire, err = r.command(ctx, plugin, model)
	} else {
		cmd, speechWire, err = workerCommand(r.resources, plugin, model, reason)
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	worker, err := startWorker(cmd, speechWire)
	if err != nil {
		return nil, fmt.Errorf("local ASR: launch worker: %w", err)
	}
	stop := context.AfterFunc(ctx, worker.kill)
	err = worker.ready(model.ID)
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		worker.close()
		return nil, err
	}
	return worker, nil
}

func (r *Runtime) transcribe(ctx context.Context, pcm []byte, load *workerLoad) (string, error) {
	r.requestMu.Lock()
	defer r.requestMu.Unlock()
	r.mu.Lock()
	if ctx.Err() != nil || r.closed {
		r.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", context.Canceled
	}
	if load == nil || r.load != load {
		r.mu.Unlock()
		if load == nil {
			return "", context.Canceled
		}
		<-load.done
		if load.err != nil {
			return "", load.err
		}
		return "", context.Canceled
	}
	r.stopIdleTimer()
	r.decoding = true
	r.sequence++
	id := strconv.FormatUint(r.sequence, 10)
	r.mu.Unlock()

	releaseActivity := r.acquireActivity(activityForDecode)
	text, err := load.transcribe(ctx, id, pcm)
	releaseActivity()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.decoding = false
	if r.load != load {
		if err == nil || r.closed {
			err = context.Canceled
		}
	} else if err != nil {
		r.releaseWorker()
	}
	r.scheduleIdle()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(text), nil
}

func (l *workerLoad) transcribe(ctx context.Context, id string, pcm []byte) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-l.done:
	}
	if l.err != nil {
		return "", l.err
	}
	stop := context.AfterFunc(ctx, l.worker.kill)
	text, err := l.worker.transcribe(id, pcm)
	stop()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return text, err
}

func (r *Runtime) scheduleIdle() {
	if r.load == nil || r.presses != 0 || r.decoding {
		return
	}
	select {
	case <-r.load.done:
	default:
		return
	}
	r.stopIdleTimer()
	generation := r.idleGeneration
	r.timer = time.AfterFunc(r.idleTimeout, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.idleGeneration == generation {
			r.releaseWorker()
		}
	})
}

func (r *Runtime) stopIdleTimer() {
	r.idleGeneration++
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

func (r *Runtime) releaseWorker() {
	r.stopIdleTimer()
	if r.load == nil {
		return
	}
	load := r.load
	load.cancel()
	<-load.done
	if load.worker != nil {
		load.worker.close()
	}
	r.load = nil
}

func workerCommand(resources string, plugin *Plugin, model Recommendation, reason startupReason) (*exec.Cmd, bool, error) {
	if !filepath.IsAbs(resources) {
		return nil, false, errors.New("local ASR: bundled runtime directory unavailable")
	}
	dir := filepath.Join(resources, "OfflineASR")
	if model.Runtime == "speech.cpp" {
		args := []string{"worker", plugin.resolve(model.Files[0].Path)}
		if reason == startupForPress {
			args = append(args, "--no-warmup")
		}
		return exec.Command(filepath.Join(dir, "speech"), args...), true, nil
	}

	var kind string
	var args []string
	switch model.Runtime {
	case "whisper.cpp":
		kind = "whisper"
		args = []string{"--model", plugin.resolve(model.Files[0].Path)}
	case "sherpa-onnx":
		switch model.ID {
		case "sherpa-paraformer-zh":
			kind = "paraformer"
		case "sherpa-sensevoice-small":
			kind = "sensevoice"
		case "sherpa-firered-asr2-ctc":
			kind = "firered"
		case "sherpa-parakeet-tdt-v3":
			kind = "parakeet"
		}
		args = []string{"--tokens", plugin.resolve("tokens.txt")}
		if kind == "parakeet" {
			args = append(args,
				"--encoder", plugin.resolve("encoder.int8.onnx"),
				"--decoder", plugin.resolve("decoder.int8.onnx"),
				"--joiner", plugin.resolve("joiner.int8.onnx"))
		} else {
			args = append(args, "--model", plugin.resolve("model.int8.onnx"))
		}
	}
	if kind == "" {
		return nil, false, fmt.Errorf("local ASR: no bundled runtime for %s", model.ID)
	}
	options := []string{"--protocol-version", strconv.Itoa(workerProtocol), "--model-type", kind, "--model-id", model.ID}
	return exec.Command(filepath.Join(dir, "mimac-offline-asr-worker"), append(options, args...)...), false, nil
}

type modelWorker struct {
	cmd    *exec.Cmd
	input  *os.File
	output *os.File
	lines  *bufio.Scanner
	done   chan struct{}
}

func startWorker(cmd *exec.Cmd, speechWire bool) (*modelWorker, error) {
	childInput, parentInput, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childInput.Close()
	parentOutput, childOutput, err := os.Pipe()
	if err != nil {
		_ = parentInput.Close()
		return nil, err
	}
	defer childOutput.Close()
	cmd.Stdin, cmd.Stdout = childInput, childOutput
	if err := cmd.Start(); err != nil {
		_ = parentInput.Close()
		_ = parentOutput.Close()
		return nil, err
	}
	worker := &modelWorker{
		cmd: cmd, input: parentInput, output: parentOutput, done: make(chan struct{}),
	}
	if speechWire {
		worker.lines = bufio.NewScanner(parentOutput)
		worker.lines.Buffer(make([]byte, 4096), workerMessageLimit)
	}
	go func() {
		_ = cmd.Wait()
		close(worker.done)
	}()
	return worker, nil
}

func (w *modelWorker) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func (w *modelWorker) kill() {
	_ = w.cmd.Process.Kill()
}

func (w *modelWorker) close() {
	_ = w.input.Close()
	w.kill()
	<-w.done
	_ = w.output.Close()
}

type workerResponse struct {
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	ModelID  string          `json:"model_id"`
	Protocol int             `json:"protocol"`
	Version  json.RawMessage `json:"version"`
	Text     string          `json:"text"`
}

func (w *modelWorker) ready(modelID string) error {
	response, err := w.read()
	if err != nil {
		return fmt.Errorf("local ASR: worker initialization: %w", err)
	}
	if response.Type != "ready" ||
		(w.lines != nil && response.Protocol != workerProtocol) ||
		(w.lines == nil && (string(response.Version) != strconv.Itoa(workerProtocol) || response.ModelID != modelID)) {
		return errors.New("local ASR: worker could not load the model or has an incompatible protocol")
	}
	return nil
}

func (w *modelWorker) read() (workerResponse, error) {
	var response workerResponse
	var data []byte
	if w.lines != nil {
		if !w.lines.Scan() {
			return response, errors.Join(io.EOF, w.lines.Err())
		}
		data = w.lines.Bytes()
	} else {
		var length uint32
		if err := binary.Read(w.output, binary.BigEndian, &length); err != nil {
			return response, err
		}
		if length == 0 || length > workerMessageLimit {
			return response, errors.New("invalid worker message length")
		}
		data = make([]byte, length)
		if _, err := io.ReadFull(w.output, data); err != nil {
			return response, err
		}
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return response, errors.New("invalid worker message")
	}
	return response, nil
}

func (w *modelWorker) transcribe(id string, pcm []byte) (string, error) {
	if err := w.send(id, pcm); err != nil {
		return "", fmt.Errorf("local ASR: send PCM: %w", err)
	}
	for {
		response, err := w.read()
		if err != nil {
			return "", fmt.Errorf("local ASR: read result: %w", err)
		}
		if response.ID != id || (w.lines == nil && string(response.Version) != strconv.Itoa(workerProtocol)) {
			return "", errors.New("local ASR: unexpected worker response")
		}
		switch response.Type {
		case "progress":
			continue
		case "end", "result":
			return response.Text, nil
		case "cancelled":
			return "", context.Canceled
		default:
			return "", errors.New("local ASR: worker inference failed")
		}
	}
}

func (w *modelWorker) send(id string, pcm []byte) error {
	if w.lines != nil {
		encoder := json.NewEncoder(w.input)
		const chunkSize = 64 << 10
		for offset := 0; offset < len(pcm); offset += chunkSize {
			chunk := map[string]any{
				"type": "chunk", "id": id, "seq": offset / chunkSize, "pcm": pcm[offset:min(offset+chunkSize, len(pcm))],
			}
			if err := encoder.Encode(chunk); err != nil {
				return err
			}
		}
		return encoder.Encode(map[string]any{"type": "transcribe", "id": id, "sample_rate": SampleRate})
	}

	header, err := json.Marshal(map[string]any{
		"version": workerProtocol, "id": id, "op": "transcribe", "sample_rate": SampleRate,
		"channels": 1, "sample_format": "s16le", "frames": len(pcm) / 2, "language": "auto",
	})
	if err != nil {
		return err
	}
	if err := binary.Write(w.input, binary.BigEndian, uint32(len(header))); err != nil {
		return err
	}
	if _, err := w.input.Write(header); err != nil {
		return err
	}
	_, err = w.input.Write(pcm)
	return err
}
