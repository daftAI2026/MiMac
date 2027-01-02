//go:build !darwin

// [INPUT] Non-macOS build.
// [OUTPUT] No MLX runtime.
// [POS] Local ASR worker startup.
package localasr

func mlxPhysicalMemory() uint64 { return 0 }

func mlxHostSupported() bool { return false }
