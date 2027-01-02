# Development verification and permission cleanup

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `build_dev.py`, `build_and_run.sh` and `package_preview.sh` build Go with `CGO_ENABLED=0`. `build_native_settings.sh` builds `libMiMacSysMic.dylib` for both supported architectures; `verify_app_bundle.py` requires and hashes it. The background verification run opens no microphone and starts no device monitor.
- `dev_launch_registration.py` validates the primary commit’s application identity through Git when launched from a linked checkout. It checks the selected cache bundle and Dev registrations before launch.
- [本机 MLX 资源](mlx_runtime.py)在原生 arm64 Dev 构建时核对已准备的解释器、依赖和权重。组包后再次核对全部文件，现场回执沿用同一清单。[资源测试](test_mlx_runtime.py)覆盖平台、缺件、修改、路径重定向及两档独立主模型与草稿配对。
- 可选的 OfflineDraft 与 0.6B 配对。构建与回执分别核对两份文件。 [解码检查](test_mlx_decoder.py)覆盖提议校验和后台抢占。
- [Dev 构建](build_dev.py)在选定工具链找不到 `actool` 时用已导出的 PNG 生成 ICNS。能编译分层图标时还要求包内有 `Assets.car`。只改临时 Dev 配置。
- [显示桥构建](build_siri_bridge.py)供[组包](build_voice_overlay.sh)与[帧契约](test_siri_frame.sh)共用。使用 SwiftPM 默认引擎和实际产物路径。独立命令行工具只向该构建暴露当前 SDK，链接留在包的构建缓存。Xcode 保持原开发者目录。用 `siri-required` 验证原生库和导出符号，避免可选模式跳过后误判。
- [Permission acceptance](permission_acceptance.py) drives the five-screen first-use flow (`--onboarding-devices keyboard|remote|dual`, `待授权 N 项` / `已授权 M/N` / `全部已授权`), defaults to verified Bluetooth and microphone Allow actions across first-use and General scopes, and requires both grant and cleanup receipts in full General acceptance. [Runner tests](test_permission_acceptance.py) and [frozen receipt tests](test_verify_app_bundle.py) cover these boundaries.
- [Hardware acceptance](README_acceptance.md) and [release builds](README_permissions.md) remain separate.

- [组包校验](verify_app_bundle.py)先检查所有扁平资源的文件名唯一性，再单独核对 [隐私说明](../PRIVACY.md) 的来源和摘要。许可索引只覆盖其余声明资源。[隐私资源测试](test_verify_privacy.py)覆盖缺失、改写、错误来源及重名。

- [音频会话检查器](inspect_audio_session_trace.py) 按输入设备、代次和按次区分键盘与旧日志。键盘两条边沿都带 `end_policy`，`prepared` 按同一会话附加 `mic_policy`、`mic_transport`。仅接受固定枚举，字段缺失或越界即拒绝。[回归](test_inspect_audio_session_trace.py)覆盖双设备同号按次。
- `inspect_audio_session_trace.py` validates optional worker, selection and prompt diagnostics as complete groups of fixed fields. The companion metrics must match the same terminal event and PCM receipt. `test_inspect_audio_session_trace.py` covers older rows and rejects unrecognized values.

- `OfflineVAD` 是开发构建的可选本地语音检测资源。与对应运行时一起验包，缺少时关闭 MLX 词条提示。
