// [INPUT] Read-only physical memory size in bytes.
// [OUTPUT] One advisory memory tier for the offline catalog.
// [POS] Background system query for the voice tools view.
package main

import "golang.org/x/sys/unix"

func physicalMemoryBytes() (uint64, error) {
	return unix.SysctlUint64("hw.memsize")
}
