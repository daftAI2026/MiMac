// [INPUT] Synthetic timing receipts.
// [OUTPUT] Nearest-rank p95 and failure accounting.
// [POS] Calibration math only.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import "testing"

func TestPairedSummary(t *testing.T) {
	var trials []trial
	for n := 20; n > 0; n-- {
		v := float64(n)
		trials = append(trials, trial{State: "cold", Callback: &v, Nonzero: &v, Released: true})
	}
	trials = append(trials, trial{State: "cold", Failure: "closed"}, trial{State: "hot"})
	s := summarize(trials, "cold")
	if s.Count != 21 || s.Failures != 1 || *s.Callback != 19 || *s.Nonzero != 19 {
		t.Fatal(s)
	}
}
