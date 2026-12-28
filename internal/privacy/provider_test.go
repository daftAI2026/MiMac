// [INPUT] Synthetic policy snapshots and local test requests.
// [OUTPUT] Live host restrictions, grant revocation and loopback checks.
// [POS] Adapter policy integration tests. See CLAUDE.md.
package privacy

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestCurrentPolicy(t *testing.T) {
	t.Cleanup(func() { SetDefaultPolicy(nil) })
	legacy := EgressPolicy{AllowCloudASR: true, AllowCatalogProbe: true, AllowCloudTextPolish: true, AllowCloudGlossaryHint: true}
	if CurrentPolicy(nil) != legacy {
		t.Fatal("legacy routes changed")
	}
	client := func() EgressPolicy {
		return EgressPolicy{AllowCloudASR: true, AllowCloudGlossaryHint: true, AllowCloudTextPolish: true}
	}
	if CurrentPolicy(client) != client() {
		t.Fatal("client policy ignored")
	}
	host := EgressPolicy{AllowCloudASR: true, AllowCatalogProbe: true, AllowModelDownload: true}
	SetDefaultPolicy(func() EgressPolicy { return host })
	if CurrentPolicy(nil) != host || CurrentPolicy(client) != (EgressPolicy{AllowCloudASR: true}) {
		t.Fatal("permissions widened")
	}
	host.StrictLocalOnly = true
	if !CurrentPolicy(client).StrictLocalOnly {
		t.Fatal("client bypassed strict mode")
	}
	if Denial(fmt.Errorf("details: %w", ErrLocalOnlyBlocked)) != ErrLocalOnlyBlocked || Denial(errors.New("other")) != nil {
		t.Fatal("unsafe denial mapping")
	}
}

func TestGuardedSend(t *testing.T) {
	tr, r, hits := testTransport(t)
	tr.Phase, tr.Purpose = PhasePostStop, PurposeCloudASR
	all := EgressPolicy{AllowCloudASR: true, AllowCloudGlossaryHint: true}
	check := func(req *http.Request, want error) {
		t.Helper()
		if _, err := tr.Send(req, true); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	check(nil, ErrInvalidGrant)
	check(r, ErrEgressDenied)
	reads := 0
	tr.Policy = func() EgressPolicy {
		reads++
		if reads == 2 {
			return EgressPolicy{AllowCloudASR: true}
		}
		return all
	}
	check(r, ErrEgressDenied)
	tr.AllowLoopbackHTTP = true
	plain := r.Clone(t.Context())
	plain.URL.Scheme = "http"
	if !tr.validScheme(plain) {
		t.Fatal("literal loopback denied")
	}
	plain.URL.Host, plain.Host = "worker.invalid", "worker.invalid"
	check(plain, ErrInvalidGrant)
	if tr.Blocked() != 4 || tr.Forwarded() != 0 || hits.Load() != 0 {
		t.Fatal("denied send reached server or count mismatch")
	}
	res, err := tr.Send(r, true)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if tr.Forwarded() != 1 || hits.Load() != 1 {
		t.Fatal("granted send count mismatch")
	}
}

func TestPostStopScopeRequiresMatchingLiveHost(t *testing.T) {
	t.Cleanup(func() { SetDefaultPolicy(nil) })
	scope := new(PostStopScope)
	client := func() EgressPolicy { return EgressPolicy{PostStopScope: scope, AllowCloudTextPolish: true} }
	if CurrentPolicy(client).AllowCloudTextPolish {
		t.Fatal("missing host")
	}
	host := EgressPolicy{PostStopScope: scope, AllowCloudASR: true}
	SetDefaultPolicy(func() EgressPolicy { return host })
	if CurrentPolicy(nil).PostStopScope != nil || CurrentPolicy(nil).AllowCloudTextPolish {
		t.Fatal("scope leak")
	}
	for _, s := range []*PostStopScope{nil, new(PostStopScope), scope} {
		p := CurrentPolicy(func() EgressPolicy { return EgressPolicy{PostStopScope: s, AllowCloudTextPolish: true} })
		if p.PostStopScope != nil || p.AllowCloudTextPolish != (s == scope) || p.AllowCloudASR || p.Check(PurposeCloudTextPolish, PhasePreStop) == nil {
			t.Fatal("incorrect scope")
		}
	}
	host.StrictLocalOnly = true
	if CurrentPolicy(client).Check(PurposeCloudTextPolish, PhasePostStop) != ErrLocalOnlyBlocked {
		t.Fatal("strict local")
	}
	host = EgressPolicy{AllowCloudTextPolish: true}
	if CurrentPolicy(client).AllowCloudTextPolish {
		t.Fatal("scope outlived installed owner")
	}
}
