// [INPUT] An optional warm snapshot and the cancellation budget for its worker.
// [OUTPUT] One terminal response or a fenced, reaped worker before final use.
// [POS] Request-scoped preview cancellation and recovery in the managed runtime.
package localasr

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// RequestPriority distinguishes regular recognition from interruptible snapshots.
type RequestPriority uint8

const (
	PriorityFinal RequestPriority = iota
	PriorityPreview
)

func (l *workerLoad) matches(plugin *Plugin) bool {
	return l.plugin.Path == plugin.Path && l.plugin.legacyDownload == plugin.legacyDownload &&
		sameManifest(l.plugin.Manifest, plugin.Manifest)
}

// Admission and final intent share mu. Previews never queue. Only a final
// may wait for requestMu, and only after dropping mu.
func (r *Runtime) tryPreview(ctx context.Context, load *workerLoad, request *workerRequest) (context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if load == nil || load != r.load || load.reclaimPending || load.epoch != request.epoch || r.finals != 0 || !r.requestMu.TryLock() {
		return ctx, false
	}
	ctx, load.cancelPreview = context.WithCancel(ctx)
	return ctx, true
}

func (r *Runtime) lockFinal(load *workerLoad) {
	r.mu.Lock()
	r.finals++
	if load != nil && load.successor != nil {
		load = load.successor
	}
	if load != nil && r.load == load {
		load.epoch++
		if load.cancelPreview != nil {
			load.cancelPreview()
		}
	}
	r.mu.Unlock()
	r.requestMu.Lock()
}

func (r *Runtime) unlockRequest(load *workerLoad, preview bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if preview {
		load.cancelPreview()
		load.cancelPreview = nil
	} else {
		r.finals--
	}
	r.requestMu.Unlock()
}

// runPreview holds requestMu until both the sole reader and the cancel writer
// have finished. Start the watchdog even if a pipe write is still blocked.
func (r *Runtime) runPreview(ctx context.Context, load *workerLoad, id string, pcm []byte, request *workerRequest, options RequestOptions) (string, bool, error) {
	w := load.worker
	sent := make(chan bool, 1)
	var timer *time.Timer
	expired := make(chan struct{})
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		timer = time.AfterFunc(request.grace, func() {
			defer close(expired)
			r.mu.Lock()
			defer r.mu.Unlock()
			r.discardPreview(load, contextError(ctx))
		})
		// The framed protocol has no cancel operation. Finish its entire frame.
		// JSON Lines v3 accepts cancel during collection and inference. It has
		// no separate ack and ignores an id that already finished.
		if <-sent && w.lines != nil {
			if err := json.NewEncoder(w.input).Encode(map[string]string{"type": "cancel", "id": id}); err != nil {
				r.mu.Lock()
				r.discardPreview(load, contextError(ctx))
				r.mu.Unlock()
			}
		}
	})
	defer func() {
		if !stop() {
			<-done
			if !timer.Stop() {
				<-expired
			}
		}
	}()
	issued, err := w.send(ctx, id, pcm, options)
	request.issued.Store(issued)
	sent <- err == nil
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return w.result(id, issued, options)
}

// Called with mu held. No retirement, pressure fence or switch of model may
// confer the right to silently rebind a final to another process.
func (r *Runtime) discardPreview(load *workerLoad, cause error) {
	if r.load != load {
		return
	}
	if load.reclaimPending {
		r.releaseWorker(errWorkerReclaimed)
		return
	}
	r.releaseWorker(cause)
	r.failedPreview = load
}

// Only an unsent final can inherit the replacement of its own failed preview.
// Recheck the fence after acquiring the synchronous host activity.
func (r *Runtime) recoverFinal(ctx context.Context, load *workerLoad, request *workerRequest) *workerLoad {
	if load == nil {
		return nil
	}
	r.mu.Lock()
	// Preview failure must never rebind an issued or replacement request.
	// Only resumeSuffix may start a new request after a confirmed exit.
	if request != nil && (request.issued.Load() || request.recoveryFrom != 0) {
		defer r.mu.Unlock()
		if request.rebound != nil {
			return request.rebound
		}
		return load
	}
	if r.failedPreview == load && ctx.Err() == nil {
		r.mu.Unlock()
		release := r.acquireActivity(activityForPressStartup)
		r.mu.Lock()
		if r.failedPreview == load && ctx.Err() == nil {
			r.ensureWorker(load.plugin, load.model, startupForPress, release, load.worker.backend, load.dflashEnabled)
		} else {
			defer release()
		}
	}
	defer r.mu.Unlock()
	if load.successor != nil && r.load == load.successor {
		if request != nil {
			request.rebound = load.successor
		}
		return load.successor
	}
	return load
}
