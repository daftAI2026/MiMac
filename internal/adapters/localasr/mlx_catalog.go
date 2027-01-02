// [INPUT] Fixed MLX model, VAD and DFlash catalog entries and isolated model roots.
// [OUTPUT] Pinned local asset status, HTTPS downloads and scoped removal.
// [POS] External data support for the signed MLX worker.
package localasr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// MLXAssetKind identifies an independently installed data component.
type MLXAssetKind string

const (
	MLXAssetMain  MLXAssetKind = "main"
	MLXAssetVAD   MLXAssetKind = "vad"
	MLXAssetDraft MLXAssetKind = "draft"
)

// MLXAssetSource identifies the validated copy selected for the worker.
type MLXAssetSource string

const (
	MLXAssetSourceNone     MLXAssetSource = "none"
	MLXAssetSourceBundle   MLXAssetSource = "bundle"
	MLXAssetSourceExternal MLXAssetSource = "external"
)

// MLXAssetStatus reports fixed expected bytes even when an asset is absent.
type MLXAssetStatus struct {
	Source   MLXAssetSource
	Present  bool
	Verified bool
	Corrupt  bool
	Bytes    int64
}

// MLXModelStatus is safe for the host menu to inspect without launching Python.
type MLXModelStatus struct {
	Supported    bool
	RuntimeReady bool
	BackendReady bool
	Main         MLXAssetStatus
	VAD          MLXAssetStatus
	Draft        MLXAssetStatus
}

type mlxPinnedModel struct {
	main, draft []ModelFile
	largeMemory bool
}

type mlxResolvedAssets struct {
	main  string
	draft string
	vad   string
}

func pinnedMLXFiles(repo, revision string, files []ModelFile) []ModelFile {
	result := slices.Clone(files)
	for i := range result {
		result[i].DownloadURL = "https://huggingface.co/" + repo + "/resolve/" + revision + "/" + result[i].Path
	}
	return result
}

var mlxPinnedModels = map[string]mlxPinnedModel{
	"qwen3-asr-0-6b": {
		main: pinnedMLXFiles("mlx-community/Qwen3-ASR-0.6B-4bit", "313d850181767edf09f00a9c289becca70e58cd0", []ModelFile{
			{Path: "chat_template.json", Bytes: 1161, SHA256: "75a8cfca24f00de72d796fbfed6858fc9614ef3dabd8696684cc3bc03a9c58ff"},
			{Path: "config.json", Bytes: 7187, SHA256: "923618cf5ca452fda0253a6be5c1a17f94a2e4851d3b98beb45848565587bd72"},
			{Path: "generation_config.json", Bytes: 142, SHA256: "1da527824d81e07118facff437e03f2e24a23311e3bdeb2368973fe77e5f275c"},
			{Path: "merges.txt", Bytes: 1671853, SHA256: "8831e4f1a044471340f7c0a83d7bd71306a5b867e95fd870f74d0c5308a904d5"},
			{Path: "model.safetensors", Bytes: 708236945, SHA256: "70c7e67e588062adce4f10796e47ad42ead51c6671eda61a0987eae38ca95ddf"},
			{Path: "model.safetensors.index.json", Bytes: 71814, SHA256: "e3bb80ef0fd42a5be07b04e90c97d60460bbde8af3531e0bfe9100a61404d81a"},
			{Path: "preprocessor_config.json", Bytes: 330, SHA256: "45e120a4eda2c20c5d7f2ea9354e63536bf35e27aa573fb7cdf78017b378770d"},
			{Path: "tokenizer_config.json", Bytes: 12487, SHA256: "4942d005604266809309cabc9f4e9cb89ce855d59b14681fdc0e1cc62ea26c4c"},
			{Path: "vocab.json", Bytes: 2776833, SHA256: "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910"},
		}),
		draft: pinnedMLXFiles("wilsonzheng0327/Qwen3-ASR-0.6B-dflash", "75da55f3170c28ce70379b96921c1cf9a331d008", []ModelFile{
			{Path: "config.json", Bytes: 1858, SHA256: "de349d2f8494363a3a3641ca6554a3841e001f769de089974a5349c9580931da"},
			{Path: "model.safetensors", Bytes: 262451248, SHA256: "bbfc427b9e57cb3663d23ab796d05ca82070bbdfe4c42dc9a5813430a0ace219"},
		}),
	},
	"qwen3-asr-1-7b": {
		main: pinnedMLXFiles("mlx-community/Qwen3-ASR-1.7B-8bit", "a8379a2e2f9e313c9292cdf1af4055ab56d50d55", []ModelFile{
			{Path: "chat_template.json", Bytes: 1161, SHA256: "75a8cfca24f00de72d796fbfed6858fc9614ef3dabd8696684cc3bc03a9c58ff"},
			{Path: "config.json", Bytes: 7188, SHA256: "1b76b3b6c655fc54595da025f7a96474ad9fa86363303fbdd61a7d8483ccfaf7"},
			{Path: "generation_config.json", Bytes: 142, SHA256: "1da527824d81e07118facff437e03f2e24a23311e3bdeb2368973fe77e5f275c"},
			{Path: "merges.txt", Bytes: 1671853, SHA256: "8831e4f1a044471340f7c0a83d7bd71306a5b867e95fd870f74d0c5308a904d5"},
			{Path: "model.safetensors", Bytes: 2463307541, SHA256: "bf304b009cc7eca79283056f787b44c952d24ac22cec787b39732bba3c23c13c"},
			{Path: "model.safetensors.index.json", Bytes: 78968, SHA256: "0a5d0ec11188602242ff81a9969883d0fdeb98cd5d85cd1413089d897c201af5"},
			{Path: "preprocessor_config.json", Bytes: 330, SHA256: "45e120a4eda2c20c5d7f2ea9354e63536bf35e27aa573fb7cdf78017b378770d"},
			{Path: "tokenizer_config.json", Bytes: 12487, SHA256: "4942d005604266809309cabc9f4e9cb89ce855d59b14681fdc0e1cc62ea26c4c"},
			{Path: "vocab.json", Bytes: 2776833, SHA256: "ca10d7e9fb3ed18575dd1e277a2579c16d108e32f27439684afa0e10b1440910"},
		}),
		draft: pinnedMLXFiles("wilsonzheng0327/Qwen3-ASR-1.7B-dflash", "23a0db8ae3f0724ccb7227c969a57651ddade2e0", []ModelFile{
			{Path: "config.json", Bytes: 1858, SHA256: "890b34fd509f74fa8aeceaaea921d5d9a7110f177b75185aa54d4edb9f6af4e1"},
			{Path: "model.safetensors", Bytes: 725684336, SHA256: "00c32b078e3613073c0437e69519eb7811cbf97fcbd0066d05d62be7273670b8"},
		}),
		largeMemory: true,
	},
}

var mlxPinnedVAD = pinnedMLXFiles("mlx-community/silero-vad-v6", "2ebf4a5e10726a2e78ddd4d70eedfb6f1c33eb06", []ModelFile{
	{Path: "config.json", Bytes: 463, SHA256: "9fe1befb9692a0d4135adadc33f8075ef6d350bd2391b88d750f2c233f97fa0b"},
	{Path: "model.safetensors", Bytes: 1237860, SHA256: "65b6c5f0293cbc44d109e58bef78b474d9c65dedbee814cf0b90ef5f0d9150ff"},
})

func mlxMainFiles(modelID string) []ModelFile {
	return slices.Clone(mlxPinnedModels[modelID].main)
}

func mlxDraftFiles(modelID string) []ModelFile {
	return slices.Clone(mlxPinnedModels[modelID].draft)
}

func mlxVADFiles() []ModelFile { return slices.Clone(mlxPinnedVAD) }

func mlxModelMemoryGated(modelID string) bool { return mlxPinnedModels[modelID].largeMemory }

func mlxFilesFor(modelID string, asset MLXAssetKind) []ModelFile {
	model, ok := mlxPinnedModels[modelID]
	if !ok {
		return nil
	}
	switch asset {
	case MLXAssetMain:
		return slices.Clone(model.main)
	case MLXAssetDraft:
		return slices.Clone(model.draft)
	case MLXAssetVAD:
		return slices.Clone(mlxPinnedVAD)
	default:
		return nil
	}
}

func mlxExpectedAssetBytes(files []ModelFile) int64 {
	var total int64
	for _, file := range files {
		if file.Bytes > math.MaxInt64-total {
			return 0
		}
		total += file.Bytes
	}
	return total
}

// MLXDownloadSupported validates pinned static metadata. Runtime and memory
// compatibility are returned by InspectWithResources for the current Mac.
func MLXDownloadSupported(modelID string, asset MLXAssetKind) bool {
	files := mlxFilesFor(modelID, asset)
	if len(files) == 0 {
		return false
	}
	return validateDownloadModel(Recommendation{ID: modelID, Files: files}) == nil
}

func validatePinnedFiles(files []ModelFile, requireDownload bool) error {
	if len(files) == 0 {
		return errors.New("local ASR MLX: empty fixed file list")
	}
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		if !safeModelFileName(file.Path) || file.Bytes <= 0 || file.Bytes == math.MaxInt64 || seen[file.Path] {
			return fmt.Errorf("local ASR MLX: invalid file metadata for %q", file.Path)
		}
		seen[file.Path] = true
		decoded, err := hex.DecodeString(file.SHA256)
		if err != nil || len(decoded) != sha256.Size {
			return fmt.Errorf("local ASR MLX: invalid digest for %q", file.Path)
		}
		if requireDownload {
			parsed, err := url.Parse(file.DownloadURL)
			if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || filepath.Base(parsed.Path) != file.Path {
				return fmt.Errorf("local ASR MLX: invalid download URL for %q", file.Path)
			}
		}
	}
	return nil
}

func mlxDataDirectory(root string, modelID string, asset MLXAssetKind) string {
	return mlxBundleDirectory(filepath.Join(root, "MLX"), modelID, asset)
}

func mlxBundleDirectory(resources, modelID string, asset MLXAssetKind) string {
	if !filepath.IsAbs(resources) {
		return ""
	}
	base := resources
	large := modelID == "qwen3-asr-1-7b"
	switch asset {
	case MLXAssetMain:
		if large {
			return filepath.Join(base, "OfflineMLXLarge")
		}
		return filepath.Join(base, "OfflineMLX", "model")
	case MLXAssetDraft:
		if large {
			return filepath.Join(base, "OfflineDraftLarge")
		}
		return filepath.Join(base, "OfflineDraft")
	case MLXAssetVAD:
		return filepath.Join(base, "OfflineVAD")
	default:
		return ""
	}
}

func runtimeResourceReady(resources string) bool {
	if !filepath.IsAbs(resources) {
		return false
	}
	for _, directory := range []string{resources, filepath.Join(resources, "OfflineMLX"), filepath.Join(resources, "OfflineMLX", "bin")} {
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	python := filepath.Join(resources, "OfflineMLX", "bin", "python")
	info, err := os.Lstat(python)
	return err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm()&0111 != 0
}

func verifyMLXDirectory(ctx context.Context, directory string, files []ModelFile) error {
	if !filepath.IsAbs(directory) || len(files) == 0 {
		return errors.New("local ASR MLX: invalid asset directory")
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("local ASR MLX: asset directory is not a real directory")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	if len(entries) != len(files) {
		return errors.New("local ASR MLX: unexpected asset directory contents")
	}
	want := make(map[string]ModelFile, len(files))
	for _, file := range files {
		if !safeModelFileName(file.Path) || file.Bytes <= 0 || file.Bytes == math.MaxInt64 {
			return fmt.Errorf("local ASR MLX: invalid pinned asset %q", file.Path)
		}
		if _, duplicate := want[file.Path]; duplicate {
			return fmt.Errorf("local ASR MLX: duplicate pinned asset %q", file.Path)
		}
		if _, err := hex.DecodeString(file.SHA256); err != nil || len(file.SHA256) != 64 {
			return fmt.Errorf("local ASR MLX: invalid pinned digest for %q", file.Path)
		}
		want[file.Path] = file
	}
	for _, entry := range entries {
		file, ok := want[entry.Name()]
		if !ok {
			return fmt.Errorf("local ASR MLX: unexpected asset %q", entry.Name())
		}
		path := filepath.Join(directory, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("local ASR MLX: invalid asset %q", entry.Name())
		}
		if err := checkModelFile(ctx, path, file); err != nil {
			return fmt.Errorf("local ASR MLX: verify %q: %w", entry.Name(), err)
		}
		delete(want, entry.Name())
	}
	if len(want) != 0 {
		return errors.New("local ASR MLX: incomplete asset directory")
	}
	return ctx.Err()
}

// Check the model-owned tree starting at the configured data root. A
// symlink above it (such as /var on macOS) is outside this tree.
func checkMLXDataPath(root, dir string) error {
	if !filepath.IsAbs(root) || !filepath.IsAbs(dir) {
		return ErrManifest
	}
	root = filepath.Clean(root)
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return ErrManifest
	}
	for current := filepath.Clean(dir); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return ErrManifest
		}
		if current == root {
			return nil
		}
	}
}

func mlxAssetStatus(ctx context.Context, resources, root, modelID string, asset MLXAssetKind) (MLXAssetStatus, string) {
	files := mlxFilesFor(modelID, asset)
	status := MLXAssetStatus{Source: MLXAssetSourceNone, Bytes: mlxExpectedAssetBytes(files)}
	if len(files) == 0 {
		return status, ""
	}
	for _, candidate := range []struct {
		source MLXAssetSource
		path   string
	}{{MLXAssetSourceBundle, mlxBundleDirectory(resources, modelID, asset)}, {MLXAssetSourceExternal, mlxDataDirectory(root, modelID, asset)}} {
		if candidate.path == "" {
			continue
		}
		if candidate.source == MLXAssetSourceExternal {
			if err := checkMLXDataPath(root, candidate.path); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					status.Corrupt = true
				}
				continue
			}
		}
		info, err := os.Lstat(candidate.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			status.Corrupt = true
			continue
		}
		status.Present = true
		if err := verifyMLXDirectory(ctx, candidate.path, files); err != nil {
			if ctx.Err() != nil {
				return status, ""
			}
			status.Corrupt = true
			continue
		}
		status.Source, status.Verified = candidate.source, true
		status.Corrupt = false
		return status, candidate.path
	}
	return status, ""
}

func inspectMLXModelStatus(ctx context.Context, root, resources, modelID string) (MLXModelStatus, mlxResolvedAssets, error) {
	var status MLXModelStatus
	var resolved mlxResolvedAssets
	if _, ok := mlxPinnedModels[modelID]; !ok {
		return status, resolved, nil
	}
	status.Main, resolved.main = mlxAssetStatus(ctx, resources, root, modelID, MLXAssetMain)
	status.VAD, resolved.vad = mlxAssetStatus(ctx, resources, root, modelID, MLXAssetVAD)
	status.Draft, resolved.draft = mlxAssetStatus(ctx, resources, root, modelID, MLXAssetDraft)
	if err := ctx.Err(); err != nil {
		return status, resolved, err
	}
	native := runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" && mlxHostSupported()
	memory := !mlxModelMemoryGated(modelID) || mlxLargeMemorySupported(mlxPhysicalMemory())
	status.Supported = native && memory
	status.RuntimeReady = native && runtimeResourceReady(resources)
	status.BackendReady = status.Supported && status.RuntimeReady && status.Main.Verified
	return status, resolved, nil
}

func prepareMLXDirectory(root, modelID string, asset MLXAssetKind) (string, error) {
	if !filepath.IsAbs(root) || !MLXDownloadSupported(modelID, asset) {
		return "", errors.New("local ASR MLX: unsupported model asset")
	}
	path := mlxDataDirectory(root, modelID, asset)
	base := filepath.Join(root, "MLX")
	relative, err := filepath.Rel(base, path)
	if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("local ASR MLX: invalid data path")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("local ASR MLX: data root is not a real directory")
	}
	if err := os.Mkdir(base, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	for directory := base; ; {
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("local ASR MLX: data path is not a real directory")
		}
		if directory == path {
			break
		}
		rel, _ := filepath.Rel(directory, path)
		if rel == "." {
			break
		}
		first := strings.Split(rel, string(filepath.Separator))[0]
		directory = filepath.Join(directory, first)
		if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return path, nil
}

func secureMLXClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	secure := *client
	secure.CheckRedirect = func(request *http.Request, previous []*http.Request) error {
		if len(previous) >= 10 || request.URL.Scheme != "https" || request.URL.Hostname() == "" || request.URL.User != nil {
			return errors.New("MLX model download redirect must use HTTPS")
		}
		return nil
	}
	return &secure
}

func downloadMLXFiles(ctx context.Context, directory, modelID string, files []ModelFile, client *http.Client, onProgress func(DownloadProgress)) error {
	if len(files) == 0 || validateDownloadModel(Recommendation{ID: modelID, Files: files}) != nil {
		return errors.New("local ASR MLX: invalid pinned download metadata")
	}
	secure := secureMLXClient(client)
	total := mlxExpectedAssetBytes(files)
	if total <= 0 {
		return errors.New("local ASR MLX: invalid model size")
	}
	progress := newDownloadProgress(modelID, total, onProgress)
	var complete int64
	if onProgress != nil {
		progress.report(files[0].Path, 0, false, false)
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(directory, file.Path)
		valid, err := existingDownloadFileIsValid(ctx, path, file)
		if err != nil && !errors.Is(err, errModelFileMismatch) {
			return fmt.Errorf("local ASR MLX: check %s: %w", file.Path, err)
		}
		if valid {
			complete += file.Bytes
			progress.report(file.Path, complete, true, false)
			continue
		}
		if _, err := downloadModelFile(ctx, secure, directory, modelID, file, complete, progress, true); err != nil {
			return err
		}
		complete += file.Bytes
		progress.report(file.Path, complete, true, false)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return verifyMLXDirectory(ctx, directory, files)
}

// DownloadMLX installs one fixed data component. Main weights, VAD and DFlash
// use separate directories and can be removed or reused independently.
func DownloadMLX(ctx context.Context, root, modelID string, asset MLXAssetKind, onProgress func(DownloadProgress)) error {
	return DownloadMLXWithClient(ctx, root, modelID, asset, nil, onProgress)
}

// DownloadMLXWithClient is the fixtureable HTTPS implementation of DownloadMLX.
func DownloadMLXWithClient(ctx context.Context, root, modelID string, asset MLXAssetKind, client *http.Client, onProgress func(DownloadProgress)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	directory, err := prepareMLXDirectory(root, modelID, asset)
	if err != nil {
		return err
	}
	return downloadMLXFiles(ctx, directory, modelID, mlxFilesFor(modelID, asset), client, onProgress)
}

// RemoveMLXAsset sends only a complete, unchanged external component to trash.
func RemoveMLXAsset(ctx context.Context, root, modelID string, asset MLXAssetKind, trash func(string) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	files := mlxFilesFor(modelID, asset)
	if !filepath.IsAbs(root) || !MLXDownloadSupported(modelID, asset) || trash == nil {
		return ErrManifest
	}
	directory := mlxDataDirectory(root, modelID, asset)
	if err := checkMLXDataPath(root, directory); err != nil {
		return err
	}
	if asset == MLXAssetVAD {
		for other := range mlxPinnedModels {
			if other == modelID {
				continue
			}
			dir := mlxDataDirectory(root, other, MLXAssetMain)
			if err := checkMLXDataPath(root, dir); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return err
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				return errors.New("local ASR: detector shared with another installation")
			}
		}
	}
	if err := verifyMLXDirectory(ctx, directory, files); err != nil {
		return fmt.Errorf("%w: MLX asset changed", ErrManifest)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkMLXDataPath(root, directory); err != nil {
		return err
	}
	return trash(directory)
}

func mlxDataRoot(pluginPath string) string {
	if !filepath.IsAbs(pluginPath) {
		return ""
	}
	pluginDir := filepath.Dir(pluginPath)
	root := filepath.Dir(pluginDir)
	if filepath.Base(pluginDir) == "." || filepath.Base(root) == "." {
		return ""
	}
	return root
}

func mlxPluginPath(root, modelID string) string {
	return filepath.Join(root, modelID, "plugin.json")
}

func mlxPluginForModel(root, modelID string) *Plugin {
	model, ok := RecommendedModel(modelID)
	if !ok || !managedQwenModel(model) {
		return nil
	}
	return &Plugin{Path: mlxPluginPath(root, modelID), Manifest: model.ManagedManifest()}
}
