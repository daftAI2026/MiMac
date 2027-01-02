package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type earlyScheduleProbe struct {
	*appleRecognizerTestStub
	count int
	err   error
}

func (p *earlyScheduleProbe) EnableEarlySegmentation() error { p.count++; return p.err }

func TestEarlyLocalPiecesFrozenAtPress(t *testing.T) {
	for _, test := range []struct {
		name                      string
		enabled, eligible, reject bool
		want                      int
	}{
		{"ordinary", false, true, false, 0},
		{"enabled", true, true, false, 1},
		{"other_provider", true, false, false, 0},
		{"rejected_uses_normal_schedule", true, true, true, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			sh := &shell{}
			set := func(v bool) {
				data, err := json.Marshal(map[string]bool{"early_local_pieces": v})
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &sh.preferencesState.value); err != nil {
					t.Fatal(err)
				}
			}
			set(test.enabled)
			snapshot := sh.freezePipeline()
			set(!test.enabled)
			for i, p := range []*pressPipeline{snapshot, sh.freezePipeline()} {
				probe := &earlyScheduleProbe{appleRecognizerTestStub: &appleRecognizerTestStub{}}
				if test.reject {
					probe.err = errors.New("unavailable")
				}
				sink := &directRecognitionSink{
					pipeline: p, route: &directRecognitionRoute{earlyPieces: test.eligible}, target: &appleRouteTestTarget{},
					open: func(context.Context) (localRecognizer, error) { return &leasedRecognizer{localRecognizer: probe}, nil },
				}
				if err := sink.StartSession(t.Context()); err != nil {
					t.Fatal(err)
				}
				want := test.want
				if i == 1 && test.eligible {
					want = 1 - want
				}
				if probe.count != want || sink.revision != nil || p != nil && (p.revision != nil || p.cleanup.Policy.Enabled) {
					t.Fatalf("press %d: segmentation calls=%d want=%d revision=%v", i, probe.count, want, sink.revision != nil)
				}
			}
		})
	}
}

type remoteEarlyProbe struct {
	*earlyScheduleProbe
	scoring int
}

func (p *remoteEarlyProbe) UseRemotePauseScoring() { p.scoring++ }
func TestRemoteEarlyScoringNeedsSelectedInputAndSchedule(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		remote, early, reject bool
		want                  int
	}{
		{"remote", true, true, false, 1}, {"mic", false, true, false, 0}, {"off", true, false, false, 0}, {"unavailable", true, true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &remoteEarlyProbe{earlyScheduleProbe: &earlyScheduleProbe{appleRecognizerTestStub: &appleRecognizerTestStub{}}}
			if tc.reject {
				p.err = errors.New("not available")
			}
			s := &directRecognitionSink{remotePauseScoring: tc.remote, route: &directRecognitionRoute{earlyPieces: true}, pipeline: &pressPipeline{earlyLocalPieces: tc.early}, target: &appleRouteTestTarget{}, open: func(context.Context) (localRecognizer, error) { return &leasedRecognizer{localRecognizer: p}, nil }}
			if err := s.StartSession(t.Context()); err != nil {
				t.Fatal(err)
			}
			if p.scoring != tc.want {
				t.Fatalf("score requests %d want %d", p.scoring, tc.want)
			}
		})
	}
}
