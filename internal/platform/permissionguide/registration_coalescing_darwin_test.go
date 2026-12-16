//go:build darwin

package permissionguide

import (
	"slices"
	"testing"
	"time"
)

func TestRegistrationEvidenceCoalescingKeepsLatestForEveryBoundedOrder(t *testing.T) {
	base := time.Date(2026, 11, 23, 16, 30, 0, 0, time.UTC)
	run := func(order []int) {
		t.Helper()
		want := base.Add(time.Duration(slices.Max(order)) * time.Nanosecond)
		watcher := &registrationLogWatcher{evidence: make(chan RegistrationEvidence, 1)}
		proof := &DragRegistrationProof{}
		for _, tick := range order {
			event := RegistrationEvidence{
				Stale: true, StaleAt: base.Add(time.Duration(tick) * time.Nanosecond),
				StaleCodeHash: "old", CurrentCodeHash: "current",
			}
			if !watcher.observeRegistrationEvidence(proof, event) {
				t.Fatalf("same signature rejected at tick %d in %v", tick, order)
			}
		}
		if proof.invalidated.Load() || len(watcher.evidence) != 1 || !watcher.lastStale.StaleAt.Equal(want) {
			t.Fatalf("coalesced state for %v: invalidated=%t latest=%v queued=%d, want %v", order, proof.invalidated.Load(), watcher.lastStale.StaleAt, len(watcher.evidence), want)
		}
		if got := <-watcher.evidence; !got.StaleAt.Equal(want) {
			t.Fatalf("published event for %v has time %v, want %v", order, got.StaleAt, want)
		}
	}

	// Repetition beyond the old 32-event queue remains bounded while retaining
	// the newest timestamp.
	for count := 1; count <= 128; count++ {
		order := make([]int, count)
		for i := range order {
			order[i] = i
		}
		run(order)
	}

	// Exhaust all 5! timestamp arrival orders. Coalescing is a max operation,
	// so the retained evidence must be independent of delivery order.
	var visit func([]int, []bool)
	visit = func(order []int, used []bool) {
		if len(order) == 5 {
			run(order)
			return
		}
		for tick := range used {
			if used[tick] {
				continue
			}
			used[tick] = true
			visit(append(order, tick), used)
			used[tick] = false
		}
	}
	visit(nil, make([]bool, 5))
}
