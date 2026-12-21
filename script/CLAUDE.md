# Development verification

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `build_dev.py`, `build_and_run.sh` and `package_preview.sh` build Go with `CGO_ENABLED=0`. `build_native_settings.sh` builds `libMiMacSysMic.dylib` for both supported architectures; `verify_app_bundle.py` requires and hashes it. The background verification run opens no microphone and starts no device monitor.
- `dev_launch_registration.py` validates the primary commit’s application identity through Git when launched from a linked checkout. It checks the selected cache bundle and Dev registrations before launch.
- [Hardware acceptance](README_acceptance.md) and [release builds](README_permissions.md) remain separate.

- [组包校验](verify_app_bundle.py)先检查所有扁平资源的文件名唯一性，再单独核对 [隐私说明](../PRIVACY.md) 的来源和摘要。许可索引只覆盖其余声明资源。[隐私资源测试](test_verify_privacy.py)覆盖缺失、改写、错误来源及重名。
