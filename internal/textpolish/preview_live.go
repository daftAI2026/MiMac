// [INPUT] Tentative text from this press's optional pause recognizer.
// [OUTPUT] A bounded, isolated short edit or one join with its exact Final.
// [POS] LiveTurns owns all text requests. Preview never enters turn history.
package textpolish

import "context"

type pauseTask struct {
	raw    string
	admit  context.Context
	cancel context.CancelFunc
	done   chan struct{}
	reply  Response
}

type pauseAnswer struct{ raw, edited string }

// Preview runs on the optional recognizer callback, never on the audio thread.
// Stop closes admission and releases that callback. An already started text
// request belongs to the press, so Final can join it within its remaining time.
func (s *LiveTurns) Preview(admit context.Context, raw string) {
	if admit == nil || !validText(raw) {
		return
	}
	s.mu.Lock()
	if s.finishing || s.covered != 0 || s.pause != nil || s.ctx.Err() != nil || admit.Err() != nil {
		s.mu.Unlock()
		return
	}
	for i, v := range s.recent {
		if v.raw == raw {
			copy(s.recent[1:i+1], s.recent[:i])
			s.recent[0] = v
			s.mu.Unlock()
			return
		}
	}
	task := &pauseTask{raw: raw, admit: admit, done: make(chan struct{})}
	s.pause = task
	s.mu.Unlock()
	s.signal()
	select {
	case <-task.done:
	case <-s.ctx.Done():
	case <-admit.Done():
	}
}

// Only the single turn worker calls this method. A confirmed piece can
// supersede an active request without waiting for the transport to return.
func (s *LiveTurns) runPreview() bool {
	s.mu.Lock()
	task := s.pause
	if task == nil || s.finishing {
		s.mu.Unlock()
		return false
	}
	if task.admit.Err() != nil {
		s.pause = nil
		close(task.done)
		s.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(s.ctx)
	task.cancel = cancel
	s.mu.Unlock()
	reply, err := s.opts.Client.Polish(ctx, Request{RawText: task.raw, Mode: ModeAutoLocal, ExplicitlyAuthorized: s.opts.Authorized})
	cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(task.done)
	if task != s.pause {
		return true
	}
	s.pause = nil
	if err == nil && reply.Status == StatusAccepted && s.ctx.Err() == nil {
		task.reply = reply
	}
	// A finished request consumes this exact preview even when rejected.
	// An empty edit is a miss with no automatic second submission.
	if !s.finishing && s.ctx.Err() == nil {
		if len(s.recent) < 3 {
			s.recent = append(s.recent, pauseAnswer{})
		}
		copy(s.recent[1:], s.recent)
		s.recent[0] = pauseAnswer{task.raw, task.reply.Candidate}
	}
	return true
}

func (s *LiveTurns) discardPreviewsLocked() {
	if task := s.pause; task != nil {
		if task.cancel != nil {
			task.cancel()
		} else {
			close(task.done)
		}
		s.pause = nil
	}
	s.recent = nil
}

// A previous exact match beats a speculative patch. Only the latest
// completed candidate is eligible for a patch, never a stale alternative.
func (s *LiveTurns) matchPreviewLocked(final string) (string, bool) {
	for _, v := range s.recent {
		if final == v.raw {
			return v.edited, true
		}
	}
	if task := s.pause; task != nil && task.raw == final && task.cancel != nil {
		s.joined = task
		return "", false
	}
	if len(s.recent) > 0 {
		last := s.recent[0]
		return ReuseShort(last.raw, last.edited, final)
	}
	return "", false
}

// DiscardPreviews invalidates a short result even if Stop prevented the
// recognizer from publishing the first long piece.
func (s *LiveTurns) DiscardPreviews() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.finishing {
		s.discardPreviewsLocked()
	}
}
