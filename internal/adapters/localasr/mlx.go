// [INPUT] A build-pinned local runtime, architecture and managed model.
// [OUTPUT] One offline worker using the same pipe, lease and request priority.
// [POS] Optional Apple Silicon backend. The plugin never supplies executable paths.
package localasr

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// The MLX 0.33 arm64 payload has a higher deployment target than the app.
func mlxSystemVersionSupported(version string) bool {
	major, _, _ := strings.Cut(version, ".")
	n, err := strconv.ParseUint(major, 10, 16)
	return err == nil && n >= 15
}

// The 1.7B 8-bit worker can reach ready and still exhaust an 8 GiB
// machine on first inference. Decide before launch, never after sending PCM.
func mlxLargeMemorySupported(bytes uint64) bool { return bytes > 8<<30 }

// Only the resource directory used for the bundled workers may provide MLX.
// Model manifests and the execution environment cannot redirect the interpreter.
func (r *Runtime) mlxDirectory(load *workerLoad) string {
	if load.pin == bundledBackend || !managedQwenModel(load.model) || runtime.GOARCH != "arm64" ||
		!filepath.IsAbs(r.resources) || !mlxHostSupported() {
		return ""
	}
	if load.model.ID == "qwen3-asr-1-7b" && !mlxLargeMemorySupported(mlxPhysicalMemory()) {
		return ""
	}
	return filepath.Join(r.resources, "OfflineMLX")
}

//go:embed mlx_draft.py
var mlxDraft string

//go:embed mlx_worker.py
var mlxSource string

type backendChoice uint8

const (
	autoBackend backendChoice = iota
	bundledBackend
	mlxBackend
)

func mlxCommand(goos, arch, root string, model Recommendation) *exec.Cmd {
	if goos != "darwin" || arch != "arm64" || !filepath.IsAbs(root) ||
		!managedQwenModel(model) {
		return nil
	}
	python, assets := filepath.Join(root, "bin", "python"), filepath.Join(root, "model")
	switch model.ID {
	case "qwen3-asr-0-6b":
	case "qwen3-asr-1-7b":
		assets = filepath.Join(filepath.Dir(root), "OfflineMLXLarge")
	default:
		return nil
	}
	for _, dir := range []string{root, filepath.Dir(python), assets} {
		if f, err := os.Lstat(dir); err != nil || !f.IsDir() {
			return nil
		}
	}
	if f, err := os.Lstat(python); err != nil || !f.Mode().IsRegular() || f.Mode().Perm()&0111 == 0 {
		return nil
	}
	cmd := exec.Command(python, "-I", "-B", "-u", "-c", mlxDraft+"\n"+mlxSource, "--model-id", model.ID, "--cache-limit-mb", "512", assets)
	cmd.Env = []string{"HF_HUB_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1", "TOKENIZERS_PARALLELISM=false", "OPENBLAS_NUM_THREADS=1", "PATH=/usr/bin:/bin"}
	return cmd
}

// Selection ends at ready. A recovered suffix or a replacement after a
// preview timeout stays with the original backend, even if assets disappeared.
func (r *Runtime) start(ctx context.Context, load *workerLoad, root string) (*modelWorker, error) {
	plugin, model := load.plugin, load.model
	if err := plugin.checkAssets(ctx); err != nil {
		return nil, err
	}
	if r.command != nil {
		cmd, wire, err := r.command(ctx, plugin, model)
		if err != nil {
			return nil, err
		}
		return launchReady(ctx, cmd, wire, model.ID, bundledBackend)
	}
	if load.pin != bundledBackend {
		cmd := mlxCommand(runtime.GOOS, runtime.GOARCH, root, model)
		if cmd != nil {
			startup, cancel := context.WithTimeout(ctx, 12*time.Second)
			worker, err := launchReady(startup, cmd, true, model.ID, mlxBackend)
			cancel()
			if err == nil || load.pin == mlxBackend {
				return worker, err
			}
			load.mlxFallback = true
			// launchReady has reaped the failed child. No PCM was sent.
			if cause := contextError(ctx); cause != nil {
				return nil, cause
			}
		} else if load.pin == mlxBackend {
			return nil, errors.New("local ASR: selected MLX backend unavailable")
		}
	}
	cmd, wire, err := workerCommand(r.resources, plugin, model, load.reason)
	if err != nil {
		return nil, err
	}
	return launchReady(ctx, cmd, wire, model.ID, bundledBackend)
}
