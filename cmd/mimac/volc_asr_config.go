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

	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/permissionguide"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/voicetools"
)

const volcASRSettingsFilename = "volc-asr.json"

var errVolcASRKeychain = errors.New("streaming ASR: credentials could not be accessed")

func currentVolcASRConfig() (volcasr.Config, error) {
	path, err := hostDataPath(volcASRSettingsFilename)
	if err != nil {
		return volcasr.Config{}, err
	}
	return readVolcASRConfig(path)
}

func readVolcASRConfig(path string) (volcasr.Config, error) {
	var cfg volcasr.Config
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
		return volcasr.Config{}, volcasr.ErrConfig
	}
	return cfg.Normalize()
}

func saveVolcASRConfig(path string, cfg volcasr.Config) error {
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

func volcASRSecretStore() (secretstore.Store, error) {
	id, ok := permissionguide.MainBundleIdentifier()
	if !ok {
		return nil, errVolcASRKeychain
	}
	return secretstore.New(id + "." + volcASRToolID)
}

func volcASRAccount(cfg volcasr.Config) string {
	digest := sha256.Sum256([]byte(cfg.Endpoint))
	return hex.EncodeToString(digest[:])
}

func readVolcASRCredentials(store secretstore.Store, cfg volcasr.Config) (volcasr.Credentials, error) {
	var creds volcasr.Credentials
	cfg, err := cfg.Normalize()
	if err != nil {
		return creds, err
	}
	raw, err := store.Get(volcASRAccount(cfg))
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		return creds, secretstore.ErrNotFound
	case err != nil:
		return creds, errVolcASRKeychain
	}
	creds.AppID, creds.AccessToken, _ = strings.Cut(raw, "\n")
	if !creds.Valid() {
		return volcasr.Credentials{}, errVolcASRKeychain
	}
	return creds, nil
}

func writeVolcASRCredentials(store secretstore.Store, cfg volcasr.Config, creds volcasr.Credentials) error {
	cfg, err := cfg.Normalize()
	if err != nil {
		return err
	}
	account := volcASRAccount(cfg)
	if creds == (volcasr.Credentials{}) {
		return store.Delete(account)
	}
	if !creds.Valid() {
		return volcasr.ErrCredentials
	}
	// Store the pair as one Keychain item so replacing it never leaves mixed credentials.
	return store.Set(account, creds.AppID+"\n"+creds.AccessToken)
}
