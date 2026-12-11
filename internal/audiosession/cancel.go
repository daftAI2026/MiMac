package audiosession

import (
	"context"

	"mimac.local/mimac/internal/bridge"
)

// CancelDrain interrupts a matching stop that has not published its result.
// The existing worker reports the terminal completion and joins its resources.
func (r *Runtime) CancelDrain(token bridge.SessionToken) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.active; s != nil && s.token == token && s.stopStarted &&
		!s.finished && !s.terminalSent && s.cause == nil && s.ctx.Err() == nil {
		s.cause = context.Canceled
		s.cancel()
	}
}
