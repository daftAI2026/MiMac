# Development verification

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

- `build_dev.py` enables CGo for the isolated Dev build. The background verification run opens no microphone and starts no device monitor.
- `dev_launch_registration.py` validates the primary commit’s application identity through Git when launched from a linked checkout. It checks the selected cache bundle and Dev registrations before launch.
- [Hardware acceptance](README_acceptance.md) and [release builds](README_permissions.md) remain separate.
