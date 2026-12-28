// [INPUT]: 已停止会话的完整原文、按序确认前缀与有效增量、独立取消上下文与逐轮授权器。
// [OUTPUT]: 与完整原文一致的单一验证候选，或无候选的拒绝/失败。
// [POS]: 云端停止后整理入口；只接触文本和当前授权，不读取音频或界面。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"errors"
	"slices"
	"strings"
)

var (
	errPostStopConfig     = errors.New("invalid_post_stop_config")
	errPostStopNotStopped = errors.New("receiver_not_stopped")
	errPostStopPrefix     = errors.New("post_stop_prefix_mismatch")
	errPostStopGeneration = errors.New("generation_mismatch")
	errPostStopGrant      = errors.New("post_stop_authorization_failed")
)

// PostStopTurn identifies an authorization request without exposing text.
// Round is one-based. Final is true for the final validation/join, which may
// send a new tail if the last confirmed prefix is shorter than Original.
type PostStopTurn struct {
	Round int
	Final bool
}

// PostStopAuthorizer must obtain fresh authorization for each turn. It is
// called immediately before Append or Final, and never receives dictation.
type PostStopAuthorizer func(context.Context, PostStopTurn) (TurnAuthorization, error)

// PostStopOptions is a frozen snapshot of one stopped dictation. Prefixes
// must be strictly increasing byte prefixes of Original. Each new suffix,
// including a nonempty tail, must be valid standalone text. CurrentGeneration
// lets the host invalidate this work if its owning session changes.
type PostStopOptions struct {
	Client            *Client
	Generation        uint64
	CurrentGeneration func() uint64
	ReceiverStopped   bool
	Original          string
	Prefixes          []string
	Authorize         PostStopAuthorizer
}

// ValidPostStopText lets the confirmation view reject unsupported text before
// asking to send it. The worker repeats this check on the frozen original.
func ValidPostStopText(s string) bool { return validText(s) }

// PolishPostStop runs a private multi-turn conversation for a completed
// dictation. It preflights every prefix before requesting authorization or
// sending text, uses a fresh grant for every turn, and returns no partial
// candidate. The caller owns this context and can cancel only this operation.
func PolishPostStop(ctx context.Context, opts PostStopOptions) (Response, error) {
	if ctx == nil || opts.Client == nil || opts.Client.local || opts.Client.cloud == nil ||
		opts.Generation == 0 || opts.CurrentGeneration == nil || opts.Authorize == nil {
		return turnsFailure(StatusRejected, errPostStopConfig)
	}
	if !opts.ReceiverStopped {
		return turnsFailure(StatusRejected, errPostStopNotStopped)
	}
	if err := ctx.Err(); err != nil {
		return turnsFailure(StatusFailed, err)
	}
	if !ValidPostStopText(opts.Original) {
		return turnsFailure(StatusRejected, errPostStopPrefix)
	}

	prefixes := slices.Clone(opts.Prefixes)
	// An invalid later turn must not expose earlier text or spend a grant.
	// Every prefix starts at byte zero in the same validated original.
	covered := 0
	for _, prefix := range prefixes {
		if len(prefix) <= covered || !strings.HasPrefix(opts.Original, prefix) || !validText(prefix[covered:]) {
			return turnsFailure(StatusRejected, errPostStopPrefix)
		}
		covered = len(prefix)
	}
	if covered > 0 && covered < len(opts.Original) && !validText(opts.Original[covered:]) {
		return turnsFailure(StatusRejected, errPostStopPrefix)
	}

	turns, err := NewTurns(opts.Client, opts.Generation)
	if err != nil {
		return turnsFailure(StatusRejected, err)
	}
	baseCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	checkGeneration := func() error {
		if err := baseCtx.Err(); err != nil {
			return err
		}
		if opts.CurrentGeneration() != opts.Generation {
			return errPostStopGeneration
		}
		return nil
	}
	runCtx := context.WithValue(baseCtx, postStopGenerationKey{}, checkGeneration)
	stopCancel := context.AfterFunc(runCtx, turns.Cancel)
	defer stopCancel()
	defer turns.Cancel()
	authorize := func(turn PostStopTurn) (TurnAuthorization, error) {
		if err := checkGeneration(); err != nil {
			return TurnAuthorization{}, err
		}
		grant, err := opts.Authorize(runCtx, turn)
		if err != nil {
			if runCtx.Err() != nil {
				return TurnAuthorization{}, runCtx.Err()
			}
			return TurnAuthorization{}, errPostStopGrant
		}
		if err := checkGeneration(); err != nil {
			return TurnAuthorization{}, err
		}
		return grant, nil
	}

	for i, prefix := range prefixes {
		grant, err := authorize(PostStopTurn{Round: i + 1})
		if err != nil {
			if errors.Is(err, errPostStopGeneration) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return turnsFailure(StatusFailed, err)
			}
			return turnsFailure(StatusRejected, err)
		}
		if resp, err := turns.Append(runCtx, opts.Generation, prefix, grant); err != nil {
			if runCtx.Err() != nil {
				return turnsFailure(StatusFailed, runCtx.Err())
			}
			return resp, err
		}
		if err := checkGeneration(); err != nil {
			return turnsFailure(StatusFailed, err)
		}
	}

	grant, err := authorize(PostStopTurn{Round: len(prefixes) + 1, Final: true})
	if err != nil {
		if errors.Is(err, errPostStopGeneration) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return turnsFailure(StatusFailed, err)
		}
		return turnsFailure(StatusRejected, err)
	}
	resp, err := turns.Final(runCtx, opts.Generation, opts.Original, grant)
	if err != nil {
		if runCtx.Err() != nil {
			return turnsFailure(StatusFailed, runCtx.Err())
		}
		return resp, err
	}
	if err := checkGeneration(); err != nil {
		resp.Candidate = ""
		resp.Status = StatusFailed
		resp.RejectionReason = err.Error()
		return resp, err
	}
	return resp, nil
}
