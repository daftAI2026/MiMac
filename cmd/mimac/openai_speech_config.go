package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/platform/permissionguide"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const openAISpeechSettingsFilename = "openai-speech.json"

var (
	errOpenAISpeechKeyMissing = errors.New("transcription: API key is required for the default endpoint")
	errOpenAISpeechKeychain   = errors.New("transcription: API key could not be accessed")
)

func currentOpenAISpeechConfig() (openaispeech.Config, error) {
	path, err := hostDataPath(openAISpeechSettingsFilename)
	if err != nil {
		return openaispeech.Config{}, err
	}
	return readOpenAISpeechConfig(path)
}

func readOpenAISpeechConfig(path string) (openaispeech.Config, error) {
	var cfg openaispeech.Config
	raw, err := voicetools.ReadRegularFile(context.Background(), path, 32<<10)
	if errors.Is(err, voicetools.ErrFileMissing) {
		return cfg.Normalize()
	}
	if err != nil {
		return cfg, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&cfg) != nil || decoder.Decode(&extra) != io.EOF {
		return openaispeech.Config{}, openaispeech.ErrInvalidConfig
	}
	return cfg.Normalize()
}

func saveOpenAISpeechConfig(path string, cfg openaispeech.Config) error {
	cfg.APIKey = ""
	cfg, err := cfg.Normalize()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return saveSpeechSettingsFile(path, raw)
}

func openAISpeechSecretStore() (secretstore.Store, error) {
	id, ok := permissionguide.MainBundleIdentifier()
	if !ok {
		return nil, errOpenAISpeechKeychain
	}
	return secretstore.New(id + ".voice-openai-compatible")
}

func openAISpeechAccount(cfg openaispeech.Config) string {
	digest := sha256.Sum256([]byte(cfg.BaseURL))
	return hex.EncodeToString(digest[:])
}

func withOpenAISpeechCredential(store secretstore.Store, cfg openaispeech.Config) (openaispeech.Config, error) {
	cfg.APIKey = ""
	cfg, err := cfg.Normalize()
	if err != nil {
		return openaispeech.Config{}, err
	}
	key, err := store.Get(openAISpeechAccount(cfg))
	switch {
	case err == nil && openaispeech.ValidAPIKey(key):
		cfg.APIKey = key
	case errors.Is(err, secretstore.ErrNotFound):
	default:
		return openaispeech.Config{}, errOpenAISpeechKeychain
	}
	if cfg.APIKey == "" && cfg.BaseURL == openaispeech.DefaultBaseURL {
		return openaispeech.Config{}, errOpenAISpeechKeyMissing
	}
	return cfg, nil
}

func writeOpenAISpeechCredential(store secretstore.Store, cfg openaispeech.Config, value string) error {
	cfg.APIKey = ""
	cfg, err := cfg.Normalize()
	if err != nil {
		return err
	}
	account := openAISpeechAccount(cfg)
	if value == "" {
		return store.Delete(account)
	}
	value = strings.TrimSpace(value)
	if value == "" || !openaispeech.ValidAPIKey(value) {
		return openaispeech.ErrInvalidConfig
	}
	return store.Set(account, value)
}
