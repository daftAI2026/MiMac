// [INPUT] Existing Seed configuration and endpoint-scoped Keychain entries.
// [OUTPUT] Decoded settings and validated credentials for the selected authentication mode.
// [POS] Seed configuration persistence and credential compatibility. Update CLAUDE.md.
package main

import (
	"bytes"
	"context"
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

func readVolcASRConfig(path string) (volcasr.Config, error) {
	var cfg volcasr.Config
	raw, err := voicetools.ReadRegularFile(context.Background(), path, 32<<10)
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
	if cfg.AuthMode == volcasr.AuthAPIKey {
		return speechEndpointAccount(cfg.Endpoint, "volc-api-key")
	}
	return speechEndpointAccount(cfg.Endpoint, "")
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
	if cfg.AuthMode == volcasr.AuthAPIKey {
		creds.APIKey = raw
	} else {
		creds.AppID, creds.AccessToken, _ = strings.Cut(raw, "\n")
	}
	if !creds.Valid(cfg.AuthMode) {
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
	value, err := volcASRCredentialValue(cfg.AuthMode, creds)
	if err != nil {
		return err
	}
	return store.Set(account, value)
}

func volcASRCredentialValue(mode volcasr.AuthMode, creds volcasr.Credentials) (string, error) {
	if !creds.Valid(mode) {
		return "", volcasr.ErrCredentials
	}
	if mode == volcasr.AuthAPIKey {
		return creds.APIKey, nil
	}
	// Store the pair as one Keychain item so replacing it never leaves mixed credentials.
	return creds.AppID + "\n" + creds.AccessToken, nil
}
