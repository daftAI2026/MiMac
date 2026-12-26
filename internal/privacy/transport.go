// [INPUT] Purpose-specific HTTPS request, context grant and live policy reader.
// [OUTPUT] One checked handoff to the base transport or a counted refusal.
// [POS] Last policy check before HTTP transport. See CLAUDE.md.
package privacy

import (
	"net/http"
	"sync/atomic"
)

// GuardedTransport must be configured before first use and never copied.
// Policy must be safe for concurrent reads. Base owns TLS and destination
// validation. Missing configuration fails closed.
type GuardedTransport struct {
	Base               http.RoundTripper
	Policy             func() EgressPolicy
	Purpose            EgressPurpose
	Phase              EgressPhase
	blocked, forwarded atomic.Uint64
}

func (t *GuardedTransport) Blocked() uint64   { return t.blocked.Load() }
func (t *GuardedTransport) Forwarded() uint64 { return t.forwarded.Load() }

func (t *GuardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.consume(r); err != nil {
		t.blocked.Add(1)
		if r != nil && r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	t.forwarded.Add(1)
	return t.Base.RoundTrip(r)
}

func (t *GuardedTransport) consume(r *http.Request) error {
	if r == nil || r.URL == nil || t.Policy == nil || t.Base == nil {
		return ErrInvalidGrant
	}
	g, _ := r.Context().Value(grantKey{}).(EgressGrant)
	valid := g.spent != nil && g.spent.CompareAndSwap(false, true)
	if err := t.Policy().check(t.Purpose, t.Phase); err != nil {
		return err
	}
	if !valid || g.purpose != t.Purpose || g.phase != t.Phase || r.URL.Scheme != "https" ||
		r.URL.Host != g.host || (r.Host != "" && r.Host != g.host) || r.URL.User != nil ||
		r.URL.Opaque != "" || r.Response != nil || r.Method == http.MethodConnect {
		return ErrInvalidGrant
	}
	return r.Context().Err()
}
