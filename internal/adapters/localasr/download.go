// [INPUT]: Pinned HTTPS model metadata, isolated plugin roots and cancellable network reads.
// [OUTPUT]: Verified atomically installed model assets and a managed manifest when none exists.
// [POS]: Secure local ASR model downloader and remover.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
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
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const downloadProgressInterval = 100 * time.Millisecond

type DownloadProgress struct {
	ModelID         string
	File            string
	DownloadedBytes int64
	TotalBytes      int64
	Percent         int
}

// DownloadSupported reports whether every catalog file has a pinned direct HTTPS URL.
func DownloadSupported(modelID string) bool {
	if !pluginID.MatchString(modelID) {
		return false
	}
	model, ok := RecommendedModel(modelID)
	return ok && validateDownloadModel(model) == nil
}

// Download fetches a recommended model using HTTPS and only follows HTTPS redirects.
func Download(ctx context.Context, root, modelID string, onProgress func(DownloadProgress)) error {
	return DownloadWithClient(ctx, root, modelID, nil, onProgress)
}

// DownloadWithClient downloads a recommended model. The client is copied to enforce
// HTTPS on every redirect hop.
func DownloadWithClient(ctx context.Context, root, modelID string, client *http.Client, onProgress func(DownloadProgress)) error {
	if !filepath.IsAbs(root) {
		return fmt.Errorf("local ASR download: plugin root must be absolute")
	}
	if !pluginID.MatchString(modelID) {
		return fmt.Errorf("local ASR download: invalid model ID %q", modelID)
	}
	model, ok := RecommendedModel(modelID)
	if !ok {
		return fmt.Errorf("local ASR download: model %q is not recommended", modelID)
	}
	if err := validateDownloadModel(model); err != nil {
		return fmt.Errorf("local ASR download: model %q is unavailable: %w", modelID, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if client == nil {
		client = http.DefaultClient
	}
	secureClient := *client
	secureClient.CheckRedirect = func(request *http.Request, previous []*http.Request) error {
		if len(previous) >= 10 {
			return errors.New("too many model download redirects")
		}
		if request.URL.Scheme != "https" || request.URL.Hostname() == "" || request.URL.User != nil {
			return errors.New("model download redirect must use HTTPS")
		}
		return nil
	}

	directory, err := prepareModelDirectory(root, modelID)
	if err != nil {
		return fmt.Errorf("local ASR download: prepare %q: %w", modelID, err)
	}
	var totalBytes int64
	for _, file := range model.Files {
		if file.Bytes > math.MaxInt64-totalBytes {
			return fmt.Errorf("local ASR download: model %q has an invalid total size", modelID)
		}
		totalBytes += file.Bytes
	}
	progress := newDownloadProgress(modelID, totalBytes, onProgress)
	if onProgress != nil {
		progress.report(model.Files[0].Path, 0, false, false)
	}

	var completedBytes int64
	for _, file := range model.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		targetPath := filepath.Join(directory, file.Path)
		if valid, err := existingDownloadFileIsValid(ctx, targetPath, file); err != nil {
			return fmt.Errorf("local ASR download %s/%s: check existing file: %w", modelID, file.Path, err)
		} else if valid {
			completedBytes += file.Bytes
			progress.report(file.Path, completedBytes, true, false)
			continue
		}

		downloaded, err := downloadModelFile(ctx, &secureClient, directory, modelID, file, completedBytes, progress, false)
		if err != nil {
			return err
		}
		completedBytes += downloaded
		progress.report(file.Path, completedBytes, true, false)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeManifestIfMissing(ctx, directory, model); err != nil {
		return fmt.Errorf("local ASR download: write %s/plugin.json: %w", modelID, err)
	}
	return nil
}

// Remove only hands an unmodified catalog layout to the platform's trash.
// Keep imported files, symlinks and custom service settings under user control.
func Remove(ctx context.Context, root, modelID string, trash func(string) error) error {
	model, known := RecommendedModel(modelID)
	if !filepath.IsAbs(root) || !known || !DownloadSupported(modelID) || trash == nil {
		return ErrManifest
	}
	directory := filepath.Join(root, modelID)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() {
		return ErrManifest
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	expected := map[string]bool{"plugin.json": true}
	for _, f := range model.Files {
		expected[f.Path] = true
	}
	if len(entries) != len(expected) {
		return ErrManifest
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !expected[entry.Name()] || !info.Mode().IsRegular() {
			return ErrManifest
		}
	}
	manifest, err := readSmallFile(filepath.Join(directory, "plugin.json"), 64<<10)
	if err != nil {
		return err
	}
	template, err := json.Marshal(model.ManagedManifest())
	legacy, legacyErr := json.Marshal(model.ManifestTemplate())
	legacyDownload := model.hadLegacyDownload() && legacyErr == nil && bytes.Equal(legacy, manifest)
	if err != nil || (!bytes.Equal(template, manifest) && !legacyDownload) {
		return ErrManifest
	}
	for _, file := range model.Files {
		if err := checkModelFile(ctx, filepath.Join(directory, file.Path), file); err != nil {
			return fmt.Errorf("%w: catalog asset %q was changed", ErrManifest, file.Path)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := trash(directory); err != nil {
		return err
	}
	selectedPath := filepath.Join(root, "selected")
	selected, err := readSmallFile(selectedPath, 256)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("local ASR remove: read selected model: %w", err)
	}
	if strings.TrimSpace(string(selected)) != modelID {
		return nil
	}
	if err := os.Remove(selectedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("local ASR remove: clear selected model: %w", err)
	}
	return nil
}

func validateDownloadModel(model Recommendation) error {
	if !pluginID.MatchString(model.ID) || len(model.Files) == 0 {
		return errors.New("invalid recommendation identity or file list")
	}
	for _, file := range model.Files {
		if !safeModelFileName(file.Path) || file.Bytes <= 0 || file.Bytes == math.MaxInt64 {
			return fmt.Errorf("invalid file metadata for %q", file.Path)
		}
		digest, err := hex.DecodeString(file.SHA256)
		if err != nil || len(digest) != sha256.Size {
			return fmt.Errorf("invalid SHA-256 for %q", file.Path)
		}
		parsed, err := url.Parse(file.DownloadURL)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
			parsed.Opaque != "" || parsed.RawQuery != "" || parsed.Fragment != "" || filepath.Base(parsed.Path) != file.Path {
			return fmt.Errorf("missing direct HTTPS URL for %q", file.Path)
		}
	}
	return nil
}

func safeModelFileName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name &&
		filepath.Clean(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

func prepareModelDirectory(root, modelID string) (string, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	directory := filepath.Join(root, modelID)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("model path is not a real directory")
	}
	return directory, nil
}

func existingDownloadFileIsValid(ctx context.Context, path string, file ModelFile) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("existing model path is not a regular file")
	}
	err = checkModelFile(ctx, path, file)
	// A concurrent verified install can change ctime while removing its
	// temporary hard link. Retry from a fresh open so the second pass still
	// verifies one stable file identity and the full pinned digest.
	if errors.Is(err, errModelFileChanged) && ctx.Err() == nil {
		err = checkModelFile(ctx, path, file)
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("existing file does not match the pinned asset: %w", err)
	}
	return true, nil
}

func downloadModelFile(ctx context.Context, client *http.Client, directory, modelID string, file ModelFile, completedBytes int64, progress *downloadProgressReporter, replaceCorrupt bool) (downloaded int64, resultErr error) {
	tempFile, err := os.CreateTemp(directory, ".download-"+file.Path+"-*.tmp")
	if err != nil {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("create temporary file: %w", err))
	}
	tempPath := tempFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tempFile.Close()
			_ = os.Remove(tempPath)
		}
	}()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, file.DownloadURL, nil)
	if err != nil {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("create request: %w", err))
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("request failed: %w", err))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("unexpected HTTP status %s", response.Status))
	}

	digest := sha256.New()
	limitedBody := io.LimitReader(response.Body, file.Bytes+1)
	buffer := make([]byte, 64<<10)
	zeroReads := 0
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, readErr := limitedBody.Read(buffer)
		if n > 0 {
			zeroReads = 0
			if int64(n) > file.Bytes-downloaded {
				return 0, downloadFileError(modelID, file.Path, fmt.Errorf("response exceeds expected size of %d bytes", file.Bytes))
			}
			written, writeErr := tempFile.Write(buffer[:n])
			if writeErr != nil {
				return 0, downloadFileError(modelID, file.Path, fmt.Errorf("write temporary file: %w", writeErr))
			}
			if written != n {
				return 0, downloadFileError(modelID, file.Path, io.ErrShortWrite)
			}
			_, _ = digest.Write(buffer[:n])
			downloaded += int64(n)
			progress.report(file.Path, completedBytes+downloaded, false, true)
		} else if readErr == nil {
			zeroReads++
			if zeroReads > 100 {
				return 0, downloadFileError(modelID, file.Path, io.ErrNoProgress)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, downloadFileError(modelID, file.Path, fmt.Errorf("read response: %w", readErr))
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if downloaded != file.Bytes {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("response size is %d bytes, expected %d", downloaded, file.Bytes))
	}
	if got := hex.EncodeToString(digest.Sum(nil)); !strings.EqualFold(got, file.SHA256) {
		return 0, downloadFileError(modelID, file.Path, errors.New("SHA-256 mismatch"))
	}
	if err := tempFile.Sync(); err != nil {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("sync temporary file: %w", err))
	}
	if err := tempFile.Close(); err != nil {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("close temporary file: %w", err))
	}
	targetPath := filepath.Join(directory, file.Path)
	if err := os.Link(tempPath, targetPath); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return 0, downloadFileError(modelID, file.Path, fmt.Errorf("install verified file: %w", err))
		}
		valid, checkErr := existingDownloadFileIsValid(ctx, targetPath, file)
		if replaceCorrupt && errors.Is(checkErr, errModelFileMismatch) {
			// MLX assets live in dedicated app-owned directories. Replace a
			// regular file whose size or pinned digest is wrong only after the
			// new bytes have passed validation; rename keeps readers from seeing
			// a partially installed model.
			if err := os.Rename(tempPath, targetPath); err != nil {
				return 0, downloadFileError(modelID, file.Path, fmt.Errorf("replace corrupt file: %w", err))
			}
			committed = true
			return downloaded, nil
		}
		if checkErr != nil {
			return 0, downloadFileError(modelID, file.Path, fmt.Errorf("preserve existing file: %w", checkErr))
		}
		if !valid {
			return 0, downloadFileError(modelID, file.Path, errors.New("preserve existing file: target appeared during download"))
		}
	}
	if err := os.Remove(tempPath); err != nil {
		return 0, downloadFileError(modelID, file.Path, fmt.Errorf("remove temporary link: %w", err))
	}
	committed = true
	return downloaded, nil
}

func downloadFileError(modelID, file string, err error) error {
	return fmt.Errorf("local ASR download %s/%s: %w", modelID, file, err)
}

func checkExistingManifest(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("existing plugin.json is not a regular file")
	}
	_, err = readManifest(ctx, path)
	return err
}

func writeManifestIfMissing(ctx context.Context, directory string, model Recommendation) error {
	path := filepath.Join(directory, "plugin.json")
	if err := checkExistingManifest(ctx, path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := json.Marshal(model.ManagedManifest())
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".download-plugin-*.tmp")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = file.Close()
			_ = os.Remove(tempPath)
		}
	}()
	written, err := file.Write(raw)
	if err != nil {
		return err
	}
	if written != len(raw) {
		return io.ErrShortWrite
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Link(tempPath, path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		return checkExistingManifest(ctx, path)
	}
	if err := os.Remove(tempPath); err != nil {
		return err
	}
	removeTemp = false
	return nil
}

type downloadProgressReporter struct {
	modelID      string
	totalBytes   int64
	callback     func(DownloadProgress)
	lastReported time.Time
	reportedData bool
}

func newDownloadProgress(modelID string, totalBytes int64, callback func(DownloadProgress)) *downloadProgressReporter {
	return &downloadProgressReporter{modelID: modelID, totalBytes: totalBytes, callback: callback}
}

func (r *downloadProgressReporter) report(file string, downloadedBytes int64, force, dataProgress bool) {
	if r.callback == nil {
		return
	}
	now := time.Now()
	if !force && !r.lastReported.IsZero() && now.Sub(r.lastReported) < downloadProgressInterval && !(dataProgress && !r.reportedData) {
		return
	}
	percent := 100
	if r.totalBytes > 0 {
		percent = int(downloadedBytes * 100 / r.totalBytes)
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	r.callback(DownloadProgress{
		ModelID: r.modelID, File: file, DownloadedBytes: downloadedBytes,
		TotalBytes: r.totalBytes, Percent: percent,
	})
	r.lastReported = now
	if dataProgress {
		r.reportedData = true
	}
}
