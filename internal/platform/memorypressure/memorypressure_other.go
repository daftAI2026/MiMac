//go:build !darwin

// [INPUT] No desktop memory-pressure event source on this target.
// [OUTPUT] A harmless no-op watcher for portable builds.
// [POS] Non-Darwin memory-pressure bridge fallback. Update CLAUDE.md when this changes.
package memorypressure

func Watch(func(Level)) (func(), error) { return func() {}, nil }
