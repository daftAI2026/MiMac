// [INPUT] A pinned catalog model, the App's native worker bundle and a press's bounded PCM.
// [OUTPUT] One final transcript or error, with subprocess cancellation and idle reaping.
// [POS] Route-owned local inference. Update CLAUDE.md when its lifecycle changes.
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
	workerIdleTimeout  = 30 * time.Second
)

// Runtime belongs to one audio route. Closing that route also closes the
// process, so no model survives retirement or application shutdown.
type Runtime struct {
	resources      string
	idleTimeout    time.Duration
	command        func(context.Context, *Plugin, Recommendation) (*exec.Cmd, bool, error)
	lifetime       context.Context
	cancelLifetime context.CancelFunc

	mu             sync.Mutex
	worker         *modelWorker
	timer          *time.Timer
	idleGeneration uint64
	sequence       uint64
}

func NewRuntime(resources string) *Runtime {
	ctx, cancel := context.WithCancel(context.Background())
	return &Runtime{resources: resources, idleTimeout: workerIdleTimeout, lifetime: ctx, cancelLifetime: cancel}
}

func (r *Runtime) Close() error {
	r.cancelLifetime()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopIdleTimer()
	r.releaseWorker()
	return nil
}

func (r *Runtime) transcribe(ctx context.Context, plugin *Plugin, model Recommendation, pcm []byte) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopClosing := context.AfterFunc(r.lifetime, cancel)
	defer stopClosing()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if r.lifetime.Err() != nil {
		return "", errors.New("local ASR: runtime closed")
	}
	r.stopIdleTimer()

	if r.worker != nil && (r.worker.manifest != plugin.Path || r.worker.exited()) {
		r.releaseWorker()
	}
	cold := r.worker == nil
	if cold {
		if err := plugin.checkAssets(ctx); err != nil {
			return "", err
		}
		var cmd *exec.Cmd
		var speechWire bool
		var err error
		if r.command != nil {
			cmd, speechWire, err = r.command(ctx, plugin, model)
		} else {
			cmd, speechWire, err = workerCommand(r.resources, plugin, model)
		}
		if err != nil {
			return "", err
		}
		r.worker, err = startWorker(cmd, plugin.Path, speechWire)
		if err != nil {
			return "", fmt.Errorf("local ASR: launch worker: %w", err)
		}
	}

	worker := r.worker
	stop := context.AfterFunc(ctx, worker.kill)
	r.sequence++
	id := strconv.FormatUint(r.sequence, 10)
	var text string
	var err error
	if cold {
		err = worker.ready(model.ID)
	}
	if err == nil {
		text, err = worker.transcribe(id, pcm)
	}
	stop()
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	if err != nil {
		r.releaseWorker()
		return "", err
	}

	generation := r.idleGeneration
	r.timer = time.AfterFunc(r.idleTimeout, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.idleGeneration == generation {
			r.releaseWorker()
			r.timer = nil
		}
	})
	return strings.TrimSpace(text), nil
}

func (r *Runtime) stopIdleTimer() {
	r.idleGeneration++
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

func (r *Runtime) releaseWorker() {
	if r.worker != nil {
		r.worker.close()
		r.worker = nil
	}
}

func workerCommand(resources string, plugin *Plugin, model Recommendation) (*exec.Cmd, bool, error) {
	if !filepath.IsAbs(resources) {
		return nil, false, errors.New("local ASR: bundled runtime directory unavailable")
	}
	dir := filepath.Join(resources, "OfflineASR")
	if model.Runtime == "speech.cpp" {
		return exec.Command(filepath.Join(dir, "speech"), "worker", plugin.resolve(model.Files[0].Path), "--no-warmup"), true, nil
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
	manifest string
	cmd      *exec.Cmd
	input    *os.File
	output   *os.File
	lines    *bufio.Scanner
	done     chan struct{}
}

func startWorker(cmd *exec.Cmd, manifest string, speechWire bool) (*modelWorker, error) {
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
		manifest: manifest, cmd: cmd, input: parentInput, output: parentOutput, done: make(chan struct{}),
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
