# hanfold

- `Simplified` is a best-effort platform helper for Traditional to Simplified
  Chinese normalization. Unsupported platforms and any native conversion
  failure return the original input.
- On Darwin, use the system CoreFoundation transform through `purego`; do not
  add a third-party dictionary or package dependency.
- Conversion is batched across the complete input. Preserve its rune count and
  each line break at the same rune position, or return the original input.
- Keep native calls safe for concurrent use and release each created
  CoreFoundation object before returning.
