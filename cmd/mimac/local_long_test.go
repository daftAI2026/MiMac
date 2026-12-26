package main

import (
	"mimac.local/mimac/internal/adapters/localasr"
	"strings"
	"testing"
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
