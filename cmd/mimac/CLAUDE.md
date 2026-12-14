# MiMac host

The host composes application windows, voice tools, and the product route adapters. The project map and platform boundaries are described in [AGENTS.md](../../AGENTS.md).

- `model_transfer.go` owns cancellable per-model tasks and offline catalog refresh. Cards and modals share progress. The host cancels transfers on quit.
- `plugin_actions_test.go` covers single-control voice card state transitions, Apple/local download cancellation, IME enhancement visibility, and removal protection.
- `voice_tools.go` owns tool selection and settings state. The offline model-series selector inside detailed settings lasts for the current process.
- `settings_mapping.go` presents each configured cloud provider and ready offline model as a concrete mapping choice, then calls the existing cloud/local/plugin selectors for route retirement and input-source handoff. The selected button label and `dictation_history.go` press snapshot use the provider or recognizer name active at that press.
- `historyRow` recovers an older aggregate cloud/local tool label only from a provider receipt with matching recognizer provenance. Fallback and manual recognizers remain secondary transcript sources and never replace the original target label.
- `settings_routes.go` routes menu/shortcut settings and about commands into the single workspace window (`pageGeneral`, `pageAbout`).
- `host_identity.go` keeps the exact Catalog Dev name and identifier paired and denies device access in that UI-only build.
- `design.go` provides shared appearance tokens, `settingsGroup`, and `settingsListGroup` (automatic hairline `sectionLine` separators between non-nil grouped form rows).
- `settings_modal.go` provides the centered in-window `ui.DialogBase` overlay with a brand-mark header, independently scrolling body, fixed error/action footer, and design-token sizing for plugin and device modals. The modal header does not add a second top separator above a settings group.
- `settings_plugins_catalog.go` and `settings_plugin_cards.go` render the two-column compact plugin catalog (devices, cloud providers, local recognition models, Apple, and voice input methods). The catalog uses 32pt between groups, 16pt between cards, and a readiness checkmark distinct from the unique Current engine label; `settings_plugins_offline_modal.go` owns per-model modal configuration.
- `local_asr_settings.go` keeps the shared offline model selection persistence helper (`setLocalASRModel`) and catalog helpers.
- `local_asr_settings_test.go` covers true installed/manifest state for all 12 recommendations, sorting, group navigation and selection persistence.
- `speech_providers.go`, `openai_speech_settings.go`, and `settings_modal.go` own official provider links, neutral modal links, and default-hidden API credential controls. Cloud modal titles use the provider name only.
- `settings_provider_icons_test.go` verifies chromatic provider SVG rendering and brand reuse in catalog and modal headers; provider artwork stays in `Assets/Providers` and is embedded by `embed.go`.
- `settings_plugins_offline_modal.go` uses managed manifests for built-in model downloads and preserves raw imported manifests for custom models; built-in model details do not ask the user to start an external service.
- `local_asr.go` maps local discovery into tool state and gives the existing ATVV recognition route ownership of the managed worker and imported loopback fallback. Warmup starts only when the selected route starts under the current device reservation. The live connection exposes idle-only reclamation to the existing MyGo suspend/lock callbacks; route close remains the synchronous worker and device ownership barrier.
- `power.go` keeps the MyGo suspend/resume/lock/unlock subscriptions. Entering suspend or lock synchronously reclaims an idle local model before the existing session abort and device stop sequence. WARN/CRITICAL memory events use the route-owned `internal/platform/memorypressure` bridge.
- `settings_mapping_icons.go` reuses catalog marks and cached app icons for the native voice menu, with system symbols for targets without brand artwork.

[PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
