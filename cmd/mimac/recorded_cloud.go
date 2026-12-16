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

	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/secretstore"
)

var errRecordedCloudDestinationChanged = errors.New("recorded cloud destination changed; review it again")

const (
	recordedCloudKind                = "cloud"
	recordedSeedWriteBlockSamples    = 3200
	recordedSeedBackpressureInterval = time.Millisecond
	recordedSeedRecognitionTimeout   = volcasr.OpenTimeout + volcasr.FinalTimeout
)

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
				generation: generation,
				maxSamples: interruptedTranscriptionMaxSamples,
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
		maxSamples := selection.batch.MaxAudioBytes / 2
		generation := recordedCloudGeneration(provider.key, configBytes, credential)
		checkedStore := &recordedCloudSecretStore{
			base: batchStore, dir: dir, providerKey: provider.key,
			account: openAISpeechAccount(selection.batch), generation: generation,
		}
		providers = append(providers, recordedProvider{
			key: provider.key, name: provider.name, kind: recordedCloudKind,
			generation: generation,
			maxSamples: maxSamples,
			recognize: func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
				if rate != openaispeech.SampleRate {
					return dictationFinal{}, openaispeech.ErrInvalidConfig
				}
				if len(samples) > maxSamples {
					return dictationFinal{}, openaispeech.ErrAudioTooLong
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
	if len(samples) == 0 {
		return dictationFinal{}, errInterruptedTranscriptionEmpty
	}
	if len(samples) > interruptedTranscriptionMaxSamples {
		return dictationFinal{}, errInterruptedTranscriptionTooLarge
	}
	if store == nil {
		return dictationFinal{}, errVolcASRKeychain
	}
	sessionCtx, cancel := context.WithTimeout(ctx, recordedSeedRecognitionTimeout)
	defer cancel()
	sink, err := selection.open(sessionCtx, store)
	if err != nil {
		return dictationFinal{}, err
	}
	if sink == nil {
		return dictationFinal{}, volcasr.ErrConnect
	}
	return transcribeRecordedSeedInto(sessionCtx, sampleRate, samples, seedProvider, sink)
}

func transcribeRecordedSeedInto(ctx context.Context, sampleRate int, samples []int16, provider speechProvider, sink interruptedSpeechSession) (final dictationFinal, resultErr error) {
	if sink == nil {
		return dictationFinal{}, volcasr.ErrConnect
	}
	defer func() { resultErr = errors.Join(resultErr, sink.Close()) }()
	if ctx == nil {
		return dictationFinal{}, errors.New("recorded Seed recognition requires a context")
	}
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	if sampleRate != openaispeech.SampleRate {
		return dictationFinal{}, volcasr.ErrConfig
	}
	if len(samples) == 0 {
		return dictationFinal{}, errInterruptedTranscriptionEmpty
	}
	if len(samples) > interruptedTranscriptionMaxSamples {
		return dictationFinal{}, errInterruptedTranscriptionTooLarge
	}
	for start := 0; start < len(samples); {
		end := min(start+recordedSeedWriteBlockSamples, len(samples))
		block := samples[start:end]
		for {
			if err := ctx.Err(); err != nil {
				return dictationFinal{}, err
			}
			err := sink.TryWrite(block)
			if errors.Is(err, audiooutput.ErrBackpressure) {
				timer := time.NewTimer(recordedSeedBackpressureInterval)
				select {
				case <-ctx.Done():
					timer.Stop()
					return dictationFinal{}, ctx.Err()
				case <-timer.C:
				}
				continue
			}
			if err != nil {
				return dictationFinal{}, err
			}
			start = end
			break
		}
	}
	drainCtx, stopDrain := context.WithTimeout(ctx, volcasr.FinalTimeout)
	err := sink.Drain(drainCtx)
	if ctxErr := drainCtx.Err(); ctxErr != nil {
		err = errors.Join(err, ctxErr)
	}
	stopDrain()
	if err != nil {
		return dictationFinal{}, err
	}
	text, err := sink.FinalText()
	if err != nil {
		return dictationFinal{}, err
	}
	if err := ctx.Err(); err != nil {
		return dictationFinal{}, err
	}
	if strings.TrimSpace(text) == "" {
		return dictationFinal{}, errInterruptedTranscriptionNoText
	}
	return dictationFinal{text: text, recognizer: provider.name, pluginID: provider.key}, nil
}
