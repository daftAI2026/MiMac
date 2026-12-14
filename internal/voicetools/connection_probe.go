// [INPUT] Provider connection check outcomes.
// [OUTPUT] Stable error values suitable for user feedback without secrets.
// [POS] Shared probe error contract between protocol adapters and the host.
package voicetools

import "errors"

// Connection probe errors are stable, provider-independent classifications.
// They deliberately contain no provider response text, endpoint, or credential.
var (
	ErrProbeAuthentication = errors.New("voice tools: connection authentication failed")
	ErrProbeEndpoint       = errors.New("voice tools: connection endpoint rejected")
	ErrProbeModel          = errors.New("voice tools: connection model rejected")
	ErrProbeTimeout        = errors.New("voice tools: connection timed out")
	ErrProbeNetwork        = errors.New("voice tools: connection network failure")
	ErrProbeRateLimit      = errors.New("voice tools: connection rate limited")
	ErrProbeServer         = errors.New("voice tools: connection provider failed")
	ErrProbeProtocol       = errors.New("voice tools: connection protocol failed")
)
