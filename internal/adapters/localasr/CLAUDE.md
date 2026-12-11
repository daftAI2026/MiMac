# Local ASR adapter

- `catalog.go` defines model families, recommendation notes, pinned artifact metadata, and setup hints for external loopback services.
- `manifest.go` merges the built-in catalog with local installations, resolves the saved ID, and verifies the selected assets. A newly listed ID preserves an existing import's contract unless its manifest declares the pinned catalog files.
- `recognizer.go` runs the existing batch transcription contract after PCM drains.
- `localasr_test.go` covers catalog integrity, legacy IDs, merges, validation, and the loopback contract.

[PROTOCOL] Keep file responsibilities and source headers aligned when the adapter contract changes.
