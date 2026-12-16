package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/testutil"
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
	testutil.NoError(t, err)
	live.release()
}

func TestOfflineExecutionRetireBlocksReplacementUntilManualClose(t *testing.T) {
	var a offlineExecution
	r := localasr.NewRuntime(t.TempDir(), nil)
	if !a.attach(r) {
		t.Fatal("attach")
	}
	l, err := a.acquire(t.Context(), offlineManual)
	testutil.NoError(t, err)
	retired := make(chan struct{})
	go func() { a.retire(r); close(retired) }()
	select {
	case <-l.ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("manual not canceled")
	}
	if _, err := a.acquire(t.Context(), offlineLive); !errors.Is(err, errOfflineBusy) {
		t.Fatalf("retiring runtime reused: %v", err)
	}
	select {
	case <-retired:
		t.Fatal("retired before manual closed")
	default:
	}
	l.release()
	select {
	case <-retired:
	case <-time.After(2 * time.Second):
		t.Fatal("did not join manual")
	}
	next := localasr.NewRuntime(t.TempDir(), nil)
	if !a.attach(next) {
		t.Fatal("route not retired")
	}
	defer a.retire(next)
	live, err := a.acquire(t.Context(), offlineLive)
	if err != nil || live.runtime != next {
		t.Fatal(err)
	}
	live.release()
}
