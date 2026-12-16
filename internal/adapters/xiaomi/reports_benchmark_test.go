package xiaomi

import (
	"testing"

	"mimac.local/mimac/internal/bridge"
)

func BenchmarkKeyReports(b *testing.B) {
	d, err := bridge.NewDevice("hid:2717:32b8", 1)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		frames [][]byte
	}{
		{"held", [][]byte{usagePayload(0, 6)}},
		{"chord", [][]byte{usagePayload(9, 6, 7)}},
		{"reordered", [][]byte{usagePayload(9, 6, 7), usagePayload(6, 7, 9)}},
		{"press_release", [][]byte{usagePayload(0, 6), usagePayload()}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			n, err := NewNormalizer(d)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, p := range tc.frames {
					if _, err := n.HandleReport(reportIDKeys, p); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
