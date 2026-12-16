package main

import (
	"context"
	"errors"
	"log"
	"sync"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/platform/memorypressure"
)

// The process has one local route. A lease spans Open through Close, including
// cancellation cleanup. Only acquisition on a background worker can wait.
var hostOffline offlineExecution
var errOfflineBusy = errors.New("local recognition in progress")

type offlineUse uint8

const (
	offlineWarm offlineUse = iota
	offlineManual
	offlineLive
)

type offlineExecution struct {
	mu          sync.Mutex
	route       *localasr.Runtime
	retiring    bool
	active      *offlineLease
	waitingLive int
}
type offlineLease struct {
	owner   *offlineExecution
	kind    offlineUse
	runtime *localasr.Runtime
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
}

func (a *offlineExecution) attach(r *localasr.Runtime) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.route != nil {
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
		defer func() { a.waitingLive-- }()
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if a.retiring || kind != offlineLive && a.waitingLive != 0 {
			return nil, errOfflineBusy
		}
		old := a.active
		if old == nil {
			break
		}
		if kind <= old.kind {
			return nil, errOfflineBusy
		}
		old.cancel()
		a.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-old.done:
		}
		a.mu.Lock()
	}
	session, cancel := context.WithCancel(ctx)
	l := &offlineLease{owner: a, kind: kind, runtime: a.route, ctx: session, cancel: cancel, done: make(chan struct{})}
	a.active = l
	return l, nil
}

func (l *offlineLease) release() {
	l.cancel()
	a := l.owner
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.active == l {
		a.active = nil
		close(l.done)
	}
}

func (a *offlineExecution) cancelBackground() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l := a.active; l != nil && l.kind != offlineLive {
		l.cancel()
	}
}

// Called by the route's existing device-close worker, never on MyGo.
func (a *offlineExecution) retire(r *localasr.Runtime) {
	a.mu.Lock()
	if a.route != r {
		a.mu.Unlock()
		return
	}
	a.retiring = true
	l := a.active
	if l != nil {
		l.cancel()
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

func (a *offlineExecution) watchPressure() func() {
	stop, err := memorypressure.Watch(func(memorypressure.Level) {
		a.mu.Lock()
		r := a.route
		if l := a.active; l != nil {
			l.cancel()
		}
		a.mu.Unlock()
		if r != nil {
			r.Reclaim()
		}
	})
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

func (l *leasedRecognizer) Close() error {
	defer l.lease.release()
	return l.localRecognizer.Close()
}

func (a *offlineExecution) recorded(ctx context.Context, resources string, plugin *localasr.Plugin, pcm []int16) (dictationFinal, error) {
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
	sink, err := runtime.OpenVerified(l.ctx, plugin)
	if err != nil {
		return dictationFinal{}, err
	}
	defer sink.Close()
	if err = sink.TryWrite(pcm); err != nil {
		return dictationFinal{}, err
	}
	drain, cancel := context.WithTimeout(l.ctx, localasr.DrainTimeout)
	defer cancel()
	if err = sink.Drain(drain); err != nil {
		return dictationFinal{}, err
	}
	text, err := sink.FinalText()
	return dictationFinal{text: text}, errors.Join(err, l.ctx.Err())
}
