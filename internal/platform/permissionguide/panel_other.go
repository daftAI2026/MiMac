//go:build !darwin

// [INPUT] Permission panel handoff requests.
// [OUTPUT] No system interaction outside macOS.
// [POS] Portable permission panel stubs.
package permissionguide

func YieldToSystemSettings() {}

func FinishSystemSettingsVisit() {}
