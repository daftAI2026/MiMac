# Offline ASR workers

- `worker.cpp` serves one Whisper or Sherpa model at a time. It accepts framed 16 kHz mono PCM16 over stdin and emits a transcript or an error over stdout. Whisper uses Metal on Apple Silicon. The quantized Sherpa catalog uses the ONNX Runtime CPU provider.
- `speech-host-watchdog.patch` adds parent-exit handling to the pinned Qwen worker before model loading. It preserves the upstream JSON Lines protocol.
- `CMakeLists.txt` links the generic worker to a static Whisper/ggml build and the pinned Sherpa C API. The runtime folder contains the two executables, their transitive dylibs, and notices.
- `script/build_offline_asr.py` owns source and asset pins and stages a bundle for each target architecture. `script/verify_app_bundle.py` verifies bundled code and records hashes after signing.
- Go owns request cancellation, idle expiration and wait. The workers detect an unexpected host exit so native allocations have a process lifetime even during loading or inference.

[PROTOCOL] Keep the worker flags, wire format and packaging paths aligned with `internal/adapters/localasr/worker.go`.
