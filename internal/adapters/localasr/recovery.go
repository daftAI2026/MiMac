// [INPUT] A confirmed prefix, an unexpected local exit, and the original press.
// [OUTPUT] One fresh decoder for the unconfirmed suffix, or the original failure.
// [POS] Managed Qwen only, at Drain or when capture fills a new window. The host's existing press owns the lease.
package localasr

import (
	"context"
	"errors"
)

type pieceDecoder func(context.Context, []byte) (string, error)

type suffixAttempt struct {
	load    *workerLoad
	request workerRequest
}

func unexpectedExit(err error) bool {
	m, ok := FailureInfo(err)
	return ok && m.RequestIssued && m.ExitReason == WorkerExitReasonUnexpected && errors.Is(err, ErrWorkerExited) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

func retiredTailExit(owner *workerRequest, err error) bool {
	if owner == nil || owner.retiredTail == 0 || !errors.Is(err, ErrWorkerGenerationInvalid) {
		return false
	}
	m, ok := FailureInfo(err)
	return ok && m.RequestIssued && m.ExitReason == WorkerExitReasonContextCancelled && owner.retiredTail == m.Generation
}

// resumeSuffix never rebinds an issued request. The previous decoder cannot
// contribute more text. The new request carries only a frozen speech hint and
// press counters, never a draft, window ID or speculative parent.
func (r *Runtime) resumeSuffix(ctx context.Context, original *workerLoad, owner *workerRequest, confirmed int64, failure error) (pieceDecoder, error) {
	meta, ok := FailureInfo(failure)
	if !ok || confirmed <= 0 {
		return nil, failure
	}
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	// The selected files may have been replaced while the worker was down.
	// Re-open the manifest without selecting a new plugin or changing providers.
	plugin, err := readManifest(ctx, original.plugin.Path)
	if err != nil {
		return nil, err
	}
	if !original.matches(plugin) {
		return nil, ErrManifest
	}
	// Acquire outside mu. Reclaim may run synchronously during this call.
	release := r.acquireActivity(activityForPressStartup)
	r.mu.Lock()
	old := original
	if owner.rebound != nil {
		old = owner.rebound
	}
	exited := r.recoverable == old.generation && old.exitReason == WorkerExitReasonUnexpected
	retired := r.failedPreview == old && retiredTailExit(owner, failure)
	if ctx.Err() != nil || r.closed || r.presses != 1 || r.load != nil || r.generation != old.generation ||
		(!exited && !retired) || old.generation != meta.Generation ||
		owner.resume != nil || old.reclaimPending || old.invalidated {
		r.mu.Unlock()
		release()
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		return nil, failure
	}
	// No current load, and the original worker was reaped under mu. Startup
	// revalidates the same managed assets and shares the existing press lease.
	next, _ := r.ensureWorker(old.plugin, old.model, startupForPress, release, old.worker.backend, old.dflashEnabled)
	a := &suffixAttempt{load: next}
	a.request.priority = PriorityFinal
	a.request.recoveryFrom = old.generation
	a.request.options.Prompt = owner.options.Prompt
	a.request.options.LocalContext = owner.options.LocalContext
	a.request.options.DFlashEnabled = owner.options.DFlashEnabled
	a.request.timing = owner.timing
	a.request.audio = owner.audio
	a.request.audio.ReceivedSamples = int(confirmed)
	a.request.shortTail = owner.shortTail
	a.request.windows = owner.windows
	owner.resume = a
	r.mu.Unlock()
	return func(c context.Context, pcm []byte) (string, error) {
		return r.transcribeRequest(c, pcm, next, &a.request)
	}, nil
}
