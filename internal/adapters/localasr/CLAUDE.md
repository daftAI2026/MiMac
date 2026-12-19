# Local ASR adapter

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `catalog.go` defines model families, the pinned HTTPS artifacts and the managed manifest for each recommendation. External service templates remain available for manual imports.
- `manifest.go` merges the catalog with local installations, resolves the saved ID, and verifies selected assets. Exact manifests written by the old downloader resolve to the managed worker. Custom `local_http` manifests continue to use their configured service. `Plugin.IsManaged` exposes this same decision to the host for display and recorded selection checks without starting a worker.
- `download.go` validates recommended IDs and absolute roots, streams HTTPS files to per-download mode-0600 temporary files, verifies exact size and SHA-256 before installing without replacing an existing path, reports aggregate progress, and atomically creates a missing manifest while keeping existing manifests. Removal sends only the exact catalog manifest and hash-verified catalog assets to the platform trash, then clears a matching selection.
- `InspectModel` validates a specific model without changing the saved choice. `OpenVerified` checks its manifest again after admission. Runtime Close joins startup activity release outside the lock.
- `recognizer.go` shares the bounded batch sink between configuration-owned workers and imported loopback plugins.
- `worker.go` dispatches the catalog's pinned file types to bundled native inference processes over private pipes. The host can start one asynchronous load when selected and joins it on press. Qwen background loads use the upstream warmup; a new load started by a press keeps `--no-warmup`. A ready worker stays available for ten minutes, then configuration retirement, pressure, cancellation or idle timeout reaps it synchronously.
- `Runtime` receives `KeepRunning` as a host dependency. `Warm` starts or joins the configuration-owned load and returns when it is ready; the host invokes it asynchronously after selecting the live route. Startup activity ends after ready; inference activity covers only the recognition request, not PCM buffering. `ReclaimIdle` preserves a press in progress.
- `worker_test.go` covers all catalog dispatches and the subprocess lifecycle, including shared background startup, cancellation, pressure, crash recovery, idle reclamation, activity release and reuse of a warm worker.
- `manifest_test.go` covers canonical-path and file-identity cache invalidation, ctime changes, and canceled hashes.
- `localasr_test.go` covers catalog integrity, legacy IDs, merges, validation, and the loopback contract.
- `download_test.go` uses isolated HTTPS fixtures to cover download progress, cancellation and failure cleanup with retry, concurrent temporary-file ownership, existing import preservation, hash and size rejection, manifest readiness, supported URLs, and scoped removal of unchanged catalog assets.

[PROTOCOL] Keep file responsibilities and source headers aligned when the adapter contract changes.
