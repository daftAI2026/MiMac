// [INPUT] Model file stat metadata.
// [OUTPUT] Filesystem status-change time.
// [POS] Model digest cache identity. Update CLAUDE.md when this changes.
package localasr

import (
	"os"
	"syscall"
	"time"
)

func modelFileChangeTime(info os.FileInfo) time.Time {
	stat := info.Sys().(*syscall.Stat_t)
	return time.Unix(int64(stat.Ctimespec.Sec), int64(stat.Ctimespec.Nsec))
}
