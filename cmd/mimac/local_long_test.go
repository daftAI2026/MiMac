package main

import (
	"context"
	"strings"
	"testing"

	"mimac.local/mimac/internal/adapters/localasr"
)

func TestManagedLongCaptionCapability(t *testing.T) {
	model, ok := localasr.RecommendedModel("qwen3-asr-0-6b")
	if !ok {
		t.Fatal("no fixture")
	}
	tool := &voiceTool{id: localASRToolID}
	tool.local = &localasr.Plugin{Manifest: model.ManagedManifest()}
	if enabled, detail := voiceToolLiveTextSetting(tool); !enabled || !strings.Contains(detail, "分段") {
		t.Fatal(enabled, detail)
	}
	tool.local = &localasr.Plugin{Manifest: model.ManifestTemplate()}
	if enabled, _ := voiceToolLiveTextSetting(tool); enabled {
		t.Fatal("HTTP plugin advertised continuous speech")
	}
}

// Exercise the host's actual catalog routing. Only the native decoder is
// replaced, so this test neither downloads nor opens any model.
func TestManagedEarlyScheduleByPlugin(t *testing.T) {
	for _, id := range []string{"qwen3-asr-0-6b", "whisper-tiny", "sherpa-paraformer-zh", "sherpa-sensevoice-small", "sherpa-firered-asr2-ctc", "sherpa-parakeet-tdt-v3"} {
		model, ok := localasr.RecommendedModel(id)
		if !ok {
			t.Errorf("missing model %s", id)
			continue
		}
		for _, managed := range []bool{true, false} {
			manifest := model.ManifestTemplate()
			if managed {
				manifest = model.ManagedManifest()
			}
			plugin := &localasr.Plugin{Manifest: manifest}
			if plugin.IsManaged() != managed {
				t.Fatalf("%s: test plugin identity", id)
			}
			cfg := audioRouteConfig{recognitionConfig: recognitionConfig{local: plugin}, AppPath: t.TempDir() + "/model.json"}
			route, worker, err := localRecognition(cfg, beginDirectTranscript, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			route.openWithVocabulary = nil
			for _, enabled := range []bool{true, false} {
				sh := &shell{development: true}
				sh.preferencesState.value.EarlyLocalPieces = enabled
				probe := &earlyScheduleProbe{appleRecognizerTestStub: &appleRecognizerTestStub{}}
				sink := &directRecognitionSink{pipeline: sh.freezePipeline(), route: route, target: &appleRouteTestTarget{}, open: func(context.Context) (localRecognizer, error) { return &leasedRecognizer{localRecognizer: probe}, nil }}
				if err := sink.StartSession(t.Context()); err != nil {
					t.Fatal(err)
				}
				if probe.count != boolNumber(enabled && managed) || sink.revision != nil || route.earlyPieces != (managed && model.Family == localasr.FamilyQwen) {
					t.Errorf("%s managed=%v enabled=%v schedule=%d qwen=%v", id, managed, enabled, probe.count, route.earlyPieces)
				}
			}
			hostOffline.retire(worker)
		}
	}
}
