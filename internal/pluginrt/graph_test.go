package pluginrt

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

// Enumerate every four-node DAG with edges pointing to earlier IDs. Compute
// reachability independently with bitsets, including the failed stop itself.
func TestSharedDependencyOwnership(t *testing.T) {
	ids := []string{"a", "b", "c", "d"}
	fault := errors.New("stop failed")
	for edges := range 1 << 6 {
		for failed := -1; failed < len(ids); failed++ {
			for _, reverse := range []bool{false, true} {
				var manifests []Manifest
				var starts, stops []string
				var reachable [4]int
				for i, id := range ids {
					m := manifest(id, nil, &starts, &stops)
					reachable[i] = 1 << i
					for j := range i {
						if edges&(1<<(i*(i-1)/2+j)) != 0 {
							m.Requires = append(m.Requires, ids[j])
							reachable[i] |= reachable[j]
						}
					}
					start := m.Start
					m.Start = func() (StopFunc, error) {
						stop, err := start()
						return func() error {
							if err := stop(); err != nil || i != failed {
								return err
							}
							return fault
						}, err
					}
					manifests = append(manifests, m)
				}
				if reverse {
					slices.Reverse(manifests)
				}
				r, err := New(manifests...)
				testutil.NoError(t, err)
				for _, m := range manifests {
					clear(m.Requires)
				}
				want := 0
				for _, m := range manifests {
					i := slices.Index(ids, m.ID)
					testutil.NoError(t, r.Enable(ids[i]))
					testutil.NoError(t, r.Enable(ids[i]))
					want |= reachable[i]
					for j, id := range ids {
						if r.Active(id) != (want&(1<<j) != 0) {
							t.Fatalf("edges=%b enable=%d id=%s", edges, i, id)
						}
					}
				}
				if len(starts) != len(ids) {
					t.Fatalf("start count: %v", starts)
				}
				for i, id := range ids {
					for _, other := range starts {
						j := slices.Index(ids, other)
						if i != j && reachable[j]&(1<<i) != 0 {
							if slices.Index(starts, id) >= slices.Index(starts, other) {
								t.Fatalf("dependency started late: %v", starts)
							}
							if err := r.Disable(id); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("active module %q", other)) {
								t.Fatalf("edges=%b starts=%v disable=%s err=%v", edges, starts, id, err)
							}
							break
						}
					}
				}
				keep := 0
				if failed >= 0 {
					keep = reachable[failed]
				}
				for range 2 {
					if err := r.Close(); errors.Is(err, fault) != (failed >= 0) {
						t.Fatalf("close=%v", err)
					}
					for i, id := range ids {
						pinned := keep&(1<<i) != 0
						expectedStops := 1
						if pinned && i != failed {
							expectedStops = 0
						}
						if r.Active(id) != pinned || errors.Is(r.Failure(id), fault) != (i == failed) ||
							strings.Count(strings.Join(stops, ""), id) != expectedStops {
							t.Fatalf("edges=%b failed=%d stops=%v id=%s", edges, failed, stops, id)
						}
					}
				}
			}
		}
	}
}
