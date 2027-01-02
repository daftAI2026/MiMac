//go:build darwin

package memorypressure

import "testing"

func TestLevelForDispatchFlags(t *testing.T) {
	for _, test := range []struct {
		name  string
		flags uintptr
		level Level
		ok    bool
	}{
		{name: "warning", flags: dispatchMemoryPressureWarn, level: Warning, ok: true},
		{name: "critical", flags: dispatchMemoryPressureCritical, level: Critical, ok: true},
		{name: "critical wins", flags: dispatchMemoryPressureWarn | dispatchMemoryPressureCritical, level: Critical, ok: true},
		{name: "normal", flags: 0x01, level: Normal, ok: true},
		{name: "unrelated", flags: 0x08},
		{name: "warning wins", flags: 0x03, level: Warning, ok: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := levelForDispatchFlags(test.flags)
			if got != test.level || ok != test.ok {
				t.Fatalf("levelForDispatchFlags(%#x) = %v, %t, want %v, %t", test.flags, got, ok, test.level, test.ok)
			}
		})
	}
}

func TestMemoryPressureWatcherStopsAndResubscribes(t *testing.T) {
	for range 2 {
		stop, err := Watch(func(Level) {})
		if err != nil {
			t.Fatal(err)
		}
		stop()
		stop()
	}
}
