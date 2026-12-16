//go:build darwin && mimac_direct_matrix

package main

import "fmt"

// Keep diagnostics safe to archive even on a failed password-field case.
func matrixEvents(result fixtureResult) string {
	w := result.Web
	return fmt.Sprintf("keys=%s modifiers=%s repeats=%s composing=%s shortcuts=%s pastes=%s beforeinput=%s input=%s",
		w["keyCount"], w["modifiers"], w["repeats"], w["composing"], w["pasteShortcuts"], w["pasteCount"], w["beforeInputs"], w["inputs"])
}
