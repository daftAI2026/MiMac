# Development verification and permission cleanup

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `build_dev.py`, `build_and_run.sh` and `package_preview.sh` build Go with `CGO_ENABLED=0`. `build_native_settings.sh` builds `libMiMacSysMic.dylib` for both supported architectures; `verify_app_bundle.py` requires and hashes it. The background verification run opens no microphone and starts no device monitor.
- `dev_launch_registration.py` validates the primary commit’s application identity through Git when launched from a linked checkout. It checks the selected cache bundle and Dev registrations before launch.
- [Permission acceptance](permission_acceptance.py) drives the five-screen first-use flow (`--onboarding-devices keyboard|remote|dual`, `待授权 N 项` / `已授权 M/N` / `全部已授权`), defaults to verified Bluetooth and microphone Allow actions across first-use and General scopes, and requires both grant and cleanup receipts in full General acceptance. [Runner tests](test_permission_acceptance.py) and [frozen receipt tests](test_verify_app_bundle.py) cover these boundaries.
- [Hardware acceptance](README_acceptance.md) and [release builds](README_permissions.md) remain separate.

- [组包校验](verify_app_bundle.py)先检查所有扁平资源的文件名唯一性，再单独核对 [隐私说明](../PRIVACY.md) 的来源和摘要。许可索引只覆盖其余声明资源。[隐私资源测试](test_verify_privacy.py)覆盖缺失、改写、错误来源及重名。

- [音频会话检查器](inspect_audio_session_trace.py) 按输入设备、代次和按次区分键盘与旧日志。键盘两条边沿都带 `end_policy`，`prepared` 按同一会话附加 `mic_policy`、`mic_transport`。仅接受固定枚举，字段缺失或越界即拒绝。[回归](test_inspect_audio_session_trace.py)覆盖双设备同号按次。
- `inspect_audio_session_trace.py` validates optional worker, selection and prompt diagnostics as complete groups of fixed fields. The companion metrics must match the same terminal event and PCM receipt. `test_inspect_audio_session_trace.py` covers older rows and rejects unrecognized values.
