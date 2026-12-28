// [INPUT] Optional host and per-client policy providers.
// [OUTPUT] Live, intersected permissions and safe adapter errors.
// [POS] Shared adapter policy entry point. See CLAUDE.md.
package privacy

import (
	"errors"
	"sync/atomic"
)

var hostPolicy atomic.Pointer[func() EgressPolicy]

// SetDefaultPolicy installs a concurrency-safe provider for existing and new
// clients. Passing nil restores legacy behavior for unconfigured clients.
func SetDefaultPolicy(provider func() EgressPolicy) {
	if provider == nil {
		hostPolicy.Store(nil)
		return
	}
	hostPolicy.Store(&provider)
}

// CurrentPolicy lets a client narrow, never widen, host permissions.
// The compatibility fallback applies only to the previously ungated routes.
func CurrentPolicy(provider func() EgressPolicy) EgressPolicy {
	host := hostPolicy.Load()
	if host == nil {
		if provider != nil {
			p := provider()
			if p.PostStopScope != nil {
				return EgressPolicy{}
			}
			return p
		}
		return EgressPolicy{AllowCloudASR: true, AllowCloudGlossaryHint: true, AllowCloudTextPolish: true, AllowCatalogProbe: true}
	}
	p := (*host)()
	if provider != nil {
		q := provider()
		p.StrictLocalOnly = p.StrictLocalOnly || q.StrictLocalOnly
		p.AllowCloudASR = p.AllowCloudASR && q.AllowCloudASR
		p.AllowCloudGlossaryHint = p.AllowCloudGlossaryHint && q.AllowCloudGlossaryHint
		// Scoped clients require a live match even when another host allows
		// unscoped clients. Never export the host capability in a snapshot.
		if q.PostStopScope != nil {
			p.AllowCloudTextPolish = p.PostStopScope == q.PostStopScope && q.AllowCloudTextPolish
		} else {
			p.AllowCloudTextPolish = p.AllowCloudTextPolish && q.AllowCloudTextPolish
		}
		p.AllowCatalogProbe = p.AllowCatalogProbe && q.AllowCatalogProbe
		p.AllowModelDownload = p.AllowModelDownload && q.AllowModelDownload
	}
	p.PostStopScope = nil
	return p
}

// Denial strips transport wrappers that could contain endpoint details.
func Denial(err error) error {
	for _, denied := range []error{ErrLocalOnlyBlocked, ErrEgressDenied, ErrInvalidGrant} {
		if errors.Is(err, denied) {
			return denied
		}
	}
	return nil
}
