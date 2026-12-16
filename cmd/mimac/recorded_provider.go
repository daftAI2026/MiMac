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
	"time"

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
		out = append(out, recordedProvider{key: "localasr/" + model.ID, name: plugin.DisplayName, kind: "local", generation: fmt.Sprintf("%x", sha256.Sum256(data)), recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode, maxSamples: localRecordedMaxSamples},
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
					out = append(out, recordedProvider{key: appleSpeechToolID, name: appleFallbackRecognizerName + "（" + locale + "）", kind: "apple", generation: locale, recordedCapability: recordedCapability{protocol: localPCM, modes: manualMode | fallbackMode, maxSamples: interruptedTranscriptionMaxSamples},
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
