# MiMac host

The host composes application windows, voice tools, and the product route adapters. The project map and platform boundaries are described in [AGENTS.md](../../AGENTS.md).

- `voice_tools.go` owns tool selection and settings state. The offline catalog group filter lasts for the current process.
- `local_asr_settings.go` renders the grouped local catalog, installation guidance, and the selected model's external service template.
- `local_asr_settings_test.go` covers group navigation and selection persistence.
- `local_asr.go` maps local discovery into tool state and prepares the loopback recognition route.

[PROTOCOL] Update the map and affected source headers when the settings or tool contracts change.
