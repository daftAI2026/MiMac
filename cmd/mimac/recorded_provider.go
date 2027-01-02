package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

const localRecordedMaxSamples = 120 * localasr.SampleRate

var errRecordingTooLong = errors.New("recording exceeds provider limit")
var errProviderChanged = errors.New("recorded provider changed")

type recordedProvider struct {
	key, name, kind, generation string
	recognize                   dictationFallbackRecognizer
	recordedCapability
}

type recordedMode uint8

const (
	manualMode recordedMode = 1 << iota
	fallbackMode
)

type recordedProtocol uint8

const (
	localPCM recordedProtocol = iota + 1
	multipartWAV
	binaryWAV
	base64WAV
	streamPCM
)

type recordedCapability struct {
	protocol                 recordedProtocol
	modes                    recordedMode
	maxSamples               int   // local limit in 16 kHz mono samples
	maxBytes                 int64 // wire audio, including WAV header and data URI where applicable
	minDuration, maxDuration time.Duration
}

var (
	errRecordingTooShort    = errors.New("recording below provider minimum")
	errRecordingTooLarge    = errors.New("encoded recording exceeds provider byte limit")
	errRecordingUnsupported = errors.New("recording mode unsupported")
)

func (c recordedCapability) checkSamples(mode recordedMode, n int) error {
	if c.modes&mode == 0 || c.protocol == 0 {
		return errRecordingUnsupported
	}
	if n <= 0 {
		return errInterruptedTranscriptionEmpty
	}
	if c.maxSamples > 0 && n > c.maxSamples {
		return errRecordingTooLong
	}
	duration := time.Duration(n) * time.Second / 16000
	if duration < c.minDuration {
		return errRecordingTooShort
	}
	if c.maxDuration > 0 && duration > c.maxDuration || c.protocol == streamPCM && mode == fallbackMode && duration > automaticRecordedTimeout {
		return errRecordingTooLong
	}
	if c.maxBytes > 0 {
		size := pcmWAVHeaderSize + 2*n
		if c.protocol == base64WAV {
			size = len("data:audio/wav;base64,") + base64.StdEncoding.EncodedLen(size)
		}
		if int64(size) > c.maxBytes {
			return errRecordingTooLarge
		}
	}
	return nil
}

func (c recordedCapability) checkPCM(mode recordedMode, samples []int16) error {
	if err := c.checkSamples(mode, len(samples)); err != nil {
		return err
	}
	if !slices.ContainsFunc(samples, func(v int16) bool { return v != 0 }) {
		return errInterruptedTranscriptionSilent
	}
	return nil
}

func recordedLocalChoice(plugin *localasr.Plugin) recordedProvider {
	data, _ := json.Marshal(plugin.Manifest)
	name := plugin.DisplayName
	maxSamples := localRecordedMaxSamples
	// An imported HTTP plugin can share a catalog ID with a managed model.
	if plugin.IsManaged() {
		// Legacy HTTP templates and re-formatted imports can have identical fields.
		data = append(data, 1)
		name = localSpeechModelLabel(plugin.ID, name)
		// The managed sink owns its own segmentation. Imported HTTP plugins
		// remain limited to one 120-second batch request.
		maxSamples = 0
	}
	return recordedProvider{
		key: "localasr/" + plugin.ID, name: name, kind: "local",
		generation:         fmt.Sprintf("%x", sha256.Sum256(data)),
		recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode, maxSamples: maxSamples},
	}
}

func recordedLocalProviders(ctx context.Context, root string, models []voicetools.ModelChoice) []recordedProvider {
	return recordedLocalInventory(ctx, root, "", models)
}

func recordedPlugin(ctx context.Context, root, resources, id string) (*localasr.Plugin, error) {
	// Retain the inexpensive manifest path for traditional and imported models.
	// A managed MLX-only installation has no GGUF plugin.json.
	p, err := localasr.ReadModelManifest(ctx, root, id)
	if err == nil || resources == "" {
		return p, err
	}
	rec, known := localasr.RecommendedModel(id)
	if !known || rec.Family != localasr.FamilyQwen {
		return nil, err
	}
	return localasr.InspectModelWithResources(ctx, root, resources, id)
}

func recordedLocalInventory(ctx context.Context, root, resources string, models []voicetools.ModelChoice) []recordedProvider {
	if root == "" {
		return nil
	}
	// An inactive tool may have no catalog yet. Only inspect installed
	// directories and the supported MLX catalog. Never activate a tool.
	if models == nil {
		entries, _ := os.ReadDir(root)
		for _, entry := range entries {
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				models = append(models, voicetools.ModelChoice{ID: entry.Name(), Ready: true})
			}
		}
		if resources != "" {
			for _, rec := range localasr.RecommendedModels() {
				if rec.Family == localasr.FamilyQwen && !slices.ContainsFunc(models, func(m voicetools.ModelChoice) bool { return m.ID == rec.ID }) {
					models = append(models, voicetools.ModelChoice{ID: rec.ID, Ready: true})
				}
			}
		}
	}
	var out []recordedProvider
	for _, model := range models {
		if ctx.Err() != nil {
			break
		}
		if !model.Ready || model.NeedsManifest {
			continue
		}
		if plugin, err := recordedPlugin(ctx, root, resources, model.ID); err == nil {
			out = append(out, recordedLocalChoice(plugin))
		}
	}
	return out
}

func recordedAppleChoice(locale string, locales []applespeech.Locale) (recordedProvider, bool) {
	for _, candidate := range locales {
		if candidate.Identifier == locale && candidate.Installed {
			return recordedProvider{
				key: appleSpeechToolID, name: appleFallbackRecognizerName + "（" + locale + "）", kind: "apple", generation: locale,
				recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode | fallbackMode, maxSamples: interruptedTranscriptionMaxSamples},
			}, true
		}
	}
	return recordedProvider{}, false
}

// Called after acquiring the PCM gate, for exactly the destination shown.
func resolveRecordedProvider(ctx context.Context, selected recordedProvider) (recordedProvider, error) {
	if err := ctx.Err(); err != nil {
		return recordedProvider{}, err
	}
	if selected.kind == recordedCloudKind {
		return resolveRecordedCloud(selected)
	}
	resources, err := mygo.App.Path(mygo.PathResources)
	if err != nil {
		return recordedProvider{}, err
	}
	switch selected.kind {
	case "local":
		id := strings.TrimPrefix(selected.key, "localasr/")
		root, err := localASRSettingsRoot(nil)
		if err != nil {
			return recordedProvider{}, err
		}
		plugin, err := recordedPlugin(ctx, root, resources, id)
		if err != nil {
			return recordedProvider{}, errProviderChanged
		}
		p := recordedLocalChoice(plugin)
		draft := managedQwen(plugin) && draftPreference(ctx, root, id)
		p.recognize = func(ctx context.Context, _ int, samples []int16) (dictationFinal, error) {
			// OpenVerified re-reads this manifest and checks asset hashes.
			return hostOffline.recorded(ctx, resources, plugin, samples, draft)
		}
		return p, nil
	case "apple":
		locale, err := selectedAppleSpeechRouteLocale()
		if err != nil || locale != selected.generation {
			return recordedProvider{}, errProviderChanged
		}
		library := filepath.Join(resources, "libMiMacSpeech.dylib")
		// The existing opener checks SupportedLocales and Installed just
		// before opening this exact locale with installation disabled.
		selected.recognize = func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
			text, err := transcribeInterruptedLocally(ctx, library, locale, rate, samples)
			if errors.Is(err, applespeech.ErrAssetsUnavailable) || errors.Is(err, applespeech.ErrInvalidLocale) {
				appleSpeechLocaleCache.Delete(library)
				return dictationFinal{}, errProviderChanged
			}
			return dictationFinal{text: text}, err
		}
		return selected, nil
	}
	return recordedProvider{}, errProviderChanged
}

func replaceRecordedChoice(list []recordedProvider, key string, replacement []recordedProvider) []recordedProvider {
	for i, p := range list {
		if p.key == key {
			return slices.Replace(list, i, i+1, replacement...)
		}
	}
	return list
}

func matchRecordedProvider(list []recordedProvider, key, generation string) (recordedProvider, error) {
	for _, p := range list {
		if p.key == key && p.generation == generation {
			return p, nil
		}
	}
	return recordedProvider{}, errProviderChanged
}
