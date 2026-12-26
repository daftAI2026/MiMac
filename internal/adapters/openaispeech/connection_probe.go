// [INPUT] Validated batch transcription configuration and live probe policy.
// [OUTPUT] A bounded protocol check with a quiet synthetic tone and stable error classification.
// [POS] HTTP ASR adapter probe, called by the host without recording a session.
package openaispeech

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"time"

	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/voicetools"
)

const (
	connectionProbeAudioSamples = SampleRate / 2
	connectionProbeMaxTimeout   = 8 * time.Second
)

// TestConnection validates the configured transcription protocol with a short,
// synthetic tone. It discards any returned transcript and never creates
// a recording sink or stores provider output.
func (c *Client) TestConnection(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil {
		return voicetools.ErrProbeProtocol
	}

	timeout := c.config.Timeout
	if timeout <= 0 || timeout > connectionProbeMaxTimeout {
		timeout = connectionProbeMaxTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	probeClient := *c
	probeClient.config.Prompt = ""
	_, status, err := probeClient.send(probeCtx, connectionProbePCM(), nil, c.probe)
	if err == nil {
		return nil
	}
	if errors.Is(probeCtx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(probeCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return voicetools.ErrProbeTimeout
	}
	if status != 0 && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		return classifyProbeStatus(status)
	}
	if denied := privacy.Denial(err); denied != nil {
		return denied
	}
	return classifyProbeError(err)
}

func connectionProbePCM() []byte {
	const frequencyHz = 440
	const peak = 512 // About -36 dBFS.
	const fadeSamples = SampleRate / 40
	pcm := make([]byte, connectionProbeAudioSamples*2)
	for i := range connectionProbeAudioSamples {
		fade := min(i, connectionProbeAudioSamples-1-i, fadeSamples)
		envelope := float64(fade) / fadeSamples
		sample := int16(math.Round(peak * envelope * math.Sin(2*math.Pi*frequencyHz*float64(i)/SampleRate)))
		binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
	}
	return pcm
}

func classifyProbeStatus(status int) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return voicetools.ErrProbeAuthentication
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return voicetools.ErrProbeModel
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed ||
		status >= http.StatusMultipleChoices && status < http.StatusBadRequest:
		return voicetools.ErrProbeEndpoint
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return voicetools.ErrProbeTimeout
	case status == http.StatusTooManyRequests:
		return voicetools.ErrProbeRateLimit
	case status >= http.StatusInternalServerError:
		return voicetools.ErrProbeServer
	default:
		return voicetools.ErrProbeProtocol
	}
}

func classifyProbeError(err error) error {
	switch {
	case errors.Is(err, ErrUnauthorized):
		return voicetools.ErrProbeAuthentication
	case errors.Is(err, ErrRateLimited):
		return voicetools.ErrProbeRateLimit
	case errors.Is(err, ErrServer):
		return voicetools.ErrProbeServer
	case errors.Is(err, ErrNetwork):
		return voicetools.ErrProbeNetwork
	case errors.Is(err, ErrInvalidConfig):
		return voicetools.ErrProbeEndpoint
	default:
		return voicetools.ErrProbeProtocol
	}
}
