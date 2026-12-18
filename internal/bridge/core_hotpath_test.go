package bridge

import (
	"fmt"
	"testing"
)

func TestIntersectsMatchesSetSemanticsForShortKeySequences(t *testing.T) {
	keys := []Key{"", "a", "b"}
	sequences := [][]Key{{}}
	for size := 1; size <= 4; size++ {
		previous := append([][]Key(nil), sequences...)
		for _, sequence := range previous {
			if len(sequence) != size-1 {
				continue
			}
			for _, key := range keys {
				sequences = append(sequences, append(cloneKeys(sequence), key))
			}
		}
	}
	for _, left := range sequences {
		for _, right := range sequences {
			if got, want := intersects(left, right), setModelIntersects(left, right); got != want {
				t.Fatalf("intersects(%q, %q)=%t, want %t", left, right, got, want)
			}
		}
	}
}

func TestIntersectsLargeSequencesMatchSetModelAcrossThreshold(t *testing.T) {
	for _, sizes := range [][2]int{{8, 8}, {9, 9}, {1, 65}, {65, 1}, {64, 64}} {
		left := make([]Key, sizes[0])
		right := make([]Key, sizes[1])
		for i := range left {
			left[i] = Key(fmt.Sprintf("left-%d", i))
		}
		for i := range right {
			right[i] = Key(fmt.Sprintf("right-%d", i))
		}
		positions := []int{-1, 0, len(right) / 2, len(right) - 1}
		for _, position := range positions {
			candidate := cloneKeys(right)
			if position >= 0 {
				candidate[position] = left[position%len(left)]
			}
			if got, want := intersects(left, candidate), setModelIntersects(left, candidate); got != want {
				t.Fatalf("sizes=%v overlap=%d: intersects=%t, want %t", sizes, position, got, want)
			}
		}
	}
}

func TestPendingSnapshotIsIsolatedAndRetiresWithItsSession(t *testing.T) {
	core, device := setupCore(t, mustBinding(t, PolicyAfterDrain, "ctrl", "space"))
	press := mustPress(t, device, "voice", 1)
	token := prepareToken(t, mustStep(t, core, VoiceBegan(press)))
	mustStep(t, core, Configure(mustBinding(t, PolicyToggle, "option", "enter", "fn")))

	snapshot := core.Snapshot()
	if !snapshot.HasPending || snapshot.Pending.Policy() != PolicyToggle {
		t.Fatalf("pending configuration missing from snapshot: %+v", snapshot)
	}
	snapshot.Pending.keys[0] = "mutated"
	if got := core.Snapshot().Pending.Keys(); fmt.Sprint(got) != "[option enter fn]" {
		t.Fatalf("snapshot mutation changed Core's pending chord: %v", got)
	}
	mustStep(t, core, SourceFailed(token))
	retired := core.Snapshot()
	if retired.HasPending || retired.Pending.Policy() != 0 || len(retired.Pending.keys) != 0 {
		t.Fatalf("retired pending configuration remained visible: %+v", retired)
	}
}

func setModelIntersects(left, right []Key) bool {
	set := make(map[Key]struct{}, len(left))
	for _, key := range left {
		set[key] = struct{}{}
	}
	for _, key := range right {
		if _, found := set[key]; found {
			return true
		}
	}
	return false
}

func BenchmarkIntersectsShortChords(b *testing.B) {
	for _, size := range []int{1, 2, 4} {
		left := make([]Key, size)
		right := make([]Key, size)
		for i := range left {
			left[i] = Key(fmt.Sprintf("left-%d", i))
			right[i] = Key(fmt.Sprintf("right-%d", i))
		}
		b.Run(fmt.Sprintf("%d-no-overlap", size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = intersects(left, right)
			}
		})
		right[size-1] = left[size-1]
		b.Run(fmt.Sprintf("%d-last-overlap", size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = intersects(left, right)
			}
		})
	}
}

func BenchmarkSnapshotPendingChord(b *testing.B) {
	initial, err := NewBinding(PolicyAfterDrain, "ctrl", "shift", "space")
	if err != nil {
		b.Fatal(err)
	}
	pending, err := NewBinding(PolicyToggle, "option", "enter", "fn")
	if err != nil {
		b.Fatal(err)
	}
	core, err := NewCore(initial)
	if err != nil {
		b.Fatal(err)
	}
	device, err := NewDevice("snapshot-benchmark", 1)
	if err != nil {
		b.Fatal(err)
	}
	press, err := NewPressToken(device, "voice", 1)
	if err != nil {
		b.Fatal(err)
	}
	for _, event := range []Event{DeviceConnected(device), RouteAvailable(true), ScopeAvailable(true), VoiceBegan(press), Configure(pending)} {
		if _, err := core.Step(event); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = core.Snapshot()
	}
}
