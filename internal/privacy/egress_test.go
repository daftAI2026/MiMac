// [INPUT] Independent policy snapshots and synthetic requests to a local TLS server.
// [OUTPUT] Policy matrix, pre-transport refusal and one-use concurrency regressions.
// [POS] Egress boundary tests. See CLAUDE.md.
package privacy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPurposeIsolation(t *testing.T) {
	policies := map[EgressPurpose]EgressPolicy{
		PurposeCloudASR:          {AllowCloudASR: true},
		PurposeCloudGlossaryHint: {AllowCloudGlossaryHint: true},
		PurposeCloudTextPolish:   {AllowCloudTextPolish: true},
		PurposeModelDownload:     {AllowModelDownload: true},
		PurposeCatalogProbe:      {AllowCatalogProbe: true},
	}
	for enabled, policy := range policies {
		for purpose := range policies {
			for _, phase := range []EgressPhase{0, PhaseWarmup, PhasePreStop, PhasePostStop, PhaseUserInitiated, 255} {
				want := enabled == purpose && phase != 0 && phase != 255
				if purpose == PurposeCloudTextPolish {
					want = want && phase == PhasePostStop
				}
				if purpose == PurposeModelDownload {
					want = want && phase == PhaseUserInitiated
				}
				_, err := Authorize(policy, purpose, phase, "localhost")
				if (err == nil) != want {
					t.Fatalf("enabled %d purpose %d phase %d: %v", enabled, purpose, phase, err)
				}
				strict := policy
				strict.StrictLocalOnly = true
				if _, err := Authorize(strict, purpose, phase, "localhost"); !errors.Is(err, ErrLocalOnlyBlocked) {
					t.Fatalf("strict: %v", err)
				}
			}
		}
	}
	if _, err := Authorize(EgressPolicy{}, PurposeCloudASR, PhasePostStop, "localhost"); err == nil {
		t.Fatal("default allow")
	}
	if _, err := Authorize(EgressPolicy{AllowCloudASR: true}, 0, PhasePostStop, "localhost"); err == nil {
		t.Fatal("unknown purpose")
	}
	for _, host := range []string{"", ":443", "localhost:", "localhost:bad", "user@localhost", "localhost/path", "localhost?", "localhost#x", "bad host"} {
		if _, err := Authorize(EgressPolicy{AllowCloudASR: true}, PurposeCloudASR, PhasePostStop, host); err == nil {
			t.Errorf("accepted %q", host)
		}
	}
}

func testTransport(t *testing.T) (*GuardedTransport, *http.Request, *atomic.Uint64) {
	t.Helper()
	hits := new(atomic.Uint64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	r, err := http.NewRequest(http.MethodPost, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &GuardedTransport{
		Base:    server.Client().Transport,
		Purpose: PurposeCloudTextPolish,
		Phase:   PhasePostStop,
		Policy:  func() EgressPolicy { return EgressPolicy{AllowCloudTextPolish: true, AllowCloudASR: true} },
	}, r, hits
}

func granted(t *testing.T, tr *GuardedTransport, r *http.Request) *http.Request {
	t.Helper()
	g, err := Authorize(tr.Policy(), tr.Purpose, tr.Phase, r.URL.Host)
	if err != nil {
		t.Fatal(err)
	}
	return r.WithContext(WithEgressGrant(r.Context(), g))
}

func TestDeniedRequestsNeverReachServer(t *testing.T) {
	tr, r, hits := testTransport(t)
	cases := []struct {
		name   string
		change func(*http.Request)
	}{
		{"missing", func(q *http.Request) { *q = *r }},
		{"zero", func(q *http.Request) { *q = *r.WithContext(WithEgressGrant(r.Context(), EgressGrant{})) }},
		{"wrong purpose", func(q *http.Request) {
			g, _ := Authorize(tr.Policy(), PurposeCloudASR, tr.Phase, r.URL.Host)
			*q = *q.WithContext(WithEgressGrant(q.Context(), g))
		}},
		{"wrong host", func(q *http.Request) {
			g, _ := Authorize(tr.Policy(), tr.Purpose, tr.Phase, "localhost")
			*q = *q.WithContext(WithEgressGrant(q.Context(), g))
		}},
		{"host override", func(q *http.Request) { q.Host = "localhost" }},
		{"opaque", func(q *http.Request) { q.URL.Opaque = "//localhost" }},
		{"plaintext", func(q *http.Request) { q.URL.Scheme = "http" }},
		{"redirect", func(q *http.Request) { q.Response = &http.Response{} }},
		{"cancel", func(q *http.Request) {
			ctx, cancel := context.WithCancel(q.Context())
			cancel()
			*q = *q.WithContext(ctx)
		}},
		{"revoked", func(q *http.Request) { tr.Policy = func() EgressPolicy { return EgressPolicy{} } }},
		{"strict HEAD", func(q *http.Request) {
			q.Method = http.MethodHead
			tr.Policy = func() EgressPolicy { return EgressPolicy{StrictLocalOnly: true, AllowCloudTextPolish: true} }
		}},
		{"pre-stop", func(q *http.Request) { tr.Phase = PhasePreStop }},
		{"warmup", func(q *http.Request) { tr.Phase = PhaseWarmup }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy, phase := tr.Policy, tr.Phase
			defer func() { tr.Policy, tr.Phase = policy, phase }()
			q := granted(t, tr, r.Clone(r.Context()))
			tc.change(q)
			if _, err := tr.RoundTrip(q); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if tr.Blocked() != uint64(len(cases)) || tr.Forwarded() != 0 || hits.Load() != 0 {
		t.Fatalf("blocked=%d forwarded=%d hits=%d", tr.Blocked(), tr.Forwarded(), hits.Load())
	}
}

func TestConcurrentGrantConsumedOnce(t *testing.T) {
	tr, r, hits := testTransport(t)
	g, err := Authorize(tr.Policy(), tr.Purpose, tr.Phase, r.URL.Host)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	const n = 32
	for range n {
		wg.Go(func() {
			q := r.Clone(WithEgressGrant(r.Context(), g))
			resp, err := (&http.Client{Transport: tr}).Do(q)
			if err == nil {
				resp.Body.Close()
			} else if !errors.Is(err, ErrInvalidGrant) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if tr.Blocked() != n-1 || tr.Forwarded() != 1 || hits.Load() != 1 {
		t.Fatalf("blocked=%d forwarded=%d hits=%d", tr.Blocked(), tr.Forwarded(), hits.Load())
	}
}

type closeTracker struct {
	*strings.Reader
	closed bool
}

func (c *closeTracker) Close() error { c.closed = true; return nil }

func TestDeniedBodyClosedUnread(t *testing.T) {
	tr, r, _ := testTransport(t)
	body := &closeTracker{Reader: strings.NewReader("private")}
	r.Body = body
	if _, err := tr.RoundTrip(r); !errors.Is(err, ErrInvalidGrant) || !body.closed || body.Len() != 7 {
		t.Fatal("denied body was read or left open")
	}
}

func TestStrictPolicyRevokesAllOutstandingPurposes(t *testing.T) {
	tr, r, hits := testTransport(t)
	r.Method = http.MethodHead
	policy := EgressPolicy{AllowCloudASR: true, AllowCloudGlossaryHint: true, AllowCloudTextPolish: true, AllowCatalogProbe: true, AllowModelDownload: true}
	tr.Policy = func() EgressPolicy { return policy }
	phases := map[EgressPurpose]EgressPhase{PurposeCloudASR: PhasePreStop, PurposeCloudGlossaryHint: PhasePreStop, PurposeCloudTextPolish: PhasePostStop, PurposeCatalogProbe: PhaseWarmup, PurposeModelDownload: PhaseUserInitiated}
	for purpose, phase := range phases {
		tr.Purpose, tr.Phase = purpose, phase
		policy.StrictLocalOnly = false
		q := granted(t, tr, r)
		policy.StrictLocalOnly = true
		if _, err := tr.RoundTrip(q); !errors.Is(err, ErrLocalOnlyBlocked) {
			t.Errorf("purpose %d: %v", purpose, err)
		}
		policy.StrictLocalOnly = false
		if _, err := tr.RoundTrip(q); !errors.Is(err, ErrInvalidGrant) {
			t.Errorf("purpose %d: revoked grant was reusable", purpose)
		}
	}
	if hits.Load() != 0 || tr.Forwarded() != 0 || tr.Blocked() != uint64(2*len(phases)) {
		t.Fatal("strict request reached transport or count mismatch")
	}
}

func TestIncompleteTransportFailsClosed(t *testing.T) {
	tr, r, hits := testTransport(t)
	q := granted(t, tr, r)
	for _, guard := range []*GuardedTransport{
		{},
		{Base: tr.Base, Purpose: tr.Purpose, Phase: tr.Phase},
		{Policy: tr.Policy, Purpose: tr.Purpose, Phase: tr.Phase},
	} {
		if _, err := guard.RoundTrip(q); !errors.Is(err, ErrInvalidGrant) || guard.Blocked() != 1 || guard.Forwarded() != 0 {
			t.Fatalf("misconfigured guard: %v", err)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("incomplete guard reached server")
	}
}
