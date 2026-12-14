# Memory pressure bridge

- `memorypressure_darwin.go` uses a libSystem dispatch source for WARN and CRITICAL events. It invokes the supplied route-owned callback synchronously and its stop function waits for any in-flight callback to finish.
- `memorypressure_other.go` is a portable no-op. Power and lock notifications stay on MyGo's existing `Power.OnSuspend` and `Power.OnLockScreen` listeners in `cmd/mimac/power.go`.
- The local ASR route owns the watcher and synchronously stops it before closing its runtime and device owner. The bridge does not access UI or create a worker.

[PROTOCOL] Keep the native callback and cancellation lifetime aligned with the owner that receives pressure events.
