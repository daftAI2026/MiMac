//go:build !darwin && !linux

// [INPUT] Model file stat metadata.
// [OUTPUT] An unavailable status-change time.
// [POS] Disables digest reuse on platforms without a status-change time. Update CLAUDE.md when this changes.
package localasr

import (
	"os"
	"time"
)

func modelFileChangeTime(os.FileInfo) time.Time { return time.Time{} }
