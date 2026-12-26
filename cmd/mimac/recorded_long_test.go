package main

import (
	"context"
	"errors"
	"testing"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/dictationhistory"
)

func TestRecordedLocalLongRecordingBoundary(t *testing.T) {
	model, ok := localasr.RecommendedModel("qwen3-asr-0-6b")
	if !ok {
		t.Fatal("managed Qwen model is missing")
	}
	managed := recordedLocalChoice(&localasr.Plugin{Manifest: model.ManagedManifest()})
	if managed.protocol != localPCM || localPCM == 0 {
		t.Fatalf("managed local PCM protocol = %d", managed.protocol)
	}
	if err := managed.checkSamples(manualMode, localRecordedMaxSamples+1); err != nil {
		t.Fatalf("managed local recording above 120 seconds was rejected: %v", err)
	}

	imported := recordedLocalChoice(&localasr.Plugin{Manifest: model.ManifestTemplate()})
	if imported.protocol != localPCM || imported.maxSamples != localRecordedMaxSamples {
		t.Fatalf("imported HTTP capability changed: %+v", imported.recordedCapability)
	}
	if err := imported.checkSamples(manualMode, localRecordedMaxSamples); err != nil {
		t.Fatalf("imported HTTP recording at 120 seconds was rejected: %v", err)
	}
	if err := imported.checkSamples(manualMode, localRecordedMaxSamples+1); !errors.Is(err, errRecordingTooLong) {
		t.Fatalf("imported HTTP recording above 120 seconds = %v", err)
	}
}

func TestRecordedCloudLongRecordingBoundariesRemainProviderSpecific(t *testing.T) {
	openAI := recordedCloudCapability(cloudSpeechSelection{
		provider: openAIProvider,
		batch:    openAIProvider.batchConfig(openaispeech.Config{Model: "whisper-1"}),
	})
	if openAI.maxSamples != localRecordedMaxSamples {
		t.Fatalf("OpenAI local sample budget changed: %+v", openAI)
	}
	if err := openAI.checkSamples(manualMode, localRecordedMaxSamples); err != nil {
		t.Fatalf("OpenAI 120-second recording rejected: %v", err)
	}
	if err := openAI.checkSamples(manualMode, localRecordedMaxSamples+1); !errors.Is(err, errRecordingTooLong) {
		t.Fatalf("OpenAI recording above 120 seconds = %v", err)
	}

	seed := recordedCloudCapability(cloudSpeechSelection{provider: seedProvider})
	const fiveMinutes = 5 * 60 * localasr.SampleRate
	if err := seed.checkSamples(manualMode, fiveMinutes); err != nil {
		t.Fatalf("Seed five-minute manual recording rejected: %v", err)
	}
	if err := seed.checkSamples(manualMode, fiveMinutes+1); !errors.Is(err, errRecordingTooLong) {
		t.Fatalf("Seed manual recording above five minutes = %v", err)
	}
	if err := seed.checkSamples(fallbackMode, 30*localasr.SampleRate+1); !errors.Is(err, errRecordingTooLong) {
		t.Fatalf("Seed automatic recording above 30 seconds = %v", err)
	}
}

func TestManagedLocalRecordedHistoryPassesLongWAVOnce(t *testing.T) {
	const tailSamples = 37
	samples := make([]int16, localRecordedMaxSamples+tailSamples)
	for i := range samples {
		// Weak non-zero PCM must remain in the history request unchanged.
		samples[i] = 1
	}

	store, err := dictationhistory.Open(t.TempDir(), dictationhistory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(dictationhistory.Record{ID: "long", Transcript: "已有稿"}, &dictationhistory.WAV{SampleRate: localasr.SampleRate, Samples: samples}); err != nil {
		t.Fatal(err)
	}
	wav, rate, err := store.ReadWAV("long")
	if err != nil {
		t.Fatal(err)
	}
	defer clear(wav)

	model, ok := localasr.RecommendedModel("qwen3-asr-0-6b")
	if !ok {
		t.Fatal("managed Qwen model is missing")
	}
	p := recordedLocalChoice(&localasr.Plugin{Manifest: model.ManagedManifest()})
	calls := 0
	p.recognize = func(_ context.Context, gotRate int, pcm []int16) (dictationFinal, error) {
		calls++
		if gotRate != localasr.SampleRate {
			t.Fatalf("sample rate = %d", gotRate)
		}
		if len(pcm) != len(samples) || pcm[0] != 1 || pcm[len(pcm)-1] != 1 {
			t.Fatalf("history sent %d samples, first=%d last=%d", len(pcm), pcm[0], pcm[len(pcm)-1])
		}
		return dictationFinal{text: "完整原稿"}, nil
	}

	final, err := transcribeHistoryWAV(t.Context(), make(chan struct{}, 1), rate, wav, p)
	if err != nil {
		t.Fatal(err)
	}
	if final.text != "完整原稿" || calls != 1 {
		t.Fatalf("long history result %q after %d provider calls", final.text, calls)
	}
}
