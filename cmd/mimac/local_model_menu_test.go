package main

import (
	"context"
	"mimac.local/mimac/internal/voicetools"
	"slices"
	"strings"
	"testing"
)

func TestMappingReadySubsetsPreserveStableOrderAndInventory(t *testing.T) {
	names := []string{"z", "B", "b", "参", "a", "A"}
	for mask := 0; mask < 1<<len(names); mask++ {
		local := &voiceTool{id: localASRToolID, active: true}
		for i, name := range names {
			local.snapshot.Models = append(local.snapshot.Models, voicetools.ModelChoice{ID: name, Name: name, Imported: true, Ready: mask>>i&1 != 0})
		}
		original := slices.Clone(local.snapshot.Models)
		s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{local}}}
		var want, got []string
		for _, m := range original {
			if m.Ready {
				want = append(want, m.ID)
			}
		}
		slices.SortStableFunc(want, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		for _, c := range s.mappingVoiceChoices(s.tools) {
			got = append(got, c.offlineID)
		}
		if !slices.Equal(got, want) || !slices.Equal(local.snapshot.Models, original) {
			t.Fatalf("mask=%d got=%q want=%q", mask, got, want)
		}
	}
}

func BenchmarkMappingModelMenu(b *testing.B) {
	b.Setenv("MIMAC_LOCAL_ASR_DIR", b.TempDir())
	inventory := discoverLocalASR(context.Background(), voicetools.Locator{})
	if len(inventory.Models) < 2 {
		b.Fatal("missing recommendations")
	}
	for _, tc := range []struct {
		name  string
		count int
	}{{"none", 0}, {"one", 1}, {"all", len(inventory.Models)}} {
		b.Run(tc.name, func(b *testing.B) {
			local := &voiceTool{id: localASRToolID, active: true, snapshot: inventory}
			for i := range local.snapshot.Models {
				local.snapshot.Models[i].Ready = i < tc.count
			}
			s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{local}}}
			b.ReportAllocs()
			for b.Loop() {
				if len(s.mappingVoiceChoices(s.tools)) != tc.count {
					b.Fatal(tc.name)
				}
			}
		})
	}
}

func TestLocalModelDiscoveryAndFirstFrameShareDisplayOrder(t *testing.T) {
	t.Setenv("MIMAC_LOCAL_ASR_DIR", t.TempDir())
	got := discoverLocalASR(context.Background(), voicetools.Locator{}).Models
	if len(got) == 0 || len(got) != len(initialLocalModels) {
		t.Fatal("missing recommendations")
	}
	for i, m := range got {
		if m.ID != initialLocalModels[i].ID || m.Name != initialLocalModels[i].Name || (i > 0 && strings.ToLower(m.Name) < strings.ToLower(got[i-1].Name)) {
			t.Fatalf("inventory mismatch at %d", i)
		}
	}
}
