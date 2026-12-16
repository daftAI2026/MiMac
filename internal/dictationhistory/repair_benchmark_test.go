package dictationhistory

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Model interrupted deletions: metadata is gone, but its parent directory remains.
func BenchmarkOpenPartialHistory(b *testing.B) {
	root := b.TempDir()
	seedSyntheticRows(b, root, "row", 1200, time.Unix(1700000000, 0), "sample")
	if _, err := Open(root, Options{}); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("partial-%d", i)), 0700); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Open(root, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
