// [INPUT] Existing cloud speech, destination-approved glossary and probe routes.
// [OUTPUT] Host-wide egress ceiling installed before application startup.
// [POS] Main composition root policy. See CLAUDE.md.
package main

import "mimac.local/mimac/internal/privacy"

// installHostEgressPolicy replaces the compatibility fallback for production
// clients. Existing cloud speech and user-triggered connection probes remain
// available; cloud text polish and the shared model-download purpose stay
// denied until their own host authorization paths exist. The current local ASR
// downloader has a separate explicit action path and does not use this policy.
// Glossary purpose permission is only a ceiling: vocabularyCloud filters every
// term against the current approved destination.
func installHostEgressPolicy() {
	privacy.SetDefaultPolicy(func() privacy.EgressPolicy {
		return privacy.EgressPolicy{
			AllowCloudASR:          true,
			AllowCloudGlossaryHint: true,
			AllowCatalogProbe:      true,
		}
	})
}
