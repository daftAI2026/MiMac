# Microphone startup calibration

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

`main.go` is an opt-in diagnostic for an already authorized macOS recording environment. Run only during an exclusive hardware handoff. Use an external acoustic reference for the first-word comparison. The command emits timing JSON and discards PCM. Omit `-uid` for automatic selection with Bluetooth fallback.

```sh
GOWORK=off CGO_ENABLED=0 go run ./cmd/sysmic-calibrate -capture -pairs 20 -idle 10s -uid "$MIC_UID"
```

Build the native resources with `script/build_native_settings.sh` before running the command from a source checkout. The command uses the same purego bridge as the app and still requires an already authorized microphone environment.

Cold means a new queue after the specified idle interval. Hot means immediate reopen after synchronous disposal. The hardware may still be warm if another client is using it. Preparation is timed separately. The timing check assumes preparation has completed before the 100 ms hold threshold. Both cold p95 values must fit the remaining 50 ms and all cold trials must succeed. A nonzero sample can be background noise. Confirm acoustic onset, first-word retention and system microphone release separately. `all_queues_released` covers owned queue disposal. `main_test.go` exercises only the summary calculation.
