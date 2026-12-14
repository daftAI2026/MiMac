# Local ASR adapter

- `catalog.go` defines model families, recommendation notes, pinned artifact metadata, optional exact-commit HTTPS file URLs, and setup hints for external loopback services. Models without a verified direct URL remain install-guide only.
- `manifest.go` merges the built-in catalog with local installations, resolves the saved ID, and verifies the selected assets. `download_url` is catalog metadata and is omitted from generated manifests. A newly listed ID preserves an existing import's contract unless its manifest declares the pinned catalog files.
- `download.go` validates recommended IDs and absolute roots, streams HTTPS files to per-download mode-0600 temporary files, verifies exact size and SHA-256 before installing without replacing an existing path, reports aggregate progress, and atomically creates a missing manifest while keeping existing manifests. Removal sends only the exact catalog manifest and hash-verified catalog assets to the platform trash, then clears a matching selection.
- `recognizer.go` runs the existing batch transcription contract after PCM drains.
- `localasr_test.go` covers catalog integrity, legacy IDs, merges, validation, and the loopback contract.
- `download_test.go` uses isolated HTTPS fixtures to cover download progress, cancellation and failure cleanup with retry, concurrent temporary-file ownership, existing import preservation, hash and size rejection, manifest readiness, supported URLs, and scoped removal of unchanged catalog assets.

[PROTOCOL] Keep file responsibilities and source headers aligned when the adapter contract changes.
