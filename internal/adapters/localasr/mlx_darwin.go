// [INPUT] macOS product version, independent of the deployment target of the app.
// [OUTPUT] Compatibility with the embedded arm64 MLX libraries.
// [POS] Local ASR worker startup.
package localasr

import (
	"golang.org/x/sys/unix"
	"syscall"
)

func mlxPhysicalMemory() uint64 {
	n, _ := unix.SysctlUint64("hw.memsize")
	return n
}

func mlxHostSupported() bool {
	version, err := syscall.Sysctl("kern.osproductversion")
	return err == nil && mlxSystemVersionSupported(version)
}
