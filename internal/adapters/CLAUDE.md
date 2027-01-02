# Audio adapters

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

The [host](../../cmd/mimac/CLAUDE.md) selects a source and a destination for one Core token. [ATVV](xiaomi/atvv/device.go) owns remote subscription and stream numbering. [System microphone](sysmic/CLAUDE.md) owns HAL selection and the input queue. Both feed the [session runtime](../audiosession/CLAUDE.md). [Local recognition](localasr/CLAUDE.md), [streaming](volcasr/stream.go) and [batch speech](openaispeech/config.go) retain their own transport and finalization rules.

[Keyboard](keyboard/CLAUDE.md) observes a single configured logical trigger. Its inventory is display-only. The host confirms gestures and pins a microphone UID before the shared session runtime takes ownership.

[Qwen live ASR](qwenlive/protocol.go) shares one WebSocket lifetime across streaming PCM and JSON sessions. The host owns endpoint-scoped credentials and per-word grants. The adapter closes on cancellation and waits for the terminal event before publishing final text.
