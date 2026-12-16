package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"mimac.local/mimac/internal/adapters/audiooutput"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/volcasr"
	nativeprefs "mimac.local/mimac/internal/platform/preferences"
	"mimac.local/mimac/internal/platform/secretstore"
)

func TestSeedRecordedFallbackSettingsAreOptionalAndMutuallyExclusive(t *testing.T) {
	path := t.TempDir() + "/cloud-speech.json"
	legacy := []byte(`{"provider":"seed"}`)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	settings, err := readCloudSpeechSettings(path)
	if err != nil || settings.SeedUseForDictationFallback {
		t.Fatalf("omitted Seed opt-in = %t, %v", settings.SeedUseForDictationFallback, err)
	}
	if err := os.WriteFile(path, []byte(`{"provider":"seed","seed_use_for_dictation_fallback":true,"unexpected":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCloudSpeechSettings(path); err == nil {
		t.Fatal("unknown cloud-speech.json fields were accepted")
	}

	seed, _ := (volcasr.Config{AuthMode: volcasr.AuthAPIKey}).Normalize()
	settings = cloudSpeechSettings{Provider: seedProvider.key, Seed: &seed, SeedUseForDictationFallback: true,
		Batch: map[string]openaispeech.Config{qwenProvider.key: {UseForDictationFallback: true}}}
	if err := settings.save(path); err != nil {
		t.Fatal(err)
	}
	secrets := speechTestSecrets{
		volcASRAccount(seed): "seed-key",
		openAISpeechAccount(qwenProvider.batchConfig(openaispeech.Config{})): "qwen-key",
	}
	if got := settings.configuredFallbackProviders(t.TempDir(), secrets, secrets); !slices.Equal(got, []speechProvider{seedProvider, qwenProvider}) {
		t.Fatalf("configured providers = %v", got)
	}
	cleared, err := setCloudSpeechFallbackProvider(path, qwenProvider.key)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.SeedUseForDictationFallback || !cleared.Batch[qwenProvider.key].UseForDictationFallback {
		t.Fatalf("batch selection was not exclusive: %+v", cleared)
	}
	seedSelected, err := setCloudSpeechFallbackProvider(path, seedProvider.key)
	if err != nil {
		t.Fatal(err)
	}
	if !seedSelected.SeedUseForDictationFallback || seedSelected.Batch[qwenProvider.key].UseForDictationFallback {
		t.Fatalf("Seed selection was not exclusive: %+v", seedSelected)
	}
}

func TestConfiguredRecordedCloudProvidersUseExactCredentialsAndDigest(t *testing.T) {
	dir := t.TempDir()
	qwen := qwenProvider.batchConfig(openaispeech.Config{})
	seed := volcasr.Config{Endpoint: "wss://example.test/asr", ResourceID: "resource-a", AuthMode: volcasr.AuthAPIKey}
	settings := cloudSpeechSettings{Provider: seedProvider.key, Seed: &seed, Batch: map[string]openaispeech.Config{
		qwenProvider.key: qwen,
	}}
	batchStore := speechTestSecrets{openAISpeechAccount(qwen): "qwen-secret"}
	seedStore := speechTestSecrets{volcASRAccount(seed): "seed-secret"}
	providers := recordedCloudProvidersWithStores(dir, settings, batchStore, seedStore)
	if len(providers) != 2 || providers[0].key != seedProvider.key || providers[1].key != qwenProvider.key {
		t.Fatalf("recorded providers = %+v", providers)
	}
	for _, provider := range providers {
		if provider.kind != "cloud" || provider.generation == "" || strings.Contains(provider.generation, "secret") || provider.recognize == nil {
			t.Fatalf("provider exposed or omitted its metadata: %+v", provider)
		}
	}
	changedBatch := speechTestSecrets{openAISpeechAccount(qwen): "rotated-secret"}
	rotated := recordedCloudProvidersWithStores(dir, settings, changedBatch, seedStore)
	if providers[1].generation == rotated[1].generation {
		t.Fatal("batch credential rotation did not change its generation digest")
	}
	changedSeed := speechTestSecrets{volcASRAccount(seed): "rotated-secret"}
	rotated = recordedCloudProvidersWithStores(dir, settings, batchStore, changedSeed)
	if providers[0].generation == rotated[0].generation {
		t.Fatal("Seed credential rotation did not change its generation digest")
	}
	withoutSeed := recordedCloudProvidersWithStores(dir, settings, batchStore, speechTestSecrets{})
	if len(withoutSeed) != 1 || withoutSeed[0].key != qwenProvider.key {
		t.Fatalf("provider without Seed credentials remained listed: %+v", withoutSeed)
	}
	withoutBatch := recordedCloudProvidersWithStores(dir, settings, speechTestSecrets{}, seedStore)
	if len(withoutBatch) != 1 || withoutBatch[0].key != seedProvider.key {
		t.Fatalf("provider without batch credentials remained listed: %+v", withoutBatch)
	}
}

func TestRecordedCloudRecognitionRejectsCredentialsChangedAfterDiscovery(t *testing.T) {
	dir := t.TempDir()
	config := qwenProvider.batchConfig(openaispeech.Config{})
	settings := cloudSpeechSettings{Provider: qwenProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: config}}
	if err := settings.save(filepath.Join(dir, cloudSpeechSettingsFilename)); err != nil {
		t.Fatal(err)
	}
	account := openAISpeechAccount(config)
	store := speechTestSecrets{account: "discovered-key"}
	providers := recordedCloudProvidersWithStores(dir, settings, store, nil)
	if len(providers) != 1 {
		t.Fatalf("configured providers = %+v", providers)
	}
	store[account] = "rotated-after-discovery"
	_, err := providers[0].recognize(t.Context(), openaispeech.SampleRate, []int16{1, 2, 3})
	if err == nil || strings.Contains(err.Error(), "rotated-after-discovery") {
		t.Fatalf("stale provider recognition = %v", err)
	}

	store[account] = "discovered-key"
	providers = recordedCloudProvidersWithStores(dir, settings, store, nil)
	changed := config
	changed.BaseURL = "https://changed.example.test/v1"
	if err := (cloudSpeechSettings{Provider: qwenProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: changed}}).
		save(filepath.Join(dir, cloudSpeechSettingsFilename)); err != nil {
		t.Fatal(err)
	}
	if _, err := providers[0].recognize(t.Context(), openaispeech.SampleRate, []int16{1, 2, 3}); err == nil {
		t.Fatal("provider recognition used a destination changed after discovery")
	}
}

func TestCloudFallbackConsentRevokesChangedSeedAndBatchDrafts(t *testing.T) {
	seed := volcasr.Config{Endpoint: "wss://old.example.test/asr", ResourceID: "resource-a", AuthMode: volcasr.AuthAPIKey}
	seedEnabled := cloudSpeechSettings{Seed: &seed, SeedUseForDictationFallback: true}
	draft := openAISpeechSettingsDraft{
		original: cloudSpeechSelection{provider: seedProvider, seed: seed},
		editing: cloudSpeechSelection{provider: seedProvider,
			seed: volcasr.Config{Endpoint: seed.Endpoint, ResourceID: "resource-b", AuthMode: seed.AuthMode}},
	}
	if draft.destinationChanged() || !draft.fallbackConsentDestinationChanged() {
		t.Fatal("Seed Resource ID should preserve the credential account and require fresh fallback consent")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*cloudSpeechSettings)
	}{
		{"endpoint", func(s *cloudSpeechSettings) { s.Seed.Endpoint = "wss://new.example.test/asr" }},
		{"resource", func(s *cloudSpeechSettings) { s.Seed.ResourceID = "resource-b" }},
		{"auth mode", func(s *cloudSpeechSettings) { s.Seed.AuthMode = volcasr.AuthLegacy }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := seedEnabled
			copy := *seedEnabled.Seed
			draft.Seed = &copy
			tc.mutate(&draft)
			refreshCloudFallbackConsent(&draft, seedEnabled, seedProvider.key)
			if draft.SeedUseForDictationFallback {
				t.Fatal("changed Seed destination retained fallback consent")
			}
		})
	}

	batch := openaispeech.Config{BaseURL: "https://old.example.test/v1", Protocol: openaispeech.ProtocolQwen, UseForDictationFallback: true}
	batchSaved := cloudSpeechSettings{Batch: map[string]openaispeech.Config{qwenProvider.key: batch}}
	changed := cloudSpeechSettings{Batch: map[string]openaispeech.Config{qwenProvider.key: batch}}
	changedConfig := changed.Batch[qwenProvider.key]
	changedConfig.BaseURL = "https://new.example.test/v1"
	changed.Batch[qwenProvider.key] = changedConfig
	refreshCloudFallbackConsent(&changed, batchSaved, qwenProvider.key)
	if changed.Batch[qwenProvider.key].UseForDictationFallback {
		t.Fatal("changed batch destination retained fallback consent")
	}

	removed := cloudSpeechSettings{Seed: seedEnabled.Seed, SeedUseForDictationFallback: true}
	refreshCloudFallbackConsent(&removed, seedEnabled, seedProvider.key)
	if removed.SeedUseForDictationFallback {
		t.Fatal("removed Seed credential retained fallback consent")
	}
}

func TestRecordedSeedRetriesSameBlockAndStopsOnCancellation(t *testing.T) {
	samples := make([]int16, 6500)
	for i := range samples {
		samples[i] = int16(i - 3000)
	}
	sink := &recordedSeedSinkProbe{backpressureOnce: true, final: "mock final"}
	final, err := transcribeRecordedSeedInto(context.Background(), openaispeech.SampleRate, samples, seedProvider, sink)
	if err != nil || final.text != "mock final" || final.pluginID != seedProvider.key {
		t.Fatalf("recorded Seed result = %+v, %v", final, err)
	}
	if len(sink.attempts) != 4 || !slices.Equal(sink.attempts[0], sink.attempts[1]) ||
		len(sink.attempts[0]) != 3200 || len(sink.attempts[2]) != 3200 || len(sink.attempts[3]) != 100 {
		t.Fatalf("write attempts did not retry the original bounded block: %v", sampleLengths(sink.attempts))
	}
	if sink.drains != 1 || sink.finalReads != 1 || sink.closes != 1 {
		t.Fatalf("Seed session lifecycle = drain:%d final:%d close:%d", sink.drains, sink.finalReads, sink.closes)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancelSink := &recordedSeedSinkProbe{cancelOnBackpressure: cancel}
	_, err = transcribeRecordedSeedInto(ctx, openaispeech.SampleRate, samples, seedProvider, cancelSink)
	if !errors.Is(err, context.Canceled) || cancelSink.drains != 0 || cancelSink.finalReads != 0 || cancelSink.closes != 1 {
		t.Fatalf("cancelled queue retry = %v, lifecycle drain:%d final:%d close:%d", err, cancelSink.drains, cancelSink.finalReads, cancelSink.closes)
	}
}

func TestRecordedSeedDoesNotPublishLateFinalAfterCancellation(t *testing.T) {
	for _, stage := range []string{"drain", "final"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			sink := &recordedSeedSinkProbe{final: "late result"}
			if stage == "drain" {
				sink.cancelOnDrain = cancel
			} else {
				sink.cancelOnFinal = cancel
			}
			final, err := transcribeRecordedSeedInto(ctx, openaispeech.SampleRate, []int16{1}, seedProvider, sink)
			if !errors.Is(err, context.Canceled) || final.text != "" {
				t.Fatalf("cancelled final = %+v, %v", final, err)
			}
			if stage == "drain" && sink.finalReads != 0 {
				t.Fatal("read final after drain cancelled")
			}
			if sink.closes != 1 {
				t.Fatalf("cancelled session closed %d times", sink.closes)
			}
		})
	}
}

func TestRecordedSeedRejectsEmptyPCMAndClosesOpenedSink(t *testing.T) {
	sink := &recordedSeedSinkProbe{}
	if _, err := transcribeRecordedSeedInto(context.Background(), openaispeech.SampleRate, nil, seedProvider, sink); !errors.Is(err, errInterruptedTranscriptionEmpty) {
		t.Fatalf("empty PCM error = %v", err)
	}
	if sink.drains != 0 || sink.finalReads != 0 || sink.closes != 1 {
		t.Fatalf("empty input lifecycle = drain:%d final:%d close:%d", sink.drains, sink.finalReads, sink.closes)
	}
}

type recordedSeedSinkProbe struct {
	attempts                   [][]int16
	backpressureOnce           bool
	cancelOnBackpressure       context.CancelFunc
	cancelOnDrain              context.CancelFunc
	cancelOnFinal              context.CancelFunc
	final                      string
	drains, finalReads, closes int
}

func (s *recordedSeedSinkProbe) TryWrite(samples []int16) error {
	s.attempts = append(s.attempts, append([]int16(nil), samples...))
	if s.backpressureOnce {
		s.backpressureOnce = false
		return audiooutput.ErrBackpressure
	}
	if s.cancelOnBackpressure != nil {
		s.cancelOnBackpressure()
		return audiooutput.ErrBackpressure
	}
	return nil
}
func (s *recordedSeedSinkProbe) Drain(context.Context) error {
	s.drains++
	if s.cancelOnDrain != nil {
		s.cancelOnDrain()
	}
	return nil
}
func (s *recordedSeedSinkProbe) FinalText() (string, error) {
	s.finalReads++
	if s.cancelOnFinal != nil {
		s.cancelOnFinal()
	}
	return s.final, nil
}
func (s *recordedSeedSinkProbe) Close() error { s.closes++; return nil }

func sampleLengths(chunks [][]int16) []int {
	lengths := make([]int, len(chunks))
	for i := range chunks {
		lengths[i] = len(chunks[i])
	}
	return lengths
}

func TestRecordedSeedLocalWebSocketPreservesLongFramesAndShortTail(t *testing.T) {
	for _, mode := range []volcasr.AuthMode{volcasr.AuthAPIKey, volcasr.AuthLegacy} {
		t.Run(string(mode), func(t *testing.T) {
			const sampleCount = 6720
			pcm := make([]int16, sampleCount)
			for i := range pcm {
				pcm[i] = int16(i%1024 - 512)
			}
			endpoint := recordedSeedMockServer(t, mode, pcm)
			cfg := volcasr.Config{Endpoint: endpoint, ResourceID: "local-resource", AuthMode: mode}
			secret := "seed-api-key"
			if mode == volcasr.AuthLegacy {
				secret = "app-id\naccess-token"
			}
			store := speechTestSecrets{volcASRAccount(cfg): secret}
			selection := cloudSpeechSelection{provider: seedProvider, seed: cfg}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			final, err := transcribeRecordedSeed(ctx, openaispeech.SampleRate, pcm, selection, store)
			if err != nil || final.text != "synthetic local result" || final.recognizer != seedProvider.name {
				t.Fatalf("local Seed recognition = %+v, %v", final, err)
			}
		})
	}
}

func TestRecordedSeedLocalWebSocketPreservesVeryShortTail(t *testing.T) {
	pcm := []int16{-300, 17, 2048, -9, 1}
	endpoint := recordedSeedMockServer(t, volcasr.AuthAPIKey, pcm)
	cfg := volcasr.Config{Endpoint: endpoint, ResourceID: "local-resource", AuthMode: volcasr.AuthAPIKey}
	store := speechTestSecrets{volcASRAccount(cfg): "seed-api-key"}
	final, err := transcribeRecordedSeed(t.Context(), openaispeech.SampleRate, pcm,
		cloudSpeechSelection{provider: seedProvider, seed: cfg}, store)
	if err != nil || final.text != "synthetic local result" {
		t.Fatalf("short-tail Seed result = %+v, %v", final, err)
	}
}

func TestRecordedSeedLocalWebSocketDisconnectDoesNotProduceFinal(t *testing.T) {
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
		if _, _, ok := readRecordedSeedClientFrame(t, ws); !ok {
			return
		}
		_ = websocket.Message.Send(ws, recordedSeedFrame(0x91, 1, []byte(`{}`)))
		for {
			seq, _, ok := readRecordedSeedClientFrame(t, ws)
			if !ok || seq < 0 {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	cfg := volcasr.Config{Endpoint: strings.Replace(server.URL, "http://", "ws://", 1), ResourceID: "local-resource", AuthMode: volcasr.AuthAPIKey}
	store := speechTestSecrets{volcASRAccount(cfg): "seed-api-key"}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err := transcribeRecordedSeed(ctx, openaispeech.SampleRate, []int16{1, 2, 3},
		cloudSpeechSelection{provider: seedProvider, seed: cfg}, store)
	if !errors.Is(err, volcasr.ErrTransport) {
		t.Fatalf("disconnected Seed session error = %v", err)
	}
}

func TestRecordedSeedLocalWebSocketLateFinalIsDiscardedAfterCancellation(t *testing.T) {
	finalFrameReady := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
		if _, _, ok := readRecordedSeedClientFrame(t, ws); !ok {
			return
		}
		_ = websocket.Message.Send(ws, recordedSeedFrame(0x91, 1, []byte(`{}`)))
		for {
			seq, _, ok := readRecordedSeedClientFrame(t, ws)
			if !ok {
				return
			}
			if seq < 0 {
				close(finalFrameReady)
				time.Sleep(50 * time.Millisecond)
				_ = websocket.Message.Send(ws, recordedSeedFrame(0x93, -3, []byte(`{"result":{"text":"late"}}`)))
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	cfg := volcasr.Config{Endpoint: strings.Replace(server.URL, "http://", "ws://", 1), ResourceID: "local-resource", AuthMode: volcasr.AuthAPIKey}
	store := speechTestSecrets{volcASRAccount(cfg): "seed-api-key"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		final, err := transcribeRecordedSeed(ctx, openaispeech.SampleRate, []int16{4, 5, 6},
			cloudSpeechSelection{provider: seedProvider, seed: cfg}, store)
		if err == nil && final.text != "" {
			result <- errors.New("late final was published")
			return
		}
		result <- err
	}()
	select {
	case <-finalFrameReady:
	case <-time.After(2 * time.Second):
		t.Fatal("mock server did not receive the final audio frame")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Seed session = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled Seed session did not return")
	}
}

func recordedSeedMockServer(t *testing.T, mode volcasr.AuthMode, want []int16) string {
	t.Helper()
	server := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		headers := ws.Request().Header
		if headers.Get("X-Api-Resource-Id") != "local-resource" {
			t.Error("Seed mock did not receive the configured resource ID")
		}
		if mode == volcasr.AuthAPIKey {
			if headers.Get("X-Api-Key") != "seed-api-key" {
				t.Error("Seed API Key authentication header was not used")
			}
		} else if headers.Get("X-Api-App-Key") != "app-id" || headers.Get("X-Api-Access-Key") != "access-token" {
			t.Error("Seed legacy credential pair was not used")
		}
		_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
		if _, _, ok := readRecordedSeedClientFrame(t, ws); !ok {
			return
		}
		_ = websocket.Message.Send(ws, recordedSeedFrame(0x91, 1, []byte(`{}`)))
		var got []int16
		finalFrames := 0
		for {
			seq, audio, ok := readRecordedSeedClientFrame(t, ws)
			if !ok {
				return
			}
			if len(audio)%2 != 0 {
				t.Error("Seed sent an odd PCM payload")
				return
			}
			for i := 0; i < len(audio); i += 2 {
				got = append(got, int16(binary.LittleEndian.Uint16(audio[i:i+2])))
			}
			if seq < 0 {
				finalFrames++
				break
			}
		}
		if finalFrames != 1 || !slices.Equal(got, want) {
			t.Errorf("Seed frames preserved PCM = %d samples; want %d", len(got), len(want))
		}
		_ = websocket.Message.Send(ws, recordedSeedFrame(0x93, -3, []byte(`{"result":{"text":"synthetic local result"}}`)))
	}))
	t.Cleanup(server.Close)
	return strings.Replace(server.URL, "http://", "ws://", 1)
}

func readRecordedSeedClientFrame(t *testing.T, ws *websocket.Conn) (int32, []byte, bool) {
	t.Helper()
	var wire []byte
	if err := websocket.Message.Receive(ws, &wire); err != nil {
		t.Errorf("receive Seed mock frame: %v", err)
		return 0, nil, false
	}
	if len(wire) < 12 {
		t.Error("truncated Seed client frame")
		return 0, nil, false
	}
	seq := int32(binary.BigEndian.Uint32(wire[4:8]))
	payloadLen := int(binary.BigEndian.Uint32(wire[8:12]))
	if payloadLen != len(wire)-12 {
		t.Error("Seed client frame length was inconsistent")
		return 0, nil, false
	}
	z, err := gzip.NewReader(bytes.NewReader(wire[12:]))
	if err != nil {
		t.Error(err)
		return 0, nil, false
	}
	defer z.Close()
	payload, err := io.ReadAll(z)
	if err != nil {
		t.Error(err)
		return 0, nil, false
	}
	return seq, payload, true
}

func recordedSeedFrame(kind byte, sequence int32, payload []byte) []byte {
	var frame bytes.Buffer
	frame.Write([]byte{0x11, kind, 0x10, 0})
	_ = binary.Write(&frame, binary.BigEndian, sequence)
	_ = binary.Write(&frame, binary.BigEndian, uint32(len(payload)))
	frame.Write(payload)
	return frame.Bytes()
}

func TestCloudGenerationDigestDoesNotExposeCredentialMaterial(t *testing.T) {
	left := recordedCloudGeneration("openai", []byte(`{"endpoint":"https://example.test"}`), "highly-secret-key")
	right := recordedCloudGeneration("openai", []byte(`{"endpoint":"https://example.test"}`), "another-secret-key")
	if left == right || strings.Contains(left, "highly-secret-key") || strings.Contains(left, "another-secret-key") {
		t.Fatalf("generation digest = %q", left)
	}
	if decoded, err := hex.DecodeString(left); err != nil || len(decoded) != 32 {
		t.Fatalf("generation digest is not a SHA-256 hex value: %q", left)
	}
}

func TestNativeFallbackProviderOptionsContainOnlyConcreteCloudProviders(t *testing.T) {
	cloud := []recordedProvider{
		{key: seedProvider.key, name: seedProvider.name, kind: "cloud"},
		{key: qwenProvider.key, name: qwenProvider.name, kind: "cloud"},
		{key: "ignored", name: "ignored", kind: "local"},
	}
	got := nativeFallbackProviderOptions(cloud)
	want := []nativeprefs.FallbackProviderOption{
		{Key: seedProvider.key, Label: seedProvider.name},
		{Key: qwenProvider.key, Label: qwenProvider.name},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback options = %+v, want %+v", got, want)
	}
}

var _ secretstore.Store = speechTestSecrets{}
