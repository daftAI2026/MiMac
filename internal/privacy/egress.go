// [INPUT] Explicit purpose switches, processing phase and validated destination host.
// [OUTPUT] Purpose checks, opaque one-use HTTP grants or credential-free policy errors.
// [POS] Shared egress decision. See CLAUDE.md.
package privacy

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
)

type EgressPurpose uint8

const (
	PurposeCloudASR EgressPurpose = iota + 1
	PurposeCloudGlossaryHint
	PurposeCloudTextPolish
	PurposeModelDownload
	PurposeCatalogProbe
)

type EgressPhase uint8

const (
	PhaseWarmup EgressPhase = iota + 1
	PhasePreStop
	PhasePostStop
	PhaseUserInitiated
)

// PostStopScope identifies a host-owned, opt-in route. A pointer must match
// the installed host capability. The nonzero size guarantees unique addresses.
type PostStopScope struct{ marker byte }

// EgressPolicy is a snapshot. The zero value denies every purpose.
type EgressPolicy struct {
	PostStopScope          *PostStopScope
	StrictLocalOnly        bool
	AllowCloudASR          bool
	AllowCloudGlossaryHint bool
	AllowCloudTextPolish   bool
	AllowModelDownload     bool
	AllowCatalogProbe      bool
}

var (
	ErrLocalOnlyBlocked = errors.New("privacy: strict local mode")
	ErrEgressDenied     = errors.New("privacy: egress denied")
	ErrInvalidGrant     = errors.New("privacy: invalid or spent egress grant")
)

// Check supports early refusal before reading credentials. Adapters must
// still authorize the validated destination at the transport boundary.
func (p EgressPolicy) Check(purpose EgressPurpose, phase EgressPhase) error {
	if p.StrictLocalOnly {
		return ErrLocalOnlyBlocked
	}
	if phase < PhaseWarmup || phase > PhaseUserInitiated {
		return ErrEgressDenied
	}
	var allowed bool
	switch purpose {
	case PurposeCloudASR:
		allowed = p.AllowCloudASR
	case PurposeCloudGlossaryHint:
		allowed = p.AllowCloudGlossaryHint
	case PurposeCloudTextPolish:
		allowed = p.AllowCloudTextPolish && phase == PhasePostStop
	case PurposeModelDownload:
		allowed = p.AllowModelDownload && phase == PhaseUserInitiated
	case PurposeCatalogProbe:
		allowed = p.AllowCatalogProbe
	}
	if !allowed {
		return ErrEgressDenied
	}
	return nil
}

// EgressGrant copies share the same redemption bit. Its zero value is invalid.
type EgressGrant struct {
	purpose      EgressPurpose
	phase        EgressPhase
	host         string
	spent        *atomic.Bool
	glossaryHint bool
}

// Authorize expects the validated URL.Host, including any explicit port.
// The adapter remains responsible for approving the full endpoint and payload.
func Authorize(policy EgressPolicy, purpose EgressPurpose, phase EgressPhase, targetHost string) (EgressGrant, error) {
	if err := policy.Check(purpose, phase); err != nil {
		return EgressGrant{}, err
	}
	u, err := url.Parse("//" + targetHost)
	if err != nil || u.Host != targetHost || u.Hostname() == "" || strings.HasSuffix(targetHost, ":") || strings.ContainsAny(targetHost, "/%?#@") {
		return EgressGrant{}, ErrEgressDenied
	}
	return EgressGrant{purpose: purpose, phase: phase, host: targetHost, spent: new(atomic.Bool)}, nil
}

type grantKey struct{}

func WithEgressGrant(ctx context.Context, grant EgressGrant) context.Context {
	return context.WithValue(ctx, grantKey{}, grant)
}
