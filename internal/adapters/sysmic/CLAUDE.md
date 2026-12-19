# System microphone

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `queue_darwin.m` enumerates input channels with HAL. Automatic selection prefers a built-in input, then wired or USB. Bluetooth requires its exact UID. Unknown, aggregate and virtual endpoints fail closed. Preparation checks existing permission, pins the UID, reads it and the stream format back, then queues three empty 20 ms buffers. Only Start runs the queue.
- `queue.h` and `queue_darwin.go` bridge callbacks by handle. A failed Prepare can return a partial owner. Dispose synchronously outside the callback before deleting the handle. Retry a failed disposal on the same owner. The [non-CGo build](unavailable.go) rejects the source.
- `capture.go` accepts 16 kHz mono PCM16 LE. The three-second ring covers the interval between the two-second Runtime FIFO and the five-second streaming handshake. Overflow fails the session. Start checks cancellation and release. Claim transfers close responsibility once. Discard closes an unclaimed candidate. Stop keeps timestamped samples up to release and Read drains them before EOF. Cancel drops queued samples. A watchdog checks input identity, format and callback progress.
- `capture_test.go` uses synthetic callbacks only. [Host tests](../../../cmd/mimac/sysmic_direct_test.go) exercise real session admission and loopback recognizers. See the [calibration entry](../../../cmd/sysmic-calibrate/CLAUDE.md) for separately authorized hardware work.
