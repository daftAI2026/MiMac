package permissionguide

import (
	"testing"
	"time"
)

func TestDragRegistrationProofConsumeEnumeratesIdentityAndExpiry(t *testing.T) {
	prepared := time.Date(2026, 11, 23, 16, 30, 0, 0, time.UTC)
	offsets := []time.Duration{-time.Nanosecond, 0, time.Nanosecond, 30*time.Second - time.Nanosecond, 30 * time.Second, 30*time.Second + time.Nanosecond}
	proofServices := []RegistrationService{ListenRegistration, AccessibilityRegistration, "unsupported"}
	requestServices := []RegistrationService{ListenRegistration, AccessibilityRegistration, "unsupported"}
	proofPaths := []string{"/Applications/MiMac Dev.app", ""}
	requestPaths := []string{"/Applications/MiMac Dev.app", "/Applications/Other.app", ""}
	proofBundleIDs := []string{"dev.mimac.app.dev", ""}
	accesses := []RegistrationAccess{RegistrationAccessDenied, RegistrationAccessGranted, RegistrationAccessUnknown, 255}

	for _, proofService := range proofServices {
		for _, requestService := range requestServices {
			for _, proofPath := range proofPaths {
				for _, requestPath := range requestPaths {
					for _, bundleID := range proofBundleIDs {
						for _, access := range accesses {
							for _, offset := range offsets {
								proof := &DragRegistrationProof{
									bundlePath: proofPath, bundleID: bundleID, service: proofService,
									staleCodeHash: "old", currentCodeHash: "current", preparedAt: prepared,
								}
								now := prepared.Add(offset)
								want := proofPath != "" && bundleID != "" &&
									(proofService == ListenRegistration || proofService == AccessibilityRegistration) &&
									proofService == requestService && requestPath == proofPath &&
									access == RegistrationAccessDenied && offset >= 0 && offset < 30*time.Second
								got := proof.consume(now, requestPath, requestService, access)
								if got != want || !proof.consumed.Load() || proof.Valid(now) || proof.consume(now, requestPath, requestService, access) {
									t.Fatalf("proof/service/path/access/age=%q/%q/%q/%d/%v got=%t want=%t consumed=%t", proofService, requestService, requestPath, access, offset, got, want, proof.consumed.Load())
								}
							}
						}
					}
				}
			}
		}
	}
}
