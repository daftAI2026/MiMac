// [INPUT] Existing cloud speech, destination-approved glossary and probe routes.
// [OUTPUT] Host-wide egress ceiling installed before application startup.
// [POS] Main composition root policy. See CLAUDE.md.
package main

import "mimac.local/mimac/internal/privacy"

// installHostEgressPolicy replaces the compatibility fallback for production
// clients. Existing cloud speech and user-triggered connection probes remain
// available; unscoped polish and shared downloads remain denied. Only the
// verified packaged language plugin receives the private post-stop capability. The current local ASR
// downloader has a separate explicit action path and does not use this policy.
// Glossary purpose permission is only a ceiling: vocabularyCloud filters every
// term against the current approved destination.
func installHostEgressPolicy() *privacy.PostStopScope {
	scope := new(privacy.PostStopScope)
	privacy.SetDefaultPolicy(func() privacy.EgressPolicy {
		return privacy.EgressPolicy{
			PostStopScope:          scope,
			AllowCloudASR:          true,
			AllowCloudGlossaryHint: true,
			AllowCatalogProbe:      true,
		}
	})
	return scope
}
