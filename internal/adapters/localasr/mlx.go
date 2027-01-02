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

func mlxCommandForAssets(goos, arch, runtimeRoot, modelDir, draftDir, vadDir string, model Recommendation, dflashEnabled bool) *exec.Cmd {
	if goos != "darwin" || arch != "arm64" || !filepath.IsAbs(runtimeRoot) || !filepath.IsAbs(modelDir) || !managedQwenModel(model) {
		return nil
	}
	python := filepath.Join(runtimeRoot, "bin", "python")
	for _, dir := range []string{runtimeRoot, filepath.Dir(python), modelDir} {
		f, err := os.Lstat(dir)
		if err != nil || !f.IsDir() || f.Mode()&os.ModeSymlink != 0 {
			return nil
		}
	}
	info, err := os.Lstat(python)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0111 == 0 {
		return nil
	}
	if !dflashEnabled {
		draftDir = ""
	}
	args := []string{"-I", "-B", "-u", "-c", mlxDraft + "\n" + mlxSource, "--model-id", model.ID, "--dflash-enabled", strconv.FormatBool(dflashEnabled)}
	if draftDir != "" && filepath.IsAbs(draftDir) {
		args = append(args, "--draft", draftDir)
	}
	if vadDir != "" && filepath.IsAbs(vadDir) {
		args = append(args, "--vad", vadDir)
	}
	args = append(args, "--cache-limit-mb", "512", modelDir)
	cmd := exec.Command(python, args...)
	cmd.Env = []string{"HF_HUB_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1", "TOKENIZERS_PARALLELISM=false", "OPENBLAS_NUM_THREADS=1", "PATH=/usr/bin:/bin"}
	return cmd
}

// Selection ends at ready. A recovered suffix or a replacement after a
// preview timeout stays with the original backend, even if assets disappeared.
func (r *Runtime) start(ctx context.Context, load *workerLoad, root string) (*modelWorker, error) {
	plugin, model := load.plugin, load.model
	if r.command != nil {
		if err := plugin.checkAssets(ctx); err != nil {
			return nil, err
		}
		cmd, wire, err := r.command(ctx, plugin, model)
		if err != nil {
			return nil, err
		}
		return launchReady(ctx, cmd, wire, model.ID, bundledBackend)
	}
	if load.pin != bundledBackend {
		var cmd *exec.Cmd
		if managedQwenModel(model) {
			dataRoot := mlxDataRoot(plugin.Path)
			status, assets, err := inspectMLXModelStatus(ctx, dataRoot, r.resources, model.ID)
			if err != nil {
				return nil, err
			}
			if status.BackendReady && root != "" {
				cmd = mlxCommandForAssets(runtime.GOOS, runtime.GOARCH, root, assets.main, draftPathIfEnabled(status, assets, load.dflashEnabled), assets.vad, model, load.dflashEnabled)
			}
		}
		if cmd != nil {
			startup, cancel := context.WithTimeout(ctx, 12*time.Second)
			worker, err := launchReadyWithOptions(startup, cmd, true, model.ID, mlxBackend, load.dflashEnabled)
			cancel()
			if err == nil {
				load.pin = mlxBackend
				return worker, err
			}
			if load.pin == mlxBackend {
				return nil, err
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
	if err := plugin.checkAssets(ctx); err != nil {
		return nil, err
	}
	cmd, wire, err := workerCommand(r.resources, plugin, model, load.reason)
	if err != nil {
		return nil, err
	}
	return launchReady(ctx, cmd, wire, model.ID, bundledBackend)
}

func draftPathIfEnabled(status MLXModelStatus, assets mlxResolvedAssets, enabled bool) string {
	if enabled && status.Draft.Verified {
		return assets.draft
	}
	return ""
}
