# MiMac host

The host composes application windows, voice tools, and the product route adapters. The project map and platform boundaries are described in [AGENTS.md](../../AGENTS.md).

- `voice_tools.go` owns tool selection and settings state. The offline catalog group filter lasts for the current process.
- `settings_routes.go` routes menu/shortcut settings and about commands into the single workspace window (`pageGeneral`, `pageAbout`).
- `settings_modal.go` provides the centered in-window `ui.DialogBase` overlay with a brand-mark header, independently scrolling body, fixed error/action footer, and design-token sizing for plugin and device modals.
- `settings_plugins_catalog.go` and `settings_plugin_cards.go` render the two-column compact plugin catalog (devices, cloud providers, local recognition models, Apple, and external tools); `settings_plugins_offline_modal.go` owns per-model modal configuration.
- `local_asr_settings.go` keeps the shared offline model selection persistence helper (`setLocalASRModel`) and catalog helpers.
- `local_asr_settings_test.go` covers group navigation and selection persistence.
- `local_asr.go` maps local discovery into tool state and prepares the loopback recognition route.

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
