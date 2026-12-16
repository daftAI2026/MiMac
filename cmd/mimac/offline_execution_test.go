package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/localasr"
)

func TestOfflineExecutionLivePreemptsAndJoins(t *testing.T) {
	for _, attached := range []bool{false, true} {
		var a offlineExecution
		r := localasr.NewRuntime(t.TempDir(), nil)
		if attached {
			if !a.attach(r) {
				t.Fatal("attach")
			}
		}
		manual, err := a.acquire(t.Context(), offlineManual)
		if err != nil || (manual.runtime == r) != attached {
			t.Fatal(err)
		}
		if _, err = a.acquire(t.Context(), offlineManual); !errors.Is(err, errOfflineBusy) {
			t.Fatal(err)
		}
		a.cancelBackground()
		select {
		case <-manual.ctx.Done():
		default:
			t.Fatal("manual not canceled")
		}
		opened := make(chan *offlineLease, 1)
		go func() { lease, _ := a.acquire(t.Context(), offlineLive); opened <- lease }()
		select {
		case <-opened:
			t.Fatal("live raced manual close")
		case <-time.After(time.Millisecond * 10):
		}
		manual.release()
		live := <-opened
		if live == nil {
			t.Fatal("lost live")
		}
		if _, err = a.acquire(t.Context(), offlineManual); !errors.Is(err, errOfflineBusy) {
			t.Fatal(err)
		}
		a.cancelBackground()
		if live.ctx.Err() != nil {
			t.Fatal("canceled active live press")
		}
		live.release()
		if attached {
			a.retire(r)
		}
	}
}

func TestOfflineExecutionWarmupAndCanceledWaiter(t *testing.T) {
	var a offlineExecution
	warm, _ := a.acquire(t.Context(), offlineWarm)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := a.acquire(ctx, offlineLive); done <- err }()
	<-warm.ctx.Done()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	warm.release()
	live, err := a.acquire(t.Context(), offlineLive)
	if err != nil {
		t.Fatal(err)
	}
	live.release()
}
