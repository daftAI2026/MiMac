// [INPUT] Validated HTTPS or explicitly local HTTP request, context grant, live policy and an optional request ownership check.
// [OUTPUT] One checked handoff to the base transport or a counted refusal.
// [POS] Last policy check before HTTP transport. See CLAUDE.md.
package privacy

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
)

// GuardedTransport must be configured before first use and never copied.
// Policy must be safe for concurrent reads. Base owns TLS and destination
// validation. Missing configuration fails closed.
type GuardedTransport struct {
	Base    http.RoundTripper
	Policy  func() EgressPolicy
	Purpose EgressPurpose
	Phase   EgressPhase
	// BeforeForward may further restrict an admitted request, for example
	// when a caller no longer owns it. It must be concurrent and nonblocking.
	BeforeForward func(context.Context) error
	// Only enable with a direct dialer that also checks the resolved peer.
	AllowLoopbackHTTP  bool
	blocked, forwarded atomic.Uint64
}

func (t *GuardedTransport) Blocked() uint64   { return t.blocked.Load() }
func (t *GuardedTransport) Forwarded() uint64 { return t.forwarded.Load() }

// Send issues a fresh grant for an adapter-validated request. A rejected
// admission and a revoked grant each count as one blocked request.
// The grant binds glossary permission to this payload, including at redemption.
func (t *GuardedTransport) Send(r *http.Request, glossaryHint bool) (*http.Response, error) {
	if r == nil || r.URL == nil || t.Policy == nil || t.Base == nil {
		return t.reject(r, ErrInvalidGrant)
	}
	p := t.Policy()
	grant, err := Authorize(p, t.Purpose, t.Phase, r.URL.Host)
	if err == nil && glossaryHint {
		err = p.Check(PurposeCloudGlossaryHint, t.Phase)
		grant.glossaryHint = true
	}
	if err != nil {
		return t.reject(r, err)
	}
	return t.RoundTrip(r.WithContext(WithEgressGrant(r.Context(), grant)))
}

func (t *GuardedTransport) reject(r *http.Request, err error) (*http.Response, error) {
	t.blocked.Add(1)
	if r != nil && r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, err
}

func (t *GuardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.consume(r); err != nil {
		return t.reject(r, err)
	}
	if t.BeforeForward != nil {
		if err := t.BeforeForward(r.Context()); err != nil {
			return t.reject(r, err)
		}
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
	p := t.Policy()
	if err := p.Check(t.Purpose, t.Phase); err != nil {
		return err
	}
	if g.glossaryHint {
		if err := p.Check(PurposeCloudGlossaryHint, t.Phase); err != nil {
			return err
		}
	}
	if !valid || g.purpose != t.Purpose || g.phase != t.Phase || !t.validScheme(r) ||
		r.URL.Host != g.host || (r.Host != "" && r.Host != g.host) || r.URL.User != nil ||
		r.URL.Opaque != "" || r.Response != nil || r.Method == http.MethodConnect {
		return ErrInvalidGrant
	}
	return r.Context().Err()
}

func (t *GuardedTransport) validScheme(r *http.Request) bool {
	if r.URL.Scheme == "https" {
		return true
	}
	if !t.AllowLoopbackHTTP || r.URL.Scheme != "http" {
		return false
	}
	host := r.URL.Hostname()
	ip, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || (err == nil && ip.Unmap().IsLoopback())
}
