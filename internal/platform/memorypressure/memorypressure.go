// [INPUT] System memory-pressure warning and critical events.
// [OUTPUT] Synchronous pressure callbacks with an explicit stop function.
// [POS] Thin host notification bridge for route-owned model reclamation. Update CLAUDE.md when this changes.
package memorypressure

// Level describes the memory pressure severity reported by the system.
type Level uint8

const (
	Warning Level = iota + 1
	Critical
)
