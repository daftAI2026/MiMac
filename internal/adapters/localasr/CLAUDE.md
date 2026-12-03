# Local ASR adapter

- `catalog.go` defines model groups, pinned artifact metadata, and setup hints for external loopback services.
- `manifest.go` merges recommendations with local installations, resolves the saved ID, and verifies the selected assets.
- `recognizer.go` runs the existing batch transcription contract after PCM drains.
- `localasr_test.go` covers catalog integrity, legacy IDs, merges, validation, and the loopback contract.

[PROTOCOL] Keep file responsibilities and source headers aligned when the adapter contract changes.
