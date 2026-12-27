// [INPUT] Monotonic ASR prefixes, their coverage and the accepted audio clock.
// [OUTPUT] At most one validated candidate for the exact original Final.
// [POS] Optional per-press loopback revision. No audio, UI, history or delivery.
package textpolish

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Keep the existing per-turn validator. The session also has a byte
// budget on its serialized history, independent of the single turn limit.
const liveRequestBytes = 32 << 10
const liveTextRunes = liveRequestBytes / 4

// LiveOptions is frozen before recording. Only a loopback client is eligible.
// The caller must cancel the session context on withdrawal of the grant.
type LiveOptions struct {
	Client        *Client
	Authorized    bool
	CarrySentence bool
	HoldForLong   bool
}

// LiveTurns has a single consumer. The producer records byte offsets into
// the latest immutable ASR prefix. Only notifications may be coalesced.
type LiveTurns struct {
	ctx    context.Context
	cancel context.CancelFunc
	turns  *Turns
	opts   LiveOptions
	wake   chan struct{}
	done   chan struct{}
	result Response

	mu                sync.Mutex
	pause, joined     *pauseTask
	recent            []pauseAnswer
	covered, accepted time.Duration
	stable            string
	ends              []int
	queued            int
	active, finishing bool
	final             string
}

func NewLiveTurns(ctx context.Context, generation uint64, opts LiveOptions) (*LiveTurns, error) {
	if ctx == nil || ctx.Err() != nil || !opts.Authorized || opts.Client == nil || !opts.Client.local {
		return nil, errUnauthorized
	}
	turns, err := NewTurns(opts.Client, generation)
	if err != nil {
		return nil, err
	}
	turns.preserveRejectedPiece = true
	turns.textLimit = liveTextRunes
	turns.requestLimit = liveRequestBytes
	life, cancel := context.WithCancel(ctx)
	s := &LiveTurns{ctx: life, cancel: cancel, turns: turns, opts: opts, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go s.run()
	return s, nil
}

func (s *LiveTurns) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Offer never waits for the editor or the language model. The duration
// trigger is evaluated when a piece arrives, not by an independent timer.
func (s *LiveTurns) Offer(prefix string, covered, accepted time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finishing || s.ctx.Err() != nil {
		return
	}
	if prefix == s.stable && covered == s.covered {
		return
	}
	if covered <= s.covered || accepted < covered || accepted < s.accepted || !strings.HasPrefix(prefix, s.stable) || prefix != "" && !validWithin(prefix, liveTextRunes) {
		s.cancel()
		return
	}
	s.discardPreviewsLocked()
	s.covered, s.accepted = covered, accepted
	s.stable = prefix
	ready := prefix[s.queued:]
	if s.opts.CarrySentence {
		ready = CompletePrefix(ready)
	}
	// Offsets strictly increase and are bounded by the text budget. An
	// unfinished sentence belongs to the next request or to the final tail.
	if end := s.queued + len(ready); end > s.queued && strings.TrimSpace(ready) != "" {
		s.ends = append(s.ends, end)
		s.queued = end
	}
	if !s.opts.HoldForLong || accepted >= 45*time.Second {
		s.active = true
		s.signal()
	}
}

func (s *LiveTurns) next() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active && len(s.ends) != 0 {
		end := s.ends[0]
		s.ends = s.ends[1:]
		return s.stable[:end], false
	}
	return s.final, s.finishing
}

func (s *LiveTurns) run() {
	defer close(s.done)
	defer s.turns.Cancel()
	auth := TurnAuthorization{Mode: ModeAutoLocal, ExplicitlyAuthorized: s.opts.Authorized}
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		for s.ctx.Err() == nil {
			if s.runPreview() {
				continue
			}
			text, last := s.next()
			if last {
				if s.joined != nil {
					s.result = s.joined.reply
					return
				}
				s.result, _ = s.turns.Final(s.ctx, s.turns.generation, text, auth)
				return
			}
			if text == "" {
				break
			}
			if _, err := s.turns.Append(s.ctx, s.turns.generation, text, auth); err != nil && err != errPiecePreserved {
				s.cancel()
				return
			}
		}
	}
}

// Finish joins the same conversation. A short utterance may have an
// isolated preview, otherwise the whole text is one turn. Failure leaves the caller's
// original authoritative. The caller sets the total remaining wait.
func (s *LiveTurns) Finish(ctx context.Context, final string) (string, bool) {
	s.mu.Lock()
	if s.finishing {
		s.mu.Unlock()
		return "", false
	}
	s.finishing = true
	if ctx == nil || ctx.Err() != nil || s.ctx.Err() != nil || !validWithin(final, liveTextRunes) || !strings.HasPrefix(final, s.stable) {
		s.mu.Unlock()
		s.cancel()
		return "", false
	}
	ready, ok := s.matchPreviewLocked(final)
	if s.joined == nil {
		s.discardPreviewsLocked()
	}
	if ok {
		valid := ready != "" && ctx.Err() == nil && s.ctx.Err() == nil
		s.cancel()
		s.mu.Unlock()
		if valid {
			return ready, true
		}
		return "", false
	}
	s.final = final
	s.mu.Unlock()
	s.signal()
	defer s.cancel()
	select {
	case <-ctx.Done():
		return "", false
	case <-s.ctx.Done():
		return "", false
	case <-s.done:
		if s.ctx.Err() != nil || ctx.Err() != nil || s.result.Status != StatusAccepted {
			return "", false
		}
		return s.result.Candidate, true
	}
}

// Cancel is safe during a blocked request and waits for the private worker.
func (s *LiveTurns) Cancel() { s.cancel(); <-s.done }
