// [INPUT] Catalog metadata and the selected model's plugin.json.
// [OUTPUT] A validated pinned model or imported HTTP plugin with its files.
// [POS] Catalog discovery, manifest compatibility and verified file identity caching. Update CLAUDE.md when this changes.
// Package localasr runs built-in models locally and connects imported plugins to loopback services.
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
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"mimac.local/mimac/internal/adapters/openaispeech"
)

const (
	SampleRate   = 16000
	DrainTimeout = 62 * time.Second
	maxManifest  = 64 << 10
)

var (
	ErrManifest     = errors.New("local ASR: invalid plugin manifest")
	ErrNoPlugin     = errors.New("local ASR: no plugin.json found")
	ErrChoose       = errors.New("local ASR: set selected to a plugin ID")
	ErrAssets       = errors.New("local ASR: model files unavailable or invalid")
	ErrAssetMissing = errors.New("local ASR: required model file is missing")
	ErrSetup        = errors.New("local ASR: model files verified, catalog manifest required")

	pluginID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

type Manifest struct {
	ID          string      `json:"id"`
	DisplayName string      `json:"display_name"`
	Transport   string      `json:"transport"`
	Endpoint    string      `json:"endpoint"`
	Model       string      `json:"model,omitempty"`
	SampleRate  int         `json:"sample_rate"`
	ModelFiles  []ModelFile `json:"model_files"`
}

type ModelFile struct {
	Path        string `json:"path"`
	Bytes       int64  `json:"bytes,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
}

type Plugin struct {
	Path           string
	legacyDownload bool
	Manifest
}

type ModelChoice struct {
	ID            string
	DisplayName   string
	Imported      bool
	Installed     bool
	Ready         bool
	NeedsManifest bool
	// GGUFInstalled and GGUFReady describe only the existing bundled-runtime
	// model files. Installed and Ready include MLX when resources are supplied.
	GGUFInstalled bool
	GGUFReady     bool
	MLX           MLXModelStatus
}

type Catalog struct {
	Models     []ModelChoice
	SelectedID string
	Plugin     *Plugin
}

// Inspect reads the available manifests and checks the assets of the selected
// model. The service is contacted only when a completed recording is sent.
func Inspect(ctx context.Context, root string) (Catalog, error) {
	return inspect(ctx, root, "")
}

// InspectWithResources also probes the app resource MLX runtime and the
// independently pinned MLX data. It never starts a worker or changes selection.
func InspectWithResources(ctx context.Context, root, resources string) (Catalog, error) {
	return inspect(ctx, root, resources)
}

func inspect(ctx context.Context, root, resources string) (Catalog, error) {
	var catalog Catalog
	if err := ctx.Err(); err != nil {
		return catalog, err
	}
	if !filepath.IsAbs(root) {
		return catalog, fmt.Errorf("%w: plugin root must be absolute", ErrManifest)
	}
	for _, model := range recommendations {
		choice, err := inspectRecommendedModel(ctx, root, model)
		if err != nil {
			return catalog, err
		}
		choice.GGUFInstalled = choice.Installed
		choice.GGUFReady = choice.Ready
		if model.Family == FamilyQwen {
			status, _, err := inspectMLXModelStatus(ctx, root, resources, model.ID)
			if err != nil {
				return catalog, err
			}
			choice.MLX = status
			if status.Main.Verified {
				choice.Installed = true
			}
			if resources != "" && status.BackendReady && !choice.Imported {
				choice.Ready = true
				choice.NeedsManifest = false
			}
		}
		catalog.Models = append(catalog.Models, choice)
	}
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return catalog, err
	}
	var installed []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return catalog, err
		}
		id := entry.Name()
		if (!entry.IsDir() && entry.Type()&os.ModeSymlink == 0) || !pluginID.MatchString(id) {
			continue
		}
		candidate, err := readManifest(ctx, filepath.Join(root, id, "plugin.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		installed = append(installed, id)
		// Keep a broken installation selectable so its actual error is visible.
		name := id
		if err == nil {
			name = candidate.DisplayName
		}
		index := slices.IndexFunc(catalog.Models, func(model ModelChoice) bool { return model.ID == id })
		choice := ModelChoice{ID: id, DisplayName: name, Imported: true}
		if err == nil {
			choice.Installed, err = modelFilesPresent(ctx, filepath.Dir(filepath.Join(root, id, "plugin.json")), candidate.ModelFiles)
			if err != nil {
				return catalog, err
			}
			choice.Ready = choice.Installed
		}
		if index < 0 {
			catalog.Models = append(catalog.Models, choice)
		} else if err == nil {
			if _, pinned := candidate.catalogEntry(); !pinned {
				catalog.Models[index] = choice
			}
		}
	}
	for _, model := range catalog.Models {
		if model.MLX.Main.Verified && !slices.Contains(installed, model.ID) {
			installed = append(installed, model.ID)
		}
	}
	selection, err := readSmallFile(filepath.Join(root, "selected"), 256)
	switch {
	case err == nil:
		catalog.SelectedID = strings.TrimSpace(string(selection))
		if !pluginID.MatchString(catalog.SelectedID) {
			catalog.SelectedID = ""
			return catalog, ErrChoose
		}
	case !errors.Is(err, os.ErrNotExist):
		return catalog, err
	case len(installed) == 0:
		return catalog, ErrNoPlugin
	case len(installed) == 1:
		catalog.SelectedID = installed[0]
	default:
		return catalog, ErrChoose
	}
	path := filepath.Join(root, catalog.SelectedID, "plugin.json")
	// A valid MLX installation can be used independently of the GGUF
	// payload. Preserve custom manifests and reject malformed profiles.
	for _, choice := range catalog.Models {
		if choice.ID == catalog.SelectedID && !choice.Imported && choice.MLX.BackendReady {
			catalog.Plugin, err = loadWithVerifiedMLX(ctx, root, choice.ID)
			return catalog, err
		}
	}
	catalog.Plugin, err = load(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		if model, recommended := RecommendedModel(catalog.SelectedID); recommended {
			preview := Plugin{Path: path, Manifest: model.ManifestTemplate()}
			if err := preview.checkAssets(ctx); err != nil {
				return catalog, err
			}
			return catalog, ErrSetup
		}
		return catalog, fmt.Errorf("%w: %s/plugin.json", ErrNoPlugin, catalog.SelectedID)
	}
	return catalog, err
}

func inspectRecommendedModel(ctx context.Context, root string, recommendation Recommendation) (ModelChoice, error) {
	choice := ModelChoice{ID: recommendation.ID, DisplayName: recommendation.Name}
	directory := filepath.Join(root, recommendation.ID)
	manifest, err := readManifest(ctx, filepath.Join(directory, "plugin.json"))
	if errors.Is(err, os.ErrNotExist) || err != nil {
		choice.Installed, err = modelFilesPresent(ctx, directory, recommendation.Files)
		if err != nil {
			return choice, err
		}
		choice.NeedsManifest = choice.Installed
		return choice, nil
	}
	if _, knownCatalogModel := manifest.catalogEntry(); !knownCatalogModel {
		choice.DisplayName = manifest.DisplayName
		choice.Imported = true
		choice.Installed, err = modelFilesPresent(ctx, directory, manifest.ModelFiles)
		if err != nil {
			return choice, err
		}
		choice.Ready = choice.Installed
		return choice, nil
	}
	if _, managed := manifest.managedModel(); !managed {
		choice.DisplayName = manifest.DisplayName
		choice.Imported = true
	}
	files := manifest.catalogFiles(recommendation)
	choice.Installed, err = modelFilesPresent(ctx, directory, files)
	if err != nil {
		return choice, err
	}
	choice.Ready = choice.Installed
	return choice, nil
}

func (manifest *Plugin) catalogFiles(recommendation Recommendation) []ModelFile {
	files := slices.Clone(manifest.ModelFiles)
	for _, expected := range recommendation.Files {
		if !slices.ContainsFunc(files, func(file ModelFile) bool { return filepath.Base(file.Path) == expected.Path }) {
			files = append(files, expected)
		}
	}
	return files
}

func modelFilesPresent(ctx context.Context, directory string, files []ModelFile) (bool, error) {
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		want := file
		want.SHA256 = ""
		path := file.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(directory, path)
		}
		if err := checkModelFile(ctx, path, want); err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, nil
		}
	}
	return true, nil
}

func Discover(ctx context.Context, root string) (*Plugin, error) {
	catalog, err := Inspect(ctx, root)
	return catalog.Plugin, err
}

// Called only with a verified MLX runtime and the exact pinned main
// model. Never reinterpret an imported endpoint as a managed worker.
func loadWithVerifiedMLX(ctx context.Context, root, id string) (*Plugin, error) {
	p, err := readManifest(ctx, mlxPluginPath(root, id))
	if errors.Is(err, os.ErrNotExist) {
		if managed := mlxPluginForModel(root, id); managed != nil {
			return managed, nil
		}
		return nil, ErrManifest
	}
	if err != nil {
		return nil, err
	}
	if model, managed := p.managedModel(); managed && managedQwenModel(model) {
		return p, nil
	}
	if err := p.checkAssets(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func load(ctx context.Context, path string) (*Plugin, error) {
	p, err := readManifest(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := p.checkAssets(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// ReadModelManifest checks menu metadata and file presence without hashing
// model contents. Runtime.OpenVerified still validates assets at admission.
func ReadModelManifest(ctx context.Context, root, id string) (*Plugin, error) {
	if !pluginID.MatchString(id) {
		return nil, ErrManifest
	}
	dir := filepath.Join(root, id)
	p, err := readManifest(ctx, filepath.Join(dir, "plugin.json"))
	if err != nil {
		return nil, err
	}
	files := p.ModelFiles
	if pinned, ok := p.catalogEntry(); ok {
		files = p.catalogFiles(pinned)
	}
	present, err := modelFilesPresent(ctx, dir, files)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, ErrAssets
	}
	return p, nil
}

func readManifest(ctx context.Context, path string) (*Plugin, error) {
	if !filepath.IsAbs(path) || filepath.Base(path) != "plugin.json" {
		return nil, fmt.Errorf("%w: expected absolute plugin.json path", ErrManifest)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := readSmallFile(path, maxManifest)
	if err != nil {
		return nil, err
	}
	var m Manifest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&m) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, fmt.Errorf("%w: malformed JSON", ErrManifest)
	}
	p := &Plugin{Path: path, Manifest: m}
	if m.Transport == "local_http" {
		model, known := RecommendedModel(m.ID)
		if known && model.hadLegacyDownload() {
			template, err := json.Marshal(model.ManifestTemplate())
			p.legacyDownload = err == nil && bytes.Equal(raw, template)
		}
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func readSmallFile(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%w: expected a small regular file", ErrManifest)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(raw)) > limit {
		return nil, ErrManifest
	}
	return raw, err
}

func (p *Plugin) validate() error {
	if !pluginID.MatchString(p.ID) || filepath.Base(filepath.Dir(p.Path)) != p.ID ||
		strings.TrimSpace(p.DisplayName) == "" || len(p.DisplayName) > 160 ||
		strings.IndexFunc(p.DisplayName, unicode.IsControl) >= 0 || p.SampleRate != SampleRate {
		return fmt.Errorf("%w: check ID, display name and sample rate", ErrManifest)
	}
	for _, file := range p.ModelFiles {
		if file.Path == "" || strings.ContainsRune(file.Path, 0) || file.Bytes < 0 {
			return fmt.Errorf("%w: invalid model_files entry", ErrManifest)
		}
		if file.SHA256 != "" {
			digest, err := hex.DecodeString(file.SHA256)
			if err != nil || len(digest) != sha256.Size {
				return fmt.Errorf("%w: invalid model SHA-256", ErrManifest)
			}
		}
	}
	if p.Transport == managedTransport {
		if _, ok := p.managedModel(); ok {
			return nil
		}
		return fmt.Errorf("%w: managed models require the exact catalog manifest", ErrManifest)
	}
	if p.Transport != "local_http" {
		return fmt.Errorf("%w: expected local_http (OpenAI-compatible transcription)", ErrManifest)
	}
	_, err := p.httpConfig()
	return err
}

func sameManifest(a, b Manifest) bool {
	return a.ID == b.ID && a.DisplayName == b.DisplayName && a.Transport == b.Transport &&
		a.Endpoint == b.Endpoint && a.Model == b.Model && a.SampleRate == b.SampleRate &&
		slices.Equal(a.ModelFiles, b.ModelFiles)
}

// IsManaged reports whether this manifest selects a bundled runtime,
// including an unmodified template from an earlier catalog download.
func (p *Plugin) IsManaged() bool {
	_, managed := p.managedModel()
	return managed
}

func (p *Plugin) managedModel() (Recommendation, bool) {
	model, ok := RecommendedModel(p.ID)
	if !ok || !DownloadSupported(p.ID) {
		return Recommendation{}, false
	}
	// Previous Downloads wrote the unmodified HTTP template. Interpret just
	// those templates in place, keeping any custom endpoint or assets intact.
	if p.legacyDownload || sameManifest(p.Manifest, model.ManagedManifest()) {
		return model, true
	}
	return Recommendation{}, false
}

func (p *Plugin) resolve(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(filepath.Dir(p.Path), path)
}

func (p *Plugin) httpConfig() (openaispeech.Config, error) {
	const suffix = "/audio/transcriptions"
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Scheme != "http" || !strings.HasSuffix(u.Path, suffix) || u.RawPath != "" {
		return openaispeech.Config{}, fmt.Errorf("%w: local_http requires an HTTP /audio/transcriptions endpoint", ErrManifest)
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || ip.Zone() != "" || !ip.Unmap().IsLoopback() {
		return openaispeech.Config{}, fmt.Errorf("%w: local_http requires a numeric loopback address", ErrManifest)
	}
	if !strings.HasSuffix(p.Endpoint, suffix) || u.RawQuery != "" || u.ForceQuery || strings.Contains(p.Endpoint, "#") {
		return openaispeech.Config{}, ErrManifest
	}
	model := p.Model
	if model == "" {
		model = p.ID
	}
	cfg, err := (openaispeech.Config{BaseURL: strings.TrimSuffix(p.Endpoint, suffix), Model: model}).Normalize()
	if err != nil {
		return openaispeech.Config{}, fmt.Errorf("%w: invalid HTTP endpoint or model", ErrManifest)
	}
	return cfg, nil
}

func (p *Plugin) catalogEntry() (Recommendation, bool) {
	entry, known := RecommendedModel(p.ID)
	if !known || !entry.RequirePinnedManifest {
		return entry, known
	}
	for _, expected := range entry.Files {
		if !slices.ContainsFunc(p.ModelFiles, func(file ModelFile) bool {
			return filepath.Base(file.Path) == expected.Path && strings.EqualFold(file.SHA256, expected.SHA256)
		}) {
			return Recommendation{}, false
		}
	}
	return entry, true
}

func (p *Plugin) checkAssets(ctx context.Context) error {
	files := slices.Clone(p.ModelFiles)
	if model, pinned := p.catalogEntry(); pinned {
		for _, want := range model.Files {
			index := slices.IndexFunc(files, func(file ModelFile) bool {
				return filepath.Base(file.Path) == want.Path
			})
			if index < 0 {
				files = append(files, want)
				continue
			}
			file := files[index]
			if file.Bytes != 0 && file.Bytes != want.Bytes ||
				file.SHA256 != "" && !strings.EqualFold(file.SHA256, want.SHA256) {
				return fmt.Errorf("%w: %q does not match the recommended release", ErrAssets, file.Path)
			}
			want.Path = file.Path
			files[index] = want
		}
	}
	var problems []string
	onlyMissing := true
	for _, asset := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkModelFile(ctx, p.resolve(asset.Path), asset); err != nil {
			onlyMissing = onlyMissing && errors.Is(err, os.ErrNotExist)
			problems = append(problems, fmt.Sprintf("%q (%s)", asset.Path, err))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(problems) > 0 {
		err := fmt.Errorf("%w: %s", ErrAssets, strings.Join(problems, ", "))
		if onlyMissing {
			return errors.Join(err, ErrAssetMissing)
		}
		return err
	}
	return nil
}

type verifiedModelFile struct {
	info   os.FileInfo
	sha256 string
}

var verifiedModelFiles = struct {
	sync.Mutex
	byPath map[string]verifiedModelFile
}{byPath: make(map[string]verifiedModelFile)}

var errModelFileChanged = errors.New("model file changed during verification")
var errModelFileMismatch = errors.New("model file does not match pinned contents")

func sameModelFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) &&
		modelFileChangeTime(a) == modelFileChangeTime(b)
}

func checkModelFile(ctx context.Context, path string, want ModelFile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || (want.Bytes > 0 && want.Bytes != info.Size()) {
		return fmt.Errorf("%w: invalid file size or type", errModelFileMismatch)
	}
	file, err := os.Open(canonical)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !sameModelFile(info, opened) {
		return errModelFileChanged
	}
	if want.SHA256 == "" {
		return ctx.Err()
	}

	expected := strings.ToLower(want.SHA256)
	verifiedModelFiles.Lock()
	cached, ok := verifiedModelFiles.byPath[canonical]
	hit := ok && cached.sha256 == expected && sameModelFile(cached.info, opened)
	if ok && !hit {
		delete(verifiedModelFiles.byPath, canonical)
	}
	verifiedModelFiles.Unlock()
	if !hit {
		if err := verifyModelDigest(ctx, file, expected); err != nil {
			return err
		}
	}

	// Recheck the open descriptor and the requested path before publishing.
	// ctime also catches in-place edits that restore size and mtime.
	finished, err := file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !sameModelFile(opened, finished) || !sameModelFile(opened, current) {
		return errModelFileChanged
	}
	if !hit && !modelFileChangeTime(opened).IsZero() {
		verifiedModelFiles.Lock()
		defer verifiedModelFiles.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(verifiedModelFiles.byPath) >= 128 {
			clear(verifiedModelFiles.byPath)
		}
		verifiedModelFiles.byPath[canonical] = verifiedModelFile{info: opened, sha256: expected}
		return nil // Verification succeeded when the fingerprint was published.
	}
	return ctx.Err()
}

func verifyModelDigest(ctx context.Context, file io.Reader, expected string) error {
	digest := sha256.New()
	buffer := make([]byte, 256<<10)
	for ctx.Err() == nil {
		n, err := file.Read(buffer)
		_, _ = digest.Write(buffer[:n])
		if err == io.EOF {
			if err := ctx.Err(); err != nil {
				return err
			}
			if hex.EncodeToString(digest.Sum(nil)) != expected {
				return fmt.Errorf("%w: SHA-256 mismatch", errModelFileMismatch)
			}
			return nil
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
