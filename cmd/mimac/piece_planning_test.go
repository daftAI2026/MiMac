// [INPUT] Two frozen presses and the real stop and gate-close effect paths.
// [OUTPUT] Release stops planning for its token only, including a gate closed without Stop.
// [POS] Host-only test for the optional managed recognition planner.
package main

import (
	"mimac.local/mimac/internal/bridge"
	"testing"
)

func TestStopFencesOnlyMatchingPiecePlanner(t *testing.T) {
	s, _, _, _, _ := newTranscriptAudioHost(t, nil)
	s.preferencesState.value.EarlyLocalPieces = true
	first, second := s.freezePipeline(), s.freezePipeline()
	if first == nil || second == nil || first.pieceLife == nil || second.pieceLife == nil {
		t.Fatal("missing frozen planner")
	}
	defer first.endPieces()
	defer second.endPieces()
	one, two := xiaomiRouteSessionToken(t, 1), xiaomiRouteSessionToken(t, 2)
	h := s.audioSession
	h.plans.Store(one, sessionPlan{pipeline: first})
	h.plans.Store(two, sessionPlan{pipeline: second})
	if err := h.Submit(bridge.StopSourceEffect{Token: one}); err != nil {
		t.Fatal(err)
	}
	if first.pieceLife.Err() == nil || second.pieceLife.Err() != nil {
		t.Fatal("stop crossed press boundary")
	}
	if err := h.Submit(bridge.CloseGateEffect{Token: two}); err != nil {
		t.Fatal(err)
	}
	if second.pieceLife.Err() == nil {
		t.Fatal("gate left the planner open")
	}
}
