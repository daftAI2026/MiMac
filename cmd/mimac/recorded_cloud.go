package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"path/filepath"
	"strings"
	"time"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/secretstore"
)

var errRecordedCloudDestinationChanged = errors.New("recorded cloud destination changed; review it again")

const (
	recordedCloudKind        = "cloud"
	manualRecordedTimeout    = 5 * time.Minute
	automaticRecordedTimeout = 30 * time.Second
)

// File limits use decimal bytes. The local PCM budget is independent of
// the provider's maximum encoded file size and duration.
func recordedCloudCapability(sel cloudSpeechSelection) recordedCapability {
	c := recordedCapability{modes: manualMode | fallbackMode}
	p := sel.provider
	if p == seedProvider {
		c.protocol, c.maxSamples, c.maxDuration = streamPCM, interruptedTranscriptionMaxSamples, manualRecordedTimeout
		return c
	}
	cfg := sel.batch
	if p == customProvider {
		p = batchSpeechProvider(cfg)
	}
	if cfg.Protocol != p.protocol {
		return recordedCapability{}
	}
	c.maxSamples = localRecordedMaxSamples
	if cfg.MaxAudioBytes > 0 {
		c.maxSamples = min(c.maxSamples, cfg.MaxAudioBytes/2)
	}
	switch p {
	case openAIProvider:
		c.protocol, c.maxBytes = multipartWAV, 25_000_000
	case groqProvider:
		c.protocol, c.maxBytes, c.minDuration = multipartWAV, 25_000_000, 10*time.Millisecond
	case siliconProvider:
		c.protocol, c.maxBytes, c.maxDuration = multipartWAV, 50_000_000, time.Hour
	case elevenLabsProvider:
		c.protocol, c.maxBytes, c.minDuration = multipartWAV, 5_000_000_000, 100*time.Millisecond
	case deepgramProvider:
		c.protocol, c.maxBytes = binaryWAV, 2_000_000_000
	case qwenProvider, funASRProvider:
		model := "qwen3-asr-flash"
		c.protocol, c.maxBytes, c.maxDuration = base64WAV, 10_000_000, 5*time.Minute
		if p == funASRProvider {
			model, c.maxBytes = "fun-asr-flash", 2_000_000_000
		}
		if cfg.Model != "" && cfg.Model != model && !strings.HasPrefix(cfg.Model, model+"-") {
			return recordedCapability{}
		}
	case customProvider:
		c.protocol = multipartWAV
	default:
		return recordedCapability{}
	}
	return c
}

// recordedCloudProviders returns provider snapshots for the active profile.
// Its closures retain only provider configuration and secret-store handles;
// credentials are re-read immediately before recognition.
func recordedCloudProviders() []recordedProvider {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return nil
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return nil
	}
	batchStore, _ := openAISpeechSecretStore()
	seedStore, _ := volcASRSecretStore()
	return recordedCloudProvidersWithStores(filepath.Dir(path), settings, batchStore, seedStore)
}

func recordedCloudProvidersWithStores(dir string, settings cloudSpeechSettings, batchStore, seedStore secretstore.Store) []recordedProvider {
	configured := settings.configuredFallbackProviders(dir, batchStore, seedStore)
	providers := make([]recordedProvider, 0, len(configured))
	for _, provider := range configured {
		selection, err := settings.selection(dir, provider)
		if err != nil {
			continue
		}
		capability := recordedCloudCapability(selection)
		if capability.modes == 0 {
			continue
		}
		if provider == seedProvider {
			if seedStore == nil {
				continue
			}
			configBytes, err := json.Marshal(selection.seed)
			if err != nil {
				continue
			}
			credential, err := seedStore.Get(volcASRAccount(selection.seed))
			if err != nil {
				continue
			}
			if _, err := readVolcASRCredentials(seedStore, selection.seed); err != nil {
				continue
			}
			generation := recordedCloudGeneration(seedProvider.key, configBytes, credential)
			checkedStore := &recordedCloudSecretStore{
				base: seedStore, dir: dir, providerKey: seedProvider.key,
				account: volcASRAccount(selection.seed), generation: generation,
			}
			providers = append(providers, recordedProvider{
				key: seedProvider.key, name: seedProvider.name, kind: recordedCloudKind,
				generation:         generation,
				recordedCapability: capability,
				recognize: func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
					return transcribeRecordedSeed(ctx, rate, samples, selection, checkedStore)
				},
			})
			continue
		}
		if batchStore == nil {
			continue
		}
		config := selection.batch
		config.APIKey = ""
		config.UseForDictationFallback = false
		configBytes, err := json.Marshal(config)
		if err != nil {
			continue
		}
		credential, err := batchStore.Get(openAISpeechAccount(selection.batch))
		if err != nil || strings.TrimSpace(credential) == "" || !openaispeech.ValidAPIKey(credential) {
			continue
		}

		generation := recordedCloudGeneration(provider.key, configBytes, credential)
		checkedStore := &recordedCloudSecretStore{
			base: batchStore, dir: dir, providerKey: provider.key,
			account: openAISpeechAccount(selection.batch), generation: generation,
		}
		providers = append(providers, recordedProvider{
			key: provider.key, name: provider.name, kind: recordedCloudKind,
			generation:         generation,
			recordedCapability: capability,
			recognize: func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
				if rate != openaispeech.SampleRate {
					return dictationFinal{}, openaispeech.ErrInvalidConfig
				}
				return transcribeWithOpenAISpeech(ctx, checkedStore, selection, samples)
			},
		})
	}
	return providers
}

type recordedCloudSecretStore struct {
	base        secretstore.Store
	dir         string
	providerKey string
	account     string
	generation  string
}

func (s *recordedCloudSecretStore) Get(account string) (string, error) {
	if s == nil || s.base == nil || account != s.account {
		return "", secretstore.ErrNotFound
	}
	credential, err := s.base.Get(account)
	if err != nil {
		return "", err
	}
	config, err := recordedCloudConfigBytes(s.dir, s.providerKey)
	if err != nil || recordedCloudGeneration(s.providerKey, config, credential) != s.generation {
		return "", errRecordedCloudDestinationChanged
	}
	return credential, nil
}

func (*recordedCloudSecretStore) Set(string, string) error { return errRecordedCloudDestinationChanged }
func (*recordedCloudSecretStore) Delete(string) error      { return errRecordedCloudDestinationChanged }

func recordedCloudConfigBytes(dir, key string) ([]byte, error) {
	settings, err := loadCloudSpeechSettings(filepath.Join(dir, cloudSpeechSettingsFilename))
	if err != nil {
		return nil, err
	}
	var provider speechProvider
	for _, candidate := range speechProviders {
		if candidate.key == key {
			provider = candidate
			break
		}
	}
	if provider == (speechProvider{}) {
		return nil, openaispeech.ErrInvalidConfig
	}
	selection, err := settings.selection(dir, provider)
	if err != nil {
		return nil, err
	}
	if provider == seedProvider {
		return json.Marshal(selection.seed)
	}
	selection.batch.APIKey = ""
	selection.batch.UseForDictationFallback = false
	return json.Marshal(selection.batch)
}

func recordedCloudGeneration(key string, config []byte, credential string) string {
	digest := sha256.New()
	writeGenerationPart(digest, []byte("recorded-cloud-v1"))
	writeGenerationPart(digest, []byte(key))
	writeGenerationPart(digest, config)
	writeGenerationPart(digest, []byte(credential))
	return hex.EncodeToString(digest.Sum(nil))
}

func writeGenerationPart(digest hash.Hash, data []byte) {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(data)))
	_, _ = digest.Write(size[:])
	_, _ = digest.Write(data)
}

func transcribeRecordedSeed(ctx context.Context, sampleRate int, samples []int16, selection cloudSpeechSelection, store secretstore.Store) (dictationFinal, error) {
	if ctx == nil {
		return dictationFinal{}, errors.New("recorded Seed recognition requires a context")
	}
	if selection.provider != seedProvider {
		return dictationFinal{}, volcasr.ErrConfig
	}
	if sampleRate != openaispeech.SampleRate {
		return dictationFinal{}, volcasr.ErrConfig
	}
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	if err := recordedCloudCapability(selection).checkPCM(manualMode, samples); err != nil {
		return dictationFinal{}, err
	}
	if store == nil {
		return dictationFinal{}, errVolcASRKeychain
	}
	sessionCtx, cancel := context.WithTimeout(ctx, recordedSeedTimeout(len(samples)))
	defer cancel()
	creds, err := readVolcASRCredentials(store, selection.seed)
	if errors.Is(err, secretstore.ErrNotFound) {
		return dictationFinal{}, volcasr.ErrCredentials
	}
	if err != nil {
		return dictationFinal{}, err
	}
	text, err := volcasr.TranscribeRecorded(sessionCtx, selection.seed, creds, samples)
	if sessionCtx.Err() != nil {
		return dictationFinal{}, sessionCtx.Err()
	}
	if err != nil {
		return dictationFinal{}, err
	}
	if strings.TrimSpace(text) == "" {
		return dictationFinal{}, errInterruptedTranscriptionNoText
	}
	return dictationFinal{text: text, recognizer: seedProvider.name, pluginID: seedProvider.key}, nil
}

func recordedSeedTimeout(samples int) time.Duration {
	const networkMargin = 5 * time.Second
	return volcasr.OpenTimeout + time.Duration(samples)*time.Second/openaispeech.SampleRate + networkMargin + volcasr.FinalTimeout
}
