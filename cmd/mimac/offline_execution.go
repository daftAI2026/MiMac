// [INPUT] Recognition configuration and exclusive live, warm or manual requests.
// [OUTPUT] One model runtime with generation-bound pressure relief and first-cause cancellation.
// [POS] Process-wide offline worker ownership.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/platform/memorypressure"
)

// The process has one configured local runtime. A lease spans Open through Close, including
// cancellation cleanup. Only acquisition on a background worker can wait.
var hostOffline offlineExecution
var (
	errOfflineBusy     = errors.New("local recognition in progress")
	errOfflinePressure = errors.New("pressure_critical")
	errOfflineRetire   = errors.New("retire")
	errOfflineParent   = errors.New("parent_canceled")
)

type offlineUse uint8

const (
	offlineWarm offlineUse = iota
	offlineManual
	offlineLive
)

type offlineExecution struct {
	configMu            sync.Mutex
	resources, manifest string
	mu                  sync.Mutex
	route               *localasr.Runtime
	retiring            bool
	active              *offlineLease
	waitingLive         int
	pressureLevel       memorypressure.Level // observed state, survives route replacement
	pressurePath        string
}
type offlineLease struct {
	owner   *offlineExecution
	kind    offlineUse
	runtime *localasr.Runtime
	ctx     context.Context
	cancel  context.CancelCauseFunc
	done    chan struct{}
}

func (a *offlineExecution) attach(r *localasr.Runtime) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.route != nil || a.active != nil {
		return false
	}
	a.route = r
	return true
}

func (a *offlineExecution) acquire(ctx context.Context, kind offlineUse) (*offlineLease, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if kind == offlineLive {
		a.waitingLive++
		defer func() {
			a.waitingLive--
			// A canceled last waiter can otherwise strand the old warm model.
			if a.waitingLive == 0 && a.active == nil {
				a.releaseIdleLocked()
			}
		}()
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if a.retiring || (kind != offlineLive && a.waitingLive != 0) || (kind == offlineWarm && a.underPressure()) {
			return nil, errOfflineBusy
		}
		old := a.active
		if old == nil {
			break
		}
		if kind <= old.kind {
			return nil, errOfflineBusy
		}
		old.cancel(nil)
		a.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-old.done:
		}
		a.mu.Lock()
	}
	session, cancel := context.WithCancelCause(ctx)
	l := &offlineLease{owner: a, kind: kind, runtime: a.route, ctx: session, cancel: cancel, done: make(chan struct{})}
	a.active = l
	return l, nil
}

func (l *offlineLease) release() {
	l.cancel(nil)
	a := l.owner
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active == l {
		a.active = nil
		a.releaseIdleLocked()
		close(l.done)
	}
}

func (a *offlineExecution) cancelBackground() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l := a.active; l != nil && l.kind != offlineLive {
		l.cancel(nil)
	}
}

// Only recognition configuration replacement and process shutdown own retirement.
// The underlying Runtime also validates the loaded plugin before every reuse.
func (a *offlineExecution) configured(cfg audioRouteConfig, keep func(string) func()) (*localasr.Runtime, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	old := a.route
	if a.retiring {
		a.mu.Unlock()
		return nil, errOfflineBusy
	}
	same := old != nil && a.resources == cfg.ResourcesPath && a.manifest == cfg.AppPath
	busy := a.active != nil && a.active.kind == offlineLive
	if !same && !busy && old != nil {
		a.retiring = true
	}
	a.mu.Unlock()
	if same {
		return old, nil
	}
	if busy {
		return nil, errOfflineBusy
	}
	if old != nil {
		a.retire(old)
	}
	r := localasr.NewRuntime(cfg.ResourcesPath, keep)
	if !a.attach(r) {
		_ = r.Close()
		return nil, errOfflineBusy
	}
	a.resources, a.manifest = cfg.ResourcesPath, cfg.AppPath
	return r, nil
}

// Disable fences new leases immediately. Native teardown stays off MyGo.
func (a *offlineExecution) disable() {
	a.mu.Lock()
	r := a.route
	if r == nil || a.retiring {
		a.mu.Unlock()
		return
	}
	a.retiring = true
	a.mu.Unlock()
	go func() { a.configMu.Lock(); defer a.configMu.Unlock(); a.retire(r) }()
}

func (a *offlineExecution) shutdown() {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	r := a.route
	a.mu.Unlock()
	if r != nil {
		a.retire(r)
	}
}

func (a *offlineExecution) retire(r *localasr.Runtime) {
	a.mu.Lock()
	if a.route != r {
		a.mu.Unlock()
		return
	}
	a.retiring = true
	l := a.active
	if l != nil {
		l.cancel(errOfflineRetire)
	}
	a.mu.Unlock()
	if l != nil {
		<-l.done
	}
	_ = r.Close()
	a.mu.Lock()
	a.retiring = false
	a.route = nil
	a.mu.Unlock()
}

// Called with mu held. Explicit live and manual work keep their existing
// priorities even when a new speculative warmup is disallowed.
func (a *offlineExecution) underPressure() bool {
	return a.pressureLevel == memorypressure.Warning || a.pressureLevel == memorypressure.Critical
}

func pressureTrace(path, stage, action string) {
	if path != "" {
		appendPrivateTrace(path, audioTraceLine(time.Now(), os.Getpid(), 0, 0, 0, "offline_pressure", stage, action))
	}
}

// Bind before handing the runtime to another lease. The process join and
// trace write stay outside the admission lock and the delivery path.
func (a *offlineExecution) releaseIdleLocked() {
	if !a.underPressure() || a.retiring || a.active != nil || a.waitingLive != 0 || a.route == nil {
		return
	}
	if reclaim := a.route.BindIdleReclaim(); reclaim != nil || (a.pressureLevel == memorypressure.Warning && a.pressurePath != "") {
		go finishIdleReclaim(a.pressurePath, reclaim)
	}
}

func finishIdleReclaim(path string, reclaim func() bool) {
	if reclaim == nil {
		pressureTrace(path, "idle", "no_eligible_worker")
	} else if reclaim() {
		pressureTrace(path, "idle", "reclaimed")
	} else {
		pressureTrace(path, "idle", "superseded")
	}
}

func (a *offlineExecution) pressure(level memorypressure.Level, path string) {
	a.mu.Lock()
	r := a.route
	switch level {
	case memorypressure.Normal:
		a.pressureLevel, a.pressurePath = level, ""
		a.mu.Unlock()
		pressureTrace(path, "normal", "warm_allowed")
	case memorypressure.Warning:
		a.pressureLevel, a.pressurePath = level, path
		if a.active != nil || a.waitingLive != 0 || a.retiring {
			action := "deferred"
			if l := a.active; l != nil && l.kind == offlineWarm {
				l.cancel(nil)
				action = "warm_cancel_requested"
			}
			a.mu.Unlock()
			pressureTrace(path, "warn", action)
			return
		}
		var reclaim func() bool
		if r != nil {
			reclaim = r.BindIdleReclaim()
		}
		a.mu.Unlock()
		pressureTrace(path, "warn", "reclaim_idle")
		finishIdleReclaim(path, reclaim)
	case memorypressure.Critical:
		a.pressureLevel, a.pressurePath = level, path
		interrupted := false
		if l := a.active; l != nil && l.ctx.Err() == nil {
			l.cancel(errOfflinePressure)
			interrupted = errors.Is(context.Cause(l.ctx), errOfflinePressure)
		}
		// Capture the load before release can hand this runtime to another press.
		// Reaping the child must not hold the host admission lock.
		var reclaim func()
		if r != nil {
			reclaim = r.BindReclaim()
		}
		a.mu.Unlock()
		if interrupted {
			pressureTrace(path, "critical", "pressure_critical")
		} else {
			pressureTrace(path, "critical", "reclaim")
		}
		if reclaim != nil {
			reclaim()
		}
	default:
		a.mu.Unlock()
	}
}

// Snapshot before release, which also cancels the context on a normal Close.
func (l *offlineLease) failure(err error) error {
	if err == nil || l.ctx.Err() == nil {
		return err
	}
	cause := context.Cause(l.ctx)
	if l.ctx.Err() == context.Canceled && cause != errOfflinePressure && cause != errOfflineRetire {
		cause = errOfflineParent
	}
	if errors.Is(err, cause) {
		return err
	}
	return errors.Join(err, cause)
}

func (a *offlineExecution) watchPressure() func() {
	path := audioSessionTracePath()
	stop, err := memorypressure.Watch(func(level memorypressure.Level) { a.pressure(level, path) })
	if err != nil {
		log.Printf("local ASR: pressure watcher unavailable: %v", err)
		return func() {}
	}
	return stop
}

type leasedRecognizer struct {
	localRecognizer
	lease *offlineLease
}

func (l *leasedRecognizer) SetPartialHandler(fn func(string, string)) error {
	if partial, ok := l.localRecognizer.(localPartialRecognizer); ok {
		return partial.SetPartialHandler(fn)
	}
	return nil
}

func (l *leasedRecognizer) Drain(ctx context.Context) error {
	return l.lease.failure(l.localRecognizer.Drain(ctx))
}

func (l *leasedRecognizer) Close() error {
	if err := l.localRecognizer.Close(); err != nil {
		return err
	}
	l.lease.release()
	return nil
}

func (a *offlineExecution) recorded(ctx context.Context, resources string, plugin *localasr.Plugin, pcm []int16, draft bool) (dictationFinal, error) {
	l, err := a.acquire(ctx, offlineManual)
	if err != nil {
		return dictationFinal{}, err
	}
	defer l.release()
	runtime := l.runtime
	if runtime == nil {
		runtime = localasr.NewRuntime(resources, mygo.Power.KeepRunning)
		defer runtime.Close()
	}
	sink, err := runtime.OpenVerifiedWithOptions(l.ctx, plugin, localasr.RequestOptions{DFlashEnabled: draft})
	if err != nil {
		return dictationFinal{}, l.failure(err)
	}
	defer sink.Close()
	if err = sink.WriteRecording(pcm); err != nil {
		return dictationFinal{}, err
	}
	drain, cancel := context.WithTimeout(l.ctx, localasr.DrainTimeout)
	defer cancel()
	if err = sink.Drain(drain); err != nil {
		return dictationFinal{}, l.failure(err)
	}
	text, err := sink.FinalText()
	return dictationFinal{text: text}, l.failure(errors.Join(err, l.ctx.Err()))
}
