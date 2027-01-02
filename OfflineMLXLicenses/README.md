# Offline MLX payload licenses and sources

This directory records the license texts and provenance for the Apple arm64
OfflineMLX, OfflineDraft, and OfflineVAD payload. `manifest.json` is the
canonical inventory: its `license_files` map fixes every bundled text by
SHA-256, and each entry links the license to the source version and payload
file hashes. Packaging stages the manifest and only the declared license
files. This README remains source documentation.

## Model weights

- **Qwen3-ASR-0.6B MLX 4-bit**: the local weight digest matches
  `model.safetensors` at MLX Community revision
  `313d850181767edf09f00a9c289becca70e58cd0`. That model card identifies
  Qwen/Qwen3-ASR-0.6B as the base and declares Apache-2.0.
- **Qwen3-ASR-0.6B DFlash draft**: the local weight digest matches the file
  recorded at both revision `75da55f3170c28ce70379b96921c1cf9a331d008` and
  revision `fbf0ce97e3b76d8cd9f3da1791a8872c3d4c3a45`. The earlier card did
  not declare a license. The later card declares Apache-2.0; the manifest
  records that later declaration and the identical file digest.
- **Silero VAD v6**: the local config identifies the source as
  `silero-vad` 6.2.1 from PyPI / `snakers4/silero-vad` via torch.hub. PyPI
  6.2.1 and repository tag v6.2.1 declare MIT. The local artifact is a
  safetensors conversion and its record does not identify the conversion
  input by an upstream file digest. The upstream maintainer's model-file
  answer in discussion #817 names v6.2.3; it is not used as a direct identity
  claim for this converted v6.2.1 payload.

## Runtime and included dependencies

The fixed runtime inventory is CPython 3.12.16, MLX 0.33.0, mlx-metal 0.33.0,
mlx-qwen3-asr 0.4.4, NumPy 2.6.0, and regex 2026.12.32. The corresponding
license texts were taken from the fixed runtime's `LICENSE.txt` and installed
distribution `License-File` paths. NumPy's primary and 15 additional declared
license files are preserved under `numpy/`. MLX and mlx-metal's license files
were byte-identical, so one copy is referenced by both entries.

The runtime interpreter came from the local uv-managed
`cpython-3.12.16-macos-aarch64-none` distribution. The CPython version and
license text are fixed here. Its local `BUILD` marker reads `20261026`, but
the standalone distribution archive digest and source build revision were not
recorded in the existing preparation notes. The runtime inventory does not
include mlx-qwen3-asr's optional Hub client or serving extras.

## Sources

- [Qwen3-ASR-0.6B MLX conversion, pinned revision](https://huggingface.co/mlx-community/Qwen3-ASR-0.6B-4bit/tree/313d850181767edf09f00a9c289becca70e58cd0)
- [Qwen3-ASR source model](https://huggingface.co/Qwen/Qwen3-ASR-0.6B)
- [DFlash draft model card](https://huggingface.co/wilsonzheng0327/Qwen3-ASR-0.6B-dflash)
- [Silero VAD 6.2.1 on PyPI](https://pypi.org/project/silero-vad/6.2.1/) · [tagged source and license](https://github.com/snakers4/silero-vad/tree/v6.2.1) · [maintainer answer about v6.2.3 model-file licensing](https://github.com/snakers4/silero-vad/discussions/817)
- [MLX 0.33.0](https://pypi.org/project/mlx/0.33.0/) · [mlx-metal 0.33.0](https://pypi.org/project/mlx-metal/0.33.0/)
- [mlx-qwen3-asr 0.4.4](https://pypi.org/project/mlx-qwen3-asr/0.4.4/) · [source repository](https://github.com/moona3k/mlx-qwen3-asr)
- [NumPy 2.6.0](https://pypi.org/project/numpy/2.6.0/) · [regex 2026.12.32](https://pypi.org/project/regex/2026.12.32/)
- [CPython 3.12.16](https://github.com/python/cpython/tree/v3.12.16)
