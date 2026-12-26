//go:build !darwin

// [INPUT] Platforms without the macOS memory query.
// [OUTPUT] Unknown physical memory.
// [POS] Offline catalog fallback.
package main

func physicalMemoryBytes() (uint64, error) { return 0, nil }
