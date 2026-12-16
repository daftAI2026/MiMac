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
	providers := cloudInventory(dir, settings, batchStore, seedStore).recorded
	if len(providers) != 2 || providers[0].key != seedProvider.key || providers[1].key != qwenProvider.key {
		t.Fatalf("recorded providers = %+v", providers)
	}
	for _, provider := range providers {
		if provider.kind != "cloud" || provider.generation == "" || strings.Contains(provider.generation, "secret") || provider.recognize != nil {
			t.Fatalf("provider exposed or omitted its metadata: %+v", provider)
		}
	}
	changedBatch := speechTestSecrets{openAISpeechAccount(qwen): "rotated-secret"}
	rotated := cloudInventory(dir, settings, changedBatch, seedStore).recorded
	if providers[1].generation == rotated[1].generation {
		t.Fatal("batch credential rotation did not change its generation digest")
	}
	changedSeed := speechTestSecrets{volcASRAccount(seed): "rotated-secret"}
	rotated = cloudInventory(dir, settings, batchStore, changedSeed).recorded
	if providers[0].generation == rotated[0].generation {
		t.Fatal("Seed credential rotation did not change its generation digest")
	}
	withoutSeed := cloudInventory(dir, settings, batchStore, speechTestSecrets{}).recorded
	if len(withoutSeed) != 1 || withoutSeed[0].key != qwenProvider.key {
		t.Fatalf("provider without Seed credentials remained listed: %+v", withoutSeed)
	}
	withoutBatch := cloudInventory(dir, settings, speechTestSecrets{}, seedStore).recorded
	if len(withoutBatch) != 1 || withoutBatch[0].key != seedProvider.key {
		t.Fatalf("provider without batch credentials remained listed: %+v", withoutBatch)
	}
}

func TestRecordedCloudLabelsUseSelectedModelBeforeCapabilityFilter(t *testing.T) {
	var inventory cloudProviderInventory
	tele := cloudSpeechSelection{provider: siliconProvider, batch: siliconProvider.batchConfig(openaispeech.Config{})}
	tele.batch.Model = "TeleAI/TeleSpeechASR"
	inventory.add(tele, "test-key")
	unavailable := cloudSpeechSelection{provider: qwenProvider, batch: qwenProvider.batchConfig(openaispeech.Config{})}
	unavailable.batch.Model = "qwen3-asr-realtime"
	inventory.add(unavailable, "test-key")
	if len(inventory.labels) != 2 || inventory.labels[siliconProvider.key] != tele.modelLabels() ||
		inventory.labels[qwenProvider.key] != unavailable.modelLabels() {
		t.Fatalf("configured labels = %+v", inventory.labels)
	}
	if len(inventory.recorded) != 1 || inventory.recorded[0].name != "TeleSpeechASR · 硅基流动" {
		t.Fatalf("recorded choices = %+v", inventory.recorded)
	}
	if got := historyActionLabel(false, inventory.recorded, false); got != "发送至TeleSpeechASR · 硅基流动转写" {
		t.Fatalf("cloud destination = %q", got)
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
	providers := cloudInventory(dir, settings, store, nil).recorded
	if len(providers) != 1 {
		t.Fatalf("configured providers = %+v", providers)
	}
	recognize := recordedCloudRecognizer(filepath.Join(dir, cloudSpeechSettingsFilename), providers[0], store)
	store[account] = "rotated-after-discovery"
	_, err := recognize(t.Context(), openaispeech.SampleRate, []int16{1, 2, 3})
	if err == nil || strings.Contains(err.Error(), "rotated-after-discovery") {
		t.Fatalf("stale provider recognition = %v", err)
	}

	store[account] = "discovered-key"
	providers = cloudInventory(dir, settings, store, nil).recorded
	recognize = recordedCloudRecognizer(filepath.Join(dir, cloudSpeechSettingsFilename), providers[0], store)
	changed := config
	changed.BaseURL = "https://changed.example.test/v1"
	if err := (cloudSpeechSettings{Provider: qwenProvider.key, Batch: map[string]openaispeech.Config{qwenProvider.key: changed}}).
		save(filepath.Join(dir, cloudSpeechSettingsFilename)); err != nil {
		t.Fatal(err)
	}
	if _, err := recognize(t.Context(), openaispeech.SampleRate, []int16{1, 2, 3}); err == nil {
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

func TestRecordedSeedRejectsEmptyBeforeCredentials(t *testing.T) {
	_, err := transcribeRecordedSeed(t.Context(), 16000, nil, cloudSpeechSelection{provider: seedProvider}, nil)
	if !errors.Is(err, errInterruptedTranscriptionEmpty) {
		t.Fatal(err)
	}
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
			if err != nil || final.text != "synthetic local result" || final.recognizer != selection.modelLabels().sourced {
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
			if headers.Get("X-Api-Key") != "seed-api-key" || headers.Get("X-Api-Sequence") != "-1" || headers.Get("X-Api-App-Key") != "" || headers.Get("X-Api-Access-Key") != "" {
				t.Error("Seed API Key authentication header was not used")
			}
		} else if headers.Get("X-Api-Key") != "" || headers.Get("X-Api-App-Key") != "app-id" || headers.Get("X-Api-Access-Key") != "access-token" {
			t.Error("Seed legacy credential pair was not used")
		}
		_ = ws.SetDeadline(time.Now().Add(4 * time.Second))
		seq, request, ok := readRecordedSeedClientFrame(t, ws)
		if !ok {
			return
		}
		if seq != 1 || !bytes.Contains(request, []byte(`"format":"pcm","codec":"raw","rate":16000,"bits":16,"channel":1`)) {
			t.Error("invalid startup PCM contract")
		}
		_ = websocket.Message.Send(ws, recordedSeedFrame(0x91, 1, []byte(`{}`)))
		var got []int16
		next := int32(2)
		finalFrames := 0
		var last time.Time
		for {
			seq, audio, ok := readRecordedSeedClientFrame(t, ws)
			if !ok {
				return
			}
			if !last.IsZero() {
				gap := time.Since(last)
				t.Logf("frame interval %v", gap)
				if gap < 100*time.Millisecond || gap > 500*time.Millisecond {
					t.Errorf("unexpected frame interval %v", gap)
				}
			}
			if seq < 0 {
				next = -next
			}
			if seq != next || len(audio) > 5120 || (seq > 0 && len(audio) != 5120) {
				t.Errorf("frame seq=%d expected=%d size=%d", seq, next, len(audio))
			}
			next++
			last = time.Now()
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
	var inventory cloudProviderInventory
	inventory.add(cloudSpeechSelection{provider: seedProvider, seed: volcasr.Config{ResourceID: "volc.bigasr.sauc.duration"}}, "test-key")
	inventory.add(cloudSpeechSelection{provider: qwenProvider, batch: qwenProvider.batchConfig(openaispeech.Config{})}, "test-key")
	cloud := append(inventory.recorded,
		recordedProvider{key: "ignored", name: "ignored", kind: "local"},
		recordedProvider{key: "manual-only", name: "manual only", kind: "cloud", recordedCapability: recordedCapability{modes: manualMode, protocol: multipartWAV}},
	)
	got := nativeFallbackProviderOptions(cloud)
	want := []nativeprefs.FallbackProviderOption{
		{Key: seedProvider.key, Label: "豆包流式语音识别模型 1.0 · 火山引擎"},
		{Key: qwenProvider.key, Label: "Qwen3-ASR-Flash · 阿里云百炼"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback options = %+v, want %+v", got, want)
	}
}

var _ secretstore.Store = speechTestSecrets{}

func TestRecordedFallbackRejectsSilentAndShortAudio(t *testing.T) {
	for _, tc := range []struct {
		provider speechProvider
		pcm      []int16
	}{
		{openAIProvider, nil}, {openAIProvider, make([]int16, 16000)}, {groqProvider, []int16{1}}, {elevenLabsProvider, []int16{1}}, {seedProvider, []int16{0}},
	} {
		selection := cloudSpeechSelection{provider: tc.provider, batch: tc.provider.batchConfig(openaispeech.Config{})}
		calls := 0
		_, err := transcribeDictationFallbackWithSelection(t.Context(), 16000, tc.pcm, selection, true, nil, func(context.Context, cloudSpeechSelection, []int16) (dictationFinal, error) {
			calls++
			return dictationFinal{}, nil
		})
		if err == nil || calls != 0 {
			t.Errorf("%s sent %d samples, err %v", tc.provider.key, len(tc.pcm), err)
		}
	}
}

func TestRecordedCloudCapabilities(t *testing.T) {
	for _, tc := range []struct {
		p                speechProvider
		wire             recordedProtocol
		bytes            int64
		minimum, maximum time.Duration
	}{
		{openAIProvider, multipartWAV, 25_000_000, 0, 0},
		{groqProvider, multipartWAV, 25_000_000, 10 * time.Millisecond, 0},
		{siliconProvider, multipartWAV, 50_000_000, 0, time.Hour},
		{elevenLabsProvider, multipartWAV, 5_000_000_000, 100 * time.Millisecond, 0},
		{deepgramProvider, binaryWAV, 2_000_000_000, 0, 0},
		{qwenProvider, base64WAV, 10_000_000, 0, 5 * time.Minute},
		{funASRProvider, base64WAV, 2_000_000_000, 0, 5 * time.Minute},
		{customProvider, multipartWAV, 0, 0, 0},
		{seedProvider, streamPCM, 0, 0, 5 * time.Minute},
	} {
		t.Run(tc.p.key, func(t *testing.T) {
			c := recordedCloudCapability(cloudSpeechSelection{provider: tc.p, batch: tc.p.batchConfig(openaispeech.Config{})})
			if c.protocol != tc.wire || c.maxBytes != tc.bytes || c.minDuration != tc.minimum || c.maxDuration != tc.maximum || c.modes != manualMode|fallbackMode {
				t.Fatalf("capability %+v", c)
			}
			minimum := max(1, int(tc.minimum*16000/time.Second))
			low := make([]int16, minimum)
			low[minimum-1] = -1
			if err := c.checkPCM(manualMode, low); err != nil {
				t.Fatal(err)
			}
			if err := c.checkSamples(fallbackMode, minimum-1); err == nil {
				t.Fatal("short recording accepted")
			}
			maximum := 120 * 16000
			if tc.p == seedProvider {
				maximum = 300 * 16000
				if err := c.checkSamples(fallbackMode, 30*16000+1); err == nil {
					t.Error("unfinishable automatic recording")
				}
			}
			if c.checkSamples(manualMode, maximum) != nil || !errors.Is(c.checkSamples(manualMode, maximum+1), errRecordingTooLong) {
				t.Fatalf("local recording limit %+v", c)
			}
			if c.protocol != streamPCM {
				c.maxSamples = 0
				c.maxBytes = 46
				if tc.wire == base64WAV {
					c.maxBytes = int64(len("data:audio/wav;base64,") + 64)
				}
				c.minDuration = 0
				if c.checkSamples(manualMode, 1) != nil || c.checkSamples(manualMode, 3) == nil {
					t.Errorf("encoded size %+v", c)
				}
			}
		})
	}
	for _, sel := range []cloudSpeechSelection{
		{}, {provider: deepgramProvider}, {provider: customProvider, batch: openaispeech.Config{Protocol: "other"}},
		{provider: qwenProvider, batch: openaispeech.Config{Protocol: openaispeech.ProtocolQwen, Model: "qwen3-asr-realtime"}},
	} {
		if recordedCloudCapability(sel).modes != 0 {
			t.Errorf("unsupported recording %+v", sel.provider)
		}
	}
}

func TestRecordedSeedBudget(t *testing.T) {
	if d := recordedSeedTimeout(16000 * 60); d <= volcasr.OpenTimeout+60*time.Second+volcasr.FinalTimeout {
		t.Errorf("no network margin %v", d)
	}
}
