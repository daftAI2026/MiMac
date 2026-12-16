package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/applespeech"
	"mimac.local/mimac/internal/adapters/localasr"
)

const localRecordedMaxSamples = 120 * localasr.SampleRate

var errRecordingTooLong = errors.New("recording exceeds provider limit")
var errProviderChanged = errors.New("recorded provider changed")

type recordedProvider struct {
	key, name, kind, generation string
	recognize                   dictationFallbackRecognizer
	maxSamples                  int // mono samples after conversion to 16 kHz; zero means no additional limit
}

func recordedLocalProviders(ctx context.Context, root, resources string) []recordedProvider {
	// ErrChoose and a broken selected model do not invalidate other entries.
	catalog, _ := localasr.Inspect(ctx, root)
	var out []recordedProvider
	for _, model := range catalog.Models {
		if !model.Ready || model.NeedsManifest || ctx.Err() != nil {
			continue
		}
		plugin, err := localasr.InspectModel(ctx, root, model.ID)
		if err != nil {
			continue
		}
		data, err := json.Marshal(plugin.Manifest)
		if err != nil {
			continue
		}
		out = append(out, recordedProvider{key: "localasr/" + model.ID, name: plugin.DisplayName, kind: "local", generation: fmt.Sprintf("%x", sha256.Sum256(data)), maxSamples: localRecordedMaxSamples,
			recognize: func(ctx context.Context, _ int, samples []int16) (dictationFinal, error) {
				return hostOffline.recorded(ctx, resources, plugin, samples)
			}})
	}
	return out
}

func discoverRecordedProviders(ctx context.Context) []recordedProvider {
	resources, err := mygo.App.Path(mygo.PathResources)
	var out []recordedProvider
	if err == nil {
		root := os.Getenv("MIMAC_LOCAL_ASR_DIR")
		if root == "" {
			root, _ = hostDataPath("asr-plugins")
		}
		out = recordedLocalProviders(ctx, root, resources)
		library := filepath.Join(resources, "libMiMacSpeech.dylib")
		if locale, err := selectedAppleSpeechRouteLocale(); err == nil && ctx.Err() == nil {
			locales, _ := applespeech.SupportedLocales(library)
			for _, candidate := range locales {
				if candidate.Identifier == locale && candidate.Installed {
					out = append(out, recordedProvider{key: appleSpeechToolID, name: appleFallbackRecognizerName + "（" + locale + "）", kind: "apple", generation: locale, maxSamples: interruptedTranscriptionMaxSamples,
						recognize: func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
							text, err := transcribeInterruptedLocally(ctx, library, locale, rate, samples)
							return dictationFinal{text: text}, err
						}})
					break
				}
			}
		}
	}
	if ctx.Err() == nil {
		out = append(out, recordedCloudProviders()...)
	}
	return out
}

func matchRecordedProvider(list []recordedProvider, key, generation string) (recordedProvider, error) {
	for _, p := range list {
		if p.key == key && p.generation == generation {
			return p, nil
		}
	}
	return recordedProvider{}, errProviderChanged
}
