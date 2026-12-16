// [INPUT] Non-secret cloud settings and legacy provider configuration.
// [OUTPUT] The active selection, with new Seed settings defaulting to API Key.
// [POS] Cloud settings persistence and keychain compatibility. Update CLAUDE.md.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const cloudSpeechSettingsFilename = "cloud-speech.json"

type cloudSpeechSettings struct {
	Provider                    string                         `json:"provider"`
	Batch                       map[string]openaispeech.Config `json:"batch,omitempty"`
	Seed                        *volcasr.Config                `json:"seed,omitempty"`
	SeedUseForDictationFallback bool                           `json:"seed_use_for_dictation_fallback,omitempty"`
}

func readCloudSpeechSettings(path string) (cloudSpeechSettings, error) {
	var settings cloudSpeechSettings
	raw, err := voicetools.ReadRegularFile(context.Background(), path, 64<<10)
	if errors.Is(err, voicetools.ErrFileMissing) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&settings) != nil || decoder.Decode(&extra) != io.EOF || settings.provider().key == "" {
		return cloudSpeechSettings{}, openaispeech.ErrInvalidConfig
	}
	return settings, nil
}

func (s cloudSpeechSettings) provider() speechProvider {
	for _, provider := range speechProviders {
		if provider.key == s.Provider {
			return provider
		}
	}
	return speechProvider{}
}

func (s cloudSpeechSettings) save(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return saveSpeechSettingsFile(path, raw)
}

func (s cloudSpeechSettings) batchConfig(dir string, provider speechProvider) (openaispeech.Config, error) {
	if cfg, ok := s.Batch[provider.key]; ok {
		if provider.dashScope() {
			if cfg.Protocol != "" && cfg.Protocol != provider.protocol {
				return openaispeech.Config{}, openaispeech.ErrInvalidConfig
			}
			cfg.Protocol = provider.protocol
		}
		return cfg.Normalize()
	}
	legacy, err := readOpenAISpeechConfig(filepath.Join(dir, openAISpeechSettingsFilename))
	if err != nil {
		return openaispeech.Config{}, err
	}
	if provider == batchSpeechProvider(legacy) {
		return legacy, nil
	}
	return provider.batchConfig(legacy), nil
}

func (s cloudSpeechSettings) seedConfig(dir string) (volcasr.Config, error) {
	return s.seedConfigWithStore(dir, volcASRSecretStore)
}

func (s cloudSpeechSettings) seedConfigWithStore(dir string, openStore func() (secretstore.Store, error)) (volcasr.Config, error) {
	if s.Seed != nil {
		return s.Seed.Normalize()
	}
	cfg, err := readVolcASRConfig(filepath.Join(dir, volcASRSettingsFilename))
	if !errors.Is(err, voicetools.ErrFileMissing) {
		return cfg, err
	}
	// The former standalone plugin could save a credential pair for the
	// default endpoint without ever writing its non-secret settings file.
	legacy, err := (volcasr.Config{}).Normalize()
	if err != nil {
		return volcasr.Config{}, err
	}
	if store, err := openStore(); err == nil {
		if _, err := readVolcASRCredentials(store, legacy); err == nil {
			return legacy, nil
		}
	}
	return (volcasr.Config{AuthMode: volcasr.AuthAPIKey}).Normalize()
}

func loadCloudSpeechSettings(path string) (cloudSpeechSettings, error) {
	settings, err := readCloudSpeechSettings(path)
	if err != nil || settings.Provider != "" {
		return settings, err
	}
	cfg, err := readOpenAISpeechConfig(filepath.Join(filepath.Dir(path), openAISpeechSettingsFilename))
	if err == nil {
		settings.Provider = batchSpeechProvider(cfg).key
	}
	return settings, err
}

// Keep the old files and Keychain service/account readable in place. Commit the
// Seed selection before replacing the tool ID, so interrupted migrations retry
// safely and never resolve a former Seed selection to a batch endpoint.
func migrateCloudSpeechToolPreferences(toolsPath string, preferences toolPreferences) (toolPreferences, error) {
	if !slices.Contains(preferences.Enabled, volcASRToolID) {
		return preferences, nil
	}
	if preferences.Current == volcASRToolID || !slices.Contains(preferences.Enabled, openAISpeechToolID) {
		path := filepath.Join(filepath.Dir(toolsPath), cloudSpeechSettingsFilename)
		settings, err := readCloudSpeechSettings(path)
		if err != nil {
			return preferences, err
		}
		if settings.Provider == "" {
			settings.Provider = seedProvider.key
			if err := settings.save(path); err != nil {
				return preferences, err
			}
		}
	}
	next := preferences
	next.Enabled = slices.DeleteFunc(slices.Clone(preferences.Enabled), func(id string) bool { return id == volcASRToolID })
	if !slices.Contains(next.Enabled, openAISpeechToolID) {
		next.Enabled = append(next.Enabled, openAISpeechToolID)
	}
	if next.Current == volcASRToolID {
		next.Current = openAISpeechToolID
	}
	if err := saveToolPreferences(toolsPath, next); err != nil {
		return preferences, err
	}
	return next, nil
}

var errCloudSpeechCredentialWrite = errors.New("cloud speech: credential could not be updated")

// Leave the former credential in effect if the atomic settings write fails.
func saveCloudSpeechConfiguration(path string, settings cloudSpeechSettings, store secretstore.Store, account, value string) error {
	if store == nil {
		return settings.save(path)
	}
	prior, err := store.Get(account)
	missing := errors.Is(err, secretstore.ErrNotFound)
	if err != nil && !missing {
		return errCloudSpeechCredentialWrite
	}
	if err := store.Set(account, value); err != nil {
		return errCloudSpeechCredentialWrite
	}
	if err := settings.save(path); err != nil {
		if missing {
			return errors.Join(err, store.Delete(account))
		}
		return errors.Join(err, store.Set(account, prior))
	}
	return nil
}

type cloudSpeechSelection struct {
	provider speechProvider
	batch    openaispeech.Config
	seed     volcasr.Config
}

func (s cloudSpeechSettings) selection(dir string, provider speechProvider) (cloudSpeechSelection, error) {
	selection := cloudSpeechSelection{provider: provider}
	var err error
	if provider == seedProvider {
		selection.seed, err = s.seedConfig(dir)
	} else {
		selection.batch, err = s.batchConfig(dir, provider)
	}
	return selection, err
}

// fallbackSelection returns the cloud provider explicitly opted in for
// recorded-PCM recovery, independently of the provider used for live input.
func (s cloudSpeechSettings) fallbackSelection(dir string) (cloudSpeechSelection, bool) {
	if s.SeedUseForDictationFallback {
		selection, err := s.selection(dir, seedProvider)
		if err == nil {
			return selection, true
		}
	}
	choose := func(provider speechProvider) (cloudSpeechSelection, bool) {
		if provider == (speechProvider{}) || provider == seedProvider || !s.Batch[provider.key].UseForDictationFallback {
			return cloudSpeechSelection{}, false
		}
		selection, err := s.selection(dir, provider)
		if err != nil || !selection.batch.UseForDictationFallback {
			return cloudSpeechSelection{}, false
		}
		return selection, true
	}

	if selection, ok := choose(s.provider()); ok {
		return selection, true
	}
	for _, provider := range speechProviders {
		if selection, ok := choose(provider); ok {
			return selection, true
		}
	}
	return cloudSpeechSelection{}, false
}

func (s cloudSpeechSettings) fallbackSelectionForDictation(dir string, sampleRate int) (cloudSpeechSelection, bool) {
	if sampleRate != openaispeech.SampleRate {
		return cloudSpeechSelection{}, false
	}
	return s.fallbackSelection(dir)
}

// configuredFallbackProviders lists concrete cloud destinations only when
// both their settings and the matching credential are readable.
func (s cloudSpeechSettings) configuredFallbackProviders(dir string, batchStore, seedStore secretstore.Store) []speechProvider {
	providers := make([]speechProvider, 0, len(speechProviders))
	if seedStore != nil {
		selection, err := s.selection(dir, seedProvider)
		if err == nil {
			if _, err := readVolcASRCredentials(seedStore, selection.seed); err == nil {
				providers = append(providers, seedProvider)
			}
		}
	}
	if batchStore == nil {
		return providers
	}
	for _, provider := range speechProviders {
		if provider == seedProvider {
			continue
		}
		if provider == customProvider {
			if _, ok := s.Batch[provider.key]; !ok {
				legacy, err := readOpenAISpeechConfig(filepath.Join(dir, openAISpeechSettingsFilename))
				if err != nil || batchSpeechProvider(legacy) != customProvider {
					continue
				}
			}
		}
		selection, err := s.selection(dir, provider)
		if err != nil {
			continue
		}
		key, err := batchStore.Get(openAISpeechAccount(selection.batch))
		if err != nil || strings.TrimSpace(key) == "" || !openaispeech.ValidAPIKey(key) {
			continue
		}
		providers = append(providers, provider)
	}
	return providers
}

// setCloudSpeechFallbackProvider keeps the cloud-speech.json contract while
// enforcing a single recorded-PCM destination. Existing provider settings are
// left intact apart from their fallback flag.
func setCloudSpeechFallbackProvider(path string, key string) (cloudSpeechSettings, error) {
	settings, err := readCloudSpeechSettings(path)
	if err != nil {
		return cloudSpeechSettings{}, err
	}
	if settings.Provider == "" {
		settings, err = loadCloudSpeechSettings(path)
		if err != nil {
			return cloudSpeechSettings{}, err
		}
	}
	if settings.Batch == nil {
		settings.Batch = make(map[string]openaispeech.Config)
	}

	var selected speechProvider
	if key != "" {
		for _, provider := range speechProviders {
			if provider.key == key {
				selected = provider
				break
			}
		}
		if key != appleSpeechToolID && selected == (speechProvider{}) {
			return cloudSpeechSettings{}, openaispeech.ErrInvalidConfig
		}
		if selected == seedProvider {
			config, err := settings.seedConfig(filepath.Dir(path))
			if err != nil {
				return cloudSpeechSettings{}, err
			}
			settings.Seed = &config
		} else if selected != (speechProvider{}) {
			config, err := settings.batchConfig(filepath.Dir(path), selected)
			if err != nil {
				return cloudSpeechSettings{}, err
			}
			config, err = config.Normalize()
			if err != nil {
				return cloudSpeechSettings{}, err
			}
			settings.Batch[selected.key] = config
		}
	}

	settings.SeedUseForDictationFallback = selected == seedProvider
	for providerKey, config := range settings.Batch {
		config.UseForDictationFallback = false
		settings.Batch[providerKey] = config
	}
	if selected != (speechProvider{}) && selected != seedProvider {
		config := settings.Batch[selected.key]
		config.UseForDictationFallback = true
		settings.Batch[selected.key] = config
	}
	if err := settings.save(path); err != nil {
		return cloudSpeechSettings{}, err
	}
	return settings, nil
}

func currentCloudSpeechSelection() (cloudSpeechSelection, error) {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return cloudSpeechSelection{}, err
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return cloudSpeechSelection{}, err
	}
	return settings.selection(filepath.Dir(path), settings.provider())
}

func currentCloudSpeechFallbackSelection(sampleRate int) (cloudSpeechSelection, bool) {
	if sampleRate != openaispeech.SampleRate {
		return cloudSpeechSelection{}, false
	}
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return cloudSpeechSelection{}, false
	}
	settings, err := loadCloudSpeechSettings(path)
	if err != nil {
		return cloudSpeechSelection{}, false
	}
	return settings.fallbackSelectionForDictation(filepath.Dir(path), sampleRate)
}

func currentCloudSpeechProvider() speechProvider {
	path, err := hostDataPath(cloudSpeechSettingsFilename)
	if err != nil {
		return speechProvider{}
	}
	settings, _ := loadCloudSpeechSettings(path)
	return settings.provider()
}

func (s *shell) cloudSpeechTool() *voiceTool {
	for _, tool := range s.tools {
		if tool.id == openAISpeechToolID {
			return tool
		}
	}
	return nil
}

func (t *voiceTool) setCloudSpeechProvider(provider speechProvider) {
	t.liveText = voiceToolLiveTextUnsupported
	if provider == seedProvider {
		t.liveText = voiceToolLiveTextSupported
	}
}
