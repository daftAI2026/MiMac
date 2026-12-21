package main

import (
	"context"
	"errors"
)

// This preparation decorator adds no session state. The existing prepared
// resource owner closes partial resources if either preparation step fails.
type compatControlPreparedSink struct {
	xiaomiPreparedSink
	prepareControl func(context.Context) error
}

func (s *compatControlPreparedSink) Prepare(ctx context.Context) error {
	if ctx == nil {
		return errCompatRouteContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.xiaomiPreparedSink.Prepare(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.prepareControl(ctx)
}

// The source is already armed when the control handshake completes. The
// previous shortcut can still be releasing its input. Keep the same armed
// source while that PID goes idle instead of latching a failed preparation
// that would tear the device down on the next press.
func (r *compatLiveAudioRoute) checkControlIdle(ctx context.Context) error {
	err := requireCompatTargetIdle(ctx, r.inspector, r.identity, r.pid)
	if !errors.Is(err, errCompatRouteTargetBusy) || r.route != nil && r.route.sequence.Load() <= 1 {
		return err
	}
	retired, waitErr := r.waitForCapturedTargetIdle(ctx)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(waitErr, context.DeadlineExceeded):
		return errCompatRouteTargetBusy
	case waitErr != nil:
		return waitErr
	case retired:
		return errCompatRouteTargetMissing
	}
	return r.verifyCapturedTargetIdle(ctx)
}
