// [INPUT]: 一个固定 Client、同一会话代次、单调确认的 ASR 前缀和逐次授权。
// [OUTPUT]: 分段与整句候选，已授权对话在撤权时失效。
// [POS]: 停止后整理客户端的有界会话内多轮上下文。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"mimac.local/mimac/internal/privacy"
)

var (
	errPiecePreserved  = errors.New("original_piece_preserved")
	errTurnsConfig     = errors.New("invalid_turns_config")
	errTurnsGeneration = errors.New("generation_mismatch")
	errTurnsPrefix     = errors.New("confirmed_prefix_mismatch")
	errTurnsProgress   = errors.New("no_new_confirmed_text")
	errTurnsClosed     = errors.New("turns_closed")
)

// TurnAuthorization is fresh permission for one request. ScopedTerms must
// match the new suffix in that request, as with Request.ScopedTerms.
type TurnAuthorization struct {
	// Cloud turns require an explicit post-stop phase, even on a client
	// whose legacy single-call default assumes a completed dictation.
	Phase                privacy.EgressPhase
	Mode                 Mode
	ExplicitlyAuthorized bool
	ScopedTerms          []string
}

// Turns keeps one fixed Client and serializes requests that extend a
// monotonically confirmed ASR prefix. Responses remain private candidates;
// the caller still owns publication and final delivery.
type Turns struct {
	client     *Client
	generation uint64

	textLimit, requestLimit int
	preserveRejectedPiece   bool
	serial                  sync.Mutex
	mu                      sync.Mutex

	confirmed    string
	history      []chatMessage
	candidates   []string
	lastFinish   string
	latencyMS    int64
	activeCancel context.CancelFunc

	finalized bool
	closed    bool
}

// NewTurns binds a sequence to one safe Client and one nonzero generation.
func NewTurns(client *Client, generation uint64) (*Turns, error) {
	if client == nil || generation == 0 {
		return nil, errTurnsConfig
	}
	return &Turns{client: client, generation: generation, textLimit: maxTextRunes, requestLimit: maxRequestBytes}, nil
}

// Append sends only the suffix after the prior confirmed ASR prefix. The
// prefix must strictly grow; a rollback or in-place correction is rejected.
func (t *Turns) Append(ctx context.Context, generation uint64, confirmedPrefix string, auth TurnAuthorization) (Response, error) {
	return t.advance(ctx, generation, confirmedPrefix, auth, false)
}

// Final checks the completed ASR text against the confirmed prefix. A new
// tail is sent once; an empty tail only validates and joins prior candidates.
func (t *Turns) Final(ctx context.Context, generation uint64, finalText string, auth TurnAuthorization) (Response, error) {
	return t.advance(ctx, generation, finalText, auth, true)
}

// Cancel invalidates the generation's in-flight result and clears private
// text held by this session. It does not retry or withdraw bytes already sent.
func (t *Turns) Cancel() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if !t.finalized {
		t.closed = true
	}
	cancel := t.activeCancel
	t.clearLocked()
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (t *Turns) advance(ctx context.Context, generation uint64, cumulative string, auth TurnAuthorization, final bool) (Response, error) {
	if t == nil || ctx == nil {
		return turnsFailure(StatusRejected, errTurnsConfig)
	}
	t.serial.Lock()
	defer t.serial.Unlock()

	t.mu.Lock()
	if t.closed || t.finalized {
		t.mu.Unlock()
		return turnsFailure(StatusRejected, errTurnsClosed)
	}
	if generation != t.generation {
		t.mu.Unlock()
		return turnsFailure(StatusRejected, errTurnsGeneration)
	}
	// A rejected preflight before the first turn has no private state.
	// Once there is history, a new grant must start a new conversation.
	// Check before prefix validation, including a repeated ASR snapshot.
	req := Request{Mode: auth.Mode, ExplicitlyAuthorized: auth.ExplicitlyAuthorized}
	if !t.client.authorized(req) || !t.permitted(auth) {
		if final || len(t.history) != 0 {
			t.finishLocked()
		}
		t.mu.Unlock()
		return turnsFailure(StatusRejected, errUnauthorized)
	}
	if ctx.Err() != nil {
		err := ctx.Err()
		t.mu.Unlock()
		return turnsFailure(StatusFailed, err)
	}
	if !validWithin(cumulative, t.textLimit) || !strings.HasPrefix(cumulative, t.confirmed) {
		t.mu.Unlock()
		return turnsFailure(StatusRejected, errTurnsPrefix)
	}
	delta := cumulative[len(t.confirmed):]
	if !final && delta == "" {
		t.mu.Unlock()
		return turnsFailure(StatusRejected, errTurnsProgress)
	}
	req.RawText, req.ScopedTerms = delta, slices.Clone(auth.ScopedTerms)
	if final && delta == "" {
		defer t.mu.Unlock()
		return t.finalLocked(cumulative)
	}
	requestCtx, cancel := context.WithCancel(ctx)
	t.activeCancel = cancel
	history := slices.Clone(t.history)
	t.mu.Unlock()

	resp, err := t.client.polish(requestCtx, req, history, t.requestLimit)
	cancel()

	t.mu.Lock()
	t.activeCancel = nil
	if t.closed {
		t.clearLocked()
		t.mu.Unlock()
		return turnsFailure(StatusFailed, errTurnsClosed)
	}
	defer t.mu.Unlock()
	// The transport can observe a denial even if permission has already
	// been restored by the time the response reaches this goroutine.
	if denied := privacy.Denial(err); denied != nil {
		t.finishLocked()
		return turnsFailure(StatusRejected, denied)
	}
	if !t.permitted(auth) {
		t.finishLocked()
		return turnsFailure(StatusRejected, errUnauthorized)
	}
	if err := ctx.Err(); err != nil {
		if final {
			t.finishLocked()
		}
		return turnsFailure(StatusFailed, err)
	}
	// Only a complete, parsed reply that failed the content guard can
	// fall back per piece. Never continue through protocol, transport,
	// cancellation, budget or permission errors. A one-shot Final uses
	// its normal all-or-nothing path.
	preserved := t.preserveRejectedPiece && t.client.local && auth.Mode == ModeAutoLocal &&
		(!final || len(t.candidates) > 0) && resp.Status == StatusRejected &&
		resp.FinishReason == "stop" && err != nil &&
		(resp.RejectionReason == "edit_limit" || resp.RejectionReason == "content_changed") &&
		ValidateCandidate(delta, delta).Accepted
	selected := resp.Candidate
	if preserved {
		// The next turn sees the selected version of this piece. Rejected
		// model output cannot enter either the transcript or the context.
		selected = delta
	} else if err != nil || resp.Status != StatusAccepted || selected == "" {
		if final {
			t.finishLocked()
		}
		if err == nil {
			return turnsFailure(StatusFailed, errResponse)
		}
		return resp, err
	}
	// Terms are authorized for the current suffix only.
	user, userErr := userMessageContent(Request{RawText: delta})
	if userErr != nil {
		if final {
			t.finishLocked()
		}
		return turnsFailure(StatusFailed, userErr)
	}
	t.history = append(t.history,
		chatMessage{Role: "user", Content: user},
		chatMessage{Role: "assistant", Content: selected},
	)
	t.confirmed = cumulative
	t.candidates = append(t.candidates, selected)
	t.lastFinish = resp.FinishReason
	t.latencyMS += resp.LatencyMS

	if !final {
		if preserved {
			return resp, errPiecePreserved
		}
		return resp, nil
	}
	return t.finalLocked(cumulative)
}

func (t *Turns) permitted(auth TurnAuthorization) bool {
	c := t.client
	return c.local || (auth.Phase == privacy.PhasePostStop && c.cloud != nil && c.cloud.Phase == auth.Phase &&
		c.cloud.Policy().Check(privacy.PurposeCloudTextPolish, auth.Phase) == nil)
}

func (t *Turns) finalLocked(raw string) (Response, error) {
	defer t.finishLocked()
	if len(t.candidates) == 0 {
		return turnsFailure(StatusRejected, errTurnsProgress)
	}
	candidate := strings.Join(t.candidates, "")
	if checked := validateWithin(raw, candidate, t.textLimit); !checked.Accepted {
		return turnsFailure(StatusRejected, errors.New(checked.RejectionReason))
	}
	return Response{Candidate: candidate, Status: StatusAccepted, FinishReason: t.lastFinish, LatencyMS: t.latencyMS}, nil
}

func (t *Turns) finishLocked() {
	t.finalized = true
	t.clearLocked()
}

func (t *Turns) clearLocked() {
	t.confirmed = ""
	t.history = nil
	t.candidates = nil
	t.lastFinish = ""
	t.latencyMS = 0
}

func turnsFailure(status Status, err error) (Response, error) {
	return Response{Status: status, RejectionReason: err.Error()}, err
}
