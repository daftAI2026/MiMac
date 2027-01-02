// [INPUT]: 调用方冻结的本句定稿、术语、模式、授权与取消信号。
// [OUTPUT]: 单候选适配器契约和不含正文的状态码。
// [POS]: 听写定稿与可选润色后端之间的边界。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

// Package textpolish proposes a single, validated edit to a completed dictation.
// The caller owns consent, cancellation, the original text and any delivery.
package textpolish

import "context"

// Mode selects the authorized route. The zero value and unknown modes are off.
type Mode string

const (
	ModeOff               Mode = ""
	ModeManualConfirmOnly Mode = "manual_confirm_only"
	ModeAutoLocal         Mode = "auto_local"
	ModeAutoCloudExplicit Mode = "auto_cloud_explicit"
)

// Request is a read-only snapshot for one call. ScopedTerms may only contain
// literal matches in RawText. Authorization must be fresh for this endpoint.
type Request struct {
	dictation            bool // Set only by PolishDictation.
	RawText              string
	ScopedTerms          []string
	Mode                 Mode
	ExplicitlyAuthorized bool
}

type Status string

const (
	StatusAccepted Status = "accepted"
	StatusRejected Status = "rejected"
	StatusFailed   Status = "failed"
)

// Response contains text only on acceptance. Reasons are local codes, never
// free-form server output. Rejections and failures both return a non-nil error.
type Response struct {
	Candidate       string
	Status          Status
	FinishReason    string
	RejectionReason string
	LatencyMS       int64
}

type Polisher interface {
	Polish(ctx context.Context, req Request) (Response, error)
}
