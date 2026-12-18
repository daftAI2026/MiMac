package voicetools

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

// Vary each metadata field on the same inode, then repeat on another inode.
// The two names of each hard link must compare equal for a given version.
func TestSameFileVersionGeneratedMetadataMatrix(t *testing.T) {
	root := t.TempDir()
	var observations []os.FileInfo
	for _, name := range []string{"a", "b"} {
		path := filepath.Join(root, name)
		testutil.NoError(t, os.WriteFile(path, nil, 0600))
		testutil.NoError(t, os.Link(path, path+".link"))
		for bits := range 8 {
			stamp := time.Unix(1_700_000_000+int64(bits&1), 0)
			testutil.NoError(t, os.Truncate(path, int64(bits>>1&1)))
			testutil.NoError(t, os.Chmod(path, 0600|os.FileMode(bits>>2)*0040))
			testutil.NoError(t, os.Chtimes(path, stamp, stamp))
			for _, alias := range []string{path, path + ".link"} {
				info, err := os.Stat(alias)
				testutil.NoError(t, err)
				observations = append(observations, info)
			}
		}
	}
	for i, left := range observations {
		for j, right := range observations {
			if SameFileVersion(left, right) != (i/2 == j/2) {
				t.Fatalf("file versions %d and %d", i, j)
			}
		}
	}
}
