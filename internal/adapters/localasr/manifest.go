// Package localasr runs user-installed offline speech plugins one press at a time.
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
	"strings"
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
	ErrManifest = errors.New("local ASR: invalid plugin manifest")
	ErrNoPlugin = errors.New("local ASR: no plugin.json found")
	ErrChoose   = errors.New("local ASR: set selected to a plugin ID")
	ErrAssets   = errors.New("local ASR: model files unavailable or invalid")

	pluginID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

type Manifest struct {
	ID          string      `json:"id"`
	DisplayName string      `json:"display_name"`
	Transport   string      `json:"transport"`
	Command     string      `json:"command,omitempty"`
	Args        []string    `json:"args,omitempty"`
	Endpoint    string      `json:"endpoint,omitempty"`
	Model       string      `json:"model,omitempty"`
	SampleRate  int         `json:"sample_rate"`
	Streaming   bool        `json:"streaming"`
	ModelFiles  []ModelFile `json:"model_files"`
}

type ModelFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type Plugin struct {
	Path string
	Manifest
}

// Discover reads only the selected manifest, or requires exactly one installed
// manifest when no selection file exists. Nothing starts during discovery.
func Discover(ctx context.Context, root string) (*Plugin, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("%w: plugin root must be absolute", ErrManifest)
	}
	selection, err := readSmallFile(filepath.Join(root, "selected"), 256)
	if err == nil {
		id := strings.TrimSpace(string(selection))
		if !pluginID.MatchString(id) {
			return nil, ErrChoose
		}
		plugin, err := load(ctx, filepath.Join(root, id, "plugin.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s/plugin.json", ErrNoPlugin, id)
		}
		return plugin, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoPlugin
	}
	if err != nil {
		return nil, err
	}
	var path string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if (!entry.IsDir() && entry.Type()&os.ModeSymlink == 0) || !pluginID.MatchString(entry.Name()) {
			continue
		}
		candidate := filepath.Join(root, entry.Name(), "plugin.json")
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if path != "" {
			return nil, ErrChoose
		}
		path = candidate
	}
	if path == "" {
		return nil, ErrNoPlugin
	}
	return load(ctx, path)
}

func load(ctx context.Context, path string) (*Plugin, error) {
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
	if err := p.validate(); err != nil {
		return nil, err
	}
	if err := p.checkAssets(ctx); err != nil {
		return nil, err
	}
	if p.Transport == "stdio_jsonl" {
		info, err := os.Stat(p.command())
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return nil, fmt.Errorf("%w: worker unavailable or non-executable: %s", ErrAssets, m.Command)
		}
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
	switch p.Transport {
	case "stdio_jsonl":
		if p.Command == "" || strings.ContainsRune(p.Command, 0) || p.Endpoint != "" || p.Model != "" {
			return fmt.Errorf("%w: stdio_jsonl requires a command path", ErrManifest)
		}
	case "local_http":
		if p.Streaming || p.Command != "" || len(p.Args) > 0 {
			return fmt.Errorf("%w: local_http delivers one final transcript", ErrManifest)
		}
		_, err := p.httpConfig()
		return err
	default:
		return fmt.Errorf("%w: unsupported transport", ErrManifest)
	}
	return nil
}

func (p *Plugin) command() string {
	return p.resolve(p.Command)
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

func (p *Plugin) checkAssets(ctx context.Context) error {
	var problems []string
	for _, asset := range p.ModelFiles {
		if err := ctx.Err(); err != nil {
			return err
		}
		if problem := checkModelFile(ctx, p.resolve(asset.Path), asset); problem != "" {
			problems = append(problems, fmt.Sprintf("%q (%s)", asset.Path, problem))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrAssets, strings.Join(problems, ", "))
	}
	return nil
}

func checkModelFile(ctx context.Context, path string, want ModelFile) string {
	info, err := os.Stat(path)
	if err != nil {
		return "missing or unreadable"
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || (want.Bytes > 0 && want.Bytes != info.Size()) {
		return "invalid file size or type"
	}
	file, err := os.Open(path)
	if err != nil {
		return "unreadable"
	}
	defer file.Close()
	if want.SHA256 == "" {
		return ""
	}
	digest := sha256.New()
	buffer := make([]byte, 256<<10)
	for ctx.Err() == nil {
		n, err := file.Read(buffer)
		_, _ = digest.Write(buffer[:n])
		if err == io.EOF {
			if !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), want.SHA256) {
				return "SHA-256 mismatch"
			}
			return ""
		}
		if err != nil {
			return "unreadable"
		}
	}
	return "cancelled"
}
