# Local ASR adapter

- `catalog.go` defines model families, the pinned HTTPS artifacts and the managed manifest for each recommendation. External service templates remain available for manual imports.
- `manifest.go` merges the catalog with local installations, resolves the saved ID, and verifies selected assets. Exact manifests written by the old downloader resolve to the managed worker. Custom `local_http` manifests continue to use their configured service.
- `download.go` validates recommended IDs and absolute roots, streams HTTPS files to per-download mode-0600 temporary files, verifies exact size and SHA-256 before installing without replacing an existing path, reports aggregate progress, and atomically creates a missing manifest while keeping existing manifests. Removal sends only the exact catalog manifest and hash-verified catalog assets to the platform trash, then clears a matching selection.
- `recognizer.go` shares the bounded batch sink between route-owned workers and imported loopback plugins.
- `worker.go` dispatches the catalog's pinned file types to bundled native inference processes over private pipes. The route starts a worker for the first nonempty drain, keeps it briefly warm, and reaps it on cancellation, failure, idle timeout or route close.
- `worker_test.go` covers all catalog dispatches and the subprocess lifecycle, including reaping after cancellation and reusing a warm worker.
- `localasr_test.go` covers catalog integrity, legacy IDs, merges, validation, and the loopback contract.
- `download_test.go` uses isolated HTTPS fixtures to cover download progress, cancellation and failure cleanup with retry, concurrent temporary-file ownership, existing import preservation, hash and size rejection, manifest readiness, supported URLs, and scoped removal of unchanged catalog assets.

[PROTOCOL] Keep file responsibilities and source headers aligned when the adapter contract changes.
