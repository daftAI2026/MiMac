package main

import (
	"bytes"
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

// The settings worker publishes both views from the same credential reads.
// Only names, capabilities and generation digests leave the worker.
type cloudProviderInventory struct {
	unavailable bool
	configured  []speechProvider
	labels      map[string]speechModelLabels
	recorded    []recordedProvider
}

func recordedCloudProviders() []recordedProvider {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return nil
	}
	return configuredCloudSpeechProviders(path, "").recorded
}

// Deduplicate endpoint and legacy Seed probes within a single operation.
// Admission always starts fresh. Menu metadata never retains this store.
type credentialReads struct {
	secretstore.Store
	values      map[string]credentialRead
	unavailable *bool
}

type credentialRead struct {
	value string
	err   error
}

func (s credentialReads) Get(account string) (string, error) {
	if result, ok := s.values[account]; ok {
		return result.value, result.err
	}
	value, err := s.Store.Get(account)
	if s.unavailable != nil && err != nil && !errors.Is(err, secretstore.ErrNotFound) {
		*s.unavailable = true
	}
	s.values[account] = credentialRead{value, err}
	return value, err
}

func cloudInventory(dir string, settings cloudSpeechSettings, batchStore, seedStore secretstore.Store) cloudProviderInventory {
	return cloudInventoryFor(dir, settings, batchStore, seedStore, "")
}

// A generation mismatch refreshes only the affected account. An empty
// key is the shared settings catalog's initial inventory.
func cloudInventoryFor(dir string, settings cloudSpeechSettings, batchStore, seedStore secretstore.Store, only string) cloudProviderInventory {
	var out cloudProviderInventory
	if seedStore != nil && (only == "" || only == seedProvider.key) {
		store := credentialReads{seedStore, make(map[string]credentialRead), &out.unavailable}
		cfg, err := settings.seedConfigWithStore(dir, func() (secretstore.Store, error) { return store, nil })
		if err == nil {
			creds, err := readVolcASRCredentials(store, cfg)
			if err == nil {
				credential, _ := volcASRCredentialValue(cfg.AuthMode, creds)
				out.add(cloudSpeechSelection{provider: seedProvider, seed: cfg}, credential)
			}
		}
	}
	if batchStore == nil {
		return out
	}
	store := credentialReads{batchStore, make(map[string]credentialRead), &out.unavailable}
	for _, provider := range speechProviders {
		if provider == seedProvider || only != "" && provider.key != only {
			continue
		}
		if provider == customProvider {
			if _, ok := settings.Batch[provider.key]; !ok {
				legacy, err := readOpenAISpeechConfig(filepath.Join(dir, openAISpeechSettingsFilename))
				if err != nil || batchSpeechProvider(legacy) != customProvider {
					continue
				}
			}
		}
		selection, err := settings.selection(dir, provider)
		if err != nil {
			continue
		}
		key, err := store.Get(openAISpeechAccount(selection.batch))
		if err == nil && key != "" && openaispeech.ValidAPIKey(key) {
			out.add(selection, key)
		}
	}
	return out
}

func (out *cloudProviderInventory) add(selection cloudSpeechSelection, credential string) {
	provider := selection.provider
	out.configured = append(out.configured, provider)
	if out.labels == nil {
		out.labels = make(map[string]speechModelLabels)
	}
	labels := selection.modelLabels()
	out.labels[provider.key] = labels
	capability := recordedCloudCapability(selection)
	config, err := recordedSelectionBytes(selection)
	if err != nil || capability.modes == 0 {
		return
	}
	out.recorded = append(out.recorded, recordedProvider{
		key: provider.key, name: labels.sourced, kind: recordedCloudKind,
		generation:         recordedCloudGeneration(provider.key, config, credential),
		recordedCapability: capability,
	})
}

func recordedSelectionBytes(selection cloudSpeechSelection) ([]byte, error) {
	if selection.provider == seedProvider {
		return json.Marshal(selection.seed)
	}
	selection.batch.APIKey = ""
	selection.batch.UseForDictationFallback = false
	return json.Marshal(selection.batch)
}

func resolveRecordedCloud(selected recordedProvider) (recordedProvider, error) {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return recordedProvider{}, err
	}
	var store secretstore.Store
	if selected.key == seedProvider.key {
		store, err = volcASRSecretStore()
	} else {
		store, err = openAISpeechSecretStore()
	}
	if err != nil {
		return recordedProvider{}, err
	}
	selected.recognize = recordedCloudRecognizer(path, selected, store)
	return selected, nil
}

func recordedCloudRecognizer(path string, selected recordedProvider, store secretstore.Store) dictationFallbackRecognizer {
	return func(ctx context.Context, rate int, samples []int16) (dictationFinal, error) {
		if rate != openaispeech.SampleRate {
			return dictationFinal{}, openaispeech.ErrInvalidConfig
		}
		if err := ctx.Err(); err != nil {
			return dictationFinal{}, err
		}
		// A keychain-only legacy Seed configuration selects its auth mode
		// by reading the same account the recognizer will request.
		fresh := store
		if selected.key == seedProvider.key {
			fresh = credentialReads{Store: store, values: make(map[string]credentialRead)}
		}
		selection, err := recordedCloudSelection(path, selected.key, fresh)
		if err != nil || recordedCloudCapability(selection) != selected.recordedCapability {
			return dictationFinal{}, errProviderChanged
		}
		checked := &recordedCloudSecretStore{base: fresh, path: path, selection: selection, generation: selected.generation}
		var final dictationFinal
		if selection.provider == seedProvider {
			final, err = transcribeRecordedSeed(ctx, rate, samples, selection, checked)
		} else {
			final, err = transcribeWithOpenAISpeech(ctx, checked, selection, samples)
		}
		if checked.changed {
			return dictationFinal{}, errProviderChanged
		}
		return final, err
	}
}

func recordedCloudSelection(path, key string, store secretstore.Store) (cloudSpeechSelection, error) {
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return cloudSpeechSelection{}, err
	}
	dir := filepath.Dir(path)
	if key == seedProvider.key {
		cfg, err := settings.seedConfigWithStore(dir, func() (secretstore.Store, error) { return store, nil })
		return cloudSpeechSelection{provider: seedProvider, seed: cfg}, err
	}
	provider, ok := speechProviderByKey(key)
	if !ok {
		return cloudSpeechSelection{}, openaispeech.ErrInvalidConfig
	}
	return settings.selection(dir, provider)
}

type recordedCloudSecretStore struct {
	base       secretstore.Store
	path       string
	selection  cloudSpeechSelection
	generation string
	changed    bool
}

// Bind the recognizer's one credential read to both the configuration it
// will use and the current destination. Missing custom keys must also fail
// closed, even though live custom endpoints allow anonymous requests.
func (s *recordedCloudSecretStore) Get(account string) (string, error) {
	if s == nil || s.base == nil {
		return "", errRecordedCloudDestinationChanged
	}
	s.changed = true
	want := openAISpeechAccount(s.selection.batch)
	if s.selection.provider == seedProvider {
		want = volcASRAccount(s.selection.seed)
	}
	if account != want {
		return "", errRecordedCloudDestinationChanged
	}
	credential, err := s.base.Get(account)
	if err != nil || credential == "" {
		return "", errRecordedCloudDestinationChanged
	}
	key := s.selection.provider.key
	config, err := recordedSelectionBytes(s.selection)
	if err != nil || recordedCloudGeneration(key, config, credential) != s.generation {
		return "", errRecordedCloudDestinationChanged
	}
	current, err := recordedCloudSelection(s.path, key, s.base)
	if err != nil {
		return "", errRecordedCloudDestinationChanged
	}
	latest, err := recordedSelectionBytes(current)
	if err != nil || !bytes.Equal(config, latest) {
		return "", errRecordedCloudDestinationChanged
	}
	s.changed = false
	return credential, nil
}

func (*recordedCloudSecretStore) Set(string, string) error { return errRecordedCloudDestinationChanged }
func (*recordedCloudSecretStore) Delete(string) error      { return errRecordedCloudDestinationChanged }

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
	return dictationFinal{text: text, recognizer: selection.modelLabels().sourced, pluginID: seedProvider.key}, nil
}

func recordedSeedTimeout(samples int) time.Duration {
	const networkMargin = 5 * time.Second
	return volcasr.OpenTimeout + time.Duration(samples)*time.Second/openaispeech.SampleRate + networkMargin + volcasr.FinalTimeout
}
