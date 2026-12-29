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

// The ordinary local route must also see release before the last source read,
// even when vocabulary, early segmentation and language tooling are all off.
func TestOrdinaryLocalPlannerEndsOnRelease(t *testing.T) {
	f := newP0Fixture(t, "完成")
	f.vocabulary = nil
	f.preferencesState.value.CleanupEnabled = false
	f.audioSession.toolID = localASRToolID
	press := f.start(t, 1)
	plan, _ := f.audioSession.planFor(f.desktopPress.token)
	p := plan.pipeline
	active := p != nil && p.pieceLife != nil && p.pieceLife.Err() == nil && !p.earlyLocalPieces && p.revision == nil
	f.finish(t, press, "完成", false)
	if !active || p.pieceLife.Err() == nil {
		t.Fatal("ordinary local planning not fenced by release")
	}
}

func TestOrdinaryWindowRequiresDevelopmentHost(t *testing.T) {
	s, _, _, _, _ := newTranscriptAudioHost(t, nil)
	s.development = false
	if p := s.freezePipeline(); p != nil && p.ordinaryWindow {
		t.Fatal("ordinary prefetch in release")
	}
	s.development = true
	p := s.freezePipeline()
	s.development = false
	if p == nil || !p.ordinaryWindow || p.earlyLocalPieces || p.revision != nil {
		t.Fatal("Dev did not freeze independent ordinary planning")
	}
	if next := s.freezePipeline(); next != nil && next.ordinaryWindow {
		t.Fatal("ordinary prefetch leaked to next press")
	}
}
