package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"mimac.local/mimac/internal/bridge"
	"mimac.local/mimac/internal/platform/audioroute"
	"mimac.local/mimac/internal/testutil"
	"mimac.local/mimac/internal/voicetools"
)

type orderedControlSink struct {
	compatRouteTestSink
	order *[]string
	err   error
}

func (s *orderedControlSink) Prepare(context.Context) error {
	*s.order = append(*s.order, "sink-prepare")
	return s.err
}

func TestControlPreparationFollowsSinkAndCannotHideFailure(t *testing.T) {
	want := errors.New("control service not ready")
	for _, sinkFails := range []bool{false, true} {
		order := []string{}
		base := &orderedControlSink{order: &order}
		if sinkFails {
			base.err = want
		}
		sink := &compatControlPreparedSink{xiaomiPreparedSink: base, prepareControl: func(context.Context) error { order = append(order, "control-prepare"); return want }}
		if err := sink.Prepare(context.Background()); !errors.Is(err, want) {
			t.Fatalf("failure hidden: %v", err)
		}
		expected := []string{"sink-prepare"}
		if !sinkFails {
			expected = append(expected, "control-prepare")
		}
		if !reflect.DeepEqual(order, expected) {
			t.Fatalf("order %v, want %v", order, expected)
		}
		if err := sink.Close(); err != nil || base.closes() != 1 {
			t.Fatalf("partial sink not closeable: %v", err)
		}
	}
}

func TestControlPreparationCancellationDoesNotCallService(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sink := &compatControlPreparedSink{xiaomiPreparedSink: &compatRouteTestSink{}, prepareControl: func(context.Context) error { t.Fatal("service called after cancellation"); return nil }}
	if err := sink.Prepare(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v", err)
	}
}

func TestCompatRouteWaitsForControlBeforePublishingResources(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	route, _, _, _, _, _, _ := compatRouteTestFixtureForTarget(t, doubaoAudioRouteTarget(), nil, nil, nil, nil, func(deps *compatAudioRouteDependencies, _ *compatRouteTestInspector) {
		deps.prepareControl = func(ctx context.Context, _ voicetools.Locator, pid int32) error {
			if pid != 42 {
				t.Errorf("PID %d", pid)
			}
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	testutil.NoError(t, route.Start())
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("control hook was not called")
	}
	if route.Ready() {
		t.Fatal("resources ready before control service")
	}
	close(release)
	waitXiaomiRoute(t, route.Ready)
	testutil.NoError(t, route.Close(context.Background()))
}

func TestOnlyDoubaoOptsIntoControlServicePreparation(t *testing.T) {
	if d := defaultDoubaoAudioRouteDependencies(); d.prepareControl == nil || d.checkControl == nil {
		t.Fatal("Doubao control service preparation is not connected")
	}
	if d := defaultCompatAudioRouteDependencies(); d.prepareControl != nil || d.checkControl != nil {
		t.Fatal("other tools inherited Doubao-specific preparation")
	}
}

func TestCompatControlPreparationFailureOwnsAndClosesPartialResources(t *testing.T) {
	for _, mode := range []string{"cancel", "failure", "generation"} {
		t.Run(mode, func(t *testing.T) {
			entered, cancelObserved := make(chan struct{}), make(chan struct{})
			want := errors.New("controller preparation failed")
			var captured *compatRouteTestIdentity
			route, inspector, _, owner, requests, source, sink := compatRouteTestFixtureForTarget(t, doubaoAudioRouteTarget(), nil, nil, nil, nil, func(deps *compatAudioRouteDependencies, _ *compatRouteTestInspector) {
				capture := deps.captureIdentity
				deps.captureIdentity = func(pid int32, executable string) (compatProcessIdentity, error) {
					id, err := capture(pid, executable)
					captured = id.(*compatRouteTestIdentity)
					return id, err
				}
				deps.prepareControl = func(ctx context.Context, _ voicetools.Locator, _ int32) error {
					close(entered)
					switch mode {
					case "cancel":
						<-ctx.Done()
						close(cancelObserved)
						return ctx.Err()
					case "generation":
						captured.setError(want)
						return nil
					default:
						return want
					}
				}
			})
			testutil.NoError(t, route.Start())
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("control hook not entered")
			}
			if mode != "cancel" {
				waitXiaomiRoute(t, func() bool { return route.Error() != nil })
				if !errors.Is(route.Error(), want) {
					t.Fatalf("preparation error = %v", route.Error())
				}
			}
			if route.Ready() {
				t.Fatal("failed preparation published Ready")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			testutil.NoError(t, route.Close(ctx))
			if mode == "cancel" {
				select {
				case <-cancelObserved:
				default:
					t.Fatal("hook never observed cancellation")
				}
			}
			_, closed := owner.counts()
			if source.closes() != 1 || sink.closes() != 1 || closed != 1 {
				t.Fatalf("partial cleanup source/sink/owner = %d/%d/%d", source.closes(), sink.closes(), closed)
			}
			_, _, _, waits, _ := inspector.snapshot()
			if waits != 0 || len(requests.snapshot()) != 0 {
				t.Fatalf("failed preparation touched receiver or selection: %d/%d", waits, len(requests.snapshot()))
			}
		})
	}
}

func TestColdDoubaoApplicationPreparesControlBeforeFirstAudioClient(t *testing.T) {
	called := make(chan struct{}, 1)
	route, _, _, _, requests, source, sink := compatRouteTestFixtureForTarget(t, doubaoAudioRouteTarget(), nil, nil, nil, nil, func(deps *compatAudioRouteDependencies, base *compatRouteTestInspector) {
		base.processes, base.input = nil, audioroute.ProcessInput{PID: 42}
		*deps = withCompatApplicationInspector(*deps, compatDoubaoBundleID, "/Applications/Test.app", "/Applications/Test.app/Contents/MacOS/Test")
		wrapped := deps.newInspector
		deps.newInspector = func() (compatAudioInspector, error) {
			inspector, err := wrapped()
			if err != nil {
				return nil, err
			}
			inspector.(*compatApplicationInspector).resolve = func(context.Context) (int32, error) { return 42, nil }
			return inspector, nil
		}
		deps.prepareControl = func(context.Context, voicetools.Locator, int32) error { called <- struct{}{}; return nil }
	})
	testutil.NoError(t, route.Start())
	waitXiaomiRoute(t, route.Ready)
	select {
	case <-called:
	default:
		t.Fatal("cold app skipped control preparation")
	}
	if len(requests.snapshot()) != 0 {
		t.Fatal("preparation changed target selection")
	}
	testutil.NoError(t, route.Close(context.Background()))
	if source.closes() != 1 || sink.closes() != 1 {
		t.Fatal("cold partial resources were not released once")
	}
}

func TestCompatControlFirstPreparationRejectsBusyWithoutPolling(t *testing.T) {
	route, inspector, _, owner, requests, _, _ := compatRouteTestFixtureForTarget(t,
		doubaoAudioRouteTarget(), nil, nil, nil, nil, func(deps *compatAudioRouteDependencies, i *compatRouteTestInspector) {
			deps.prepareControl = func(context.Context, voicetools.Locator, int32) error {
				i.setRunning(true)
				return nil
			}
		})
	defer func() {
		inspector.setRunning(false)
		closeCompatRouteForTest(t, route)
	}()
	_, _, _, _, before := inspector.snapshot()
	testutil.NoError(t, route.Start())
	waitXiaomiRoute(t, func() bool { return route.Ready() || route.Error() != nil })
	_, _, _, _, after := inspector.snapshot()
	if route.Ready() || !errors.Is(route.Error(), errCompatRouteTargetBusy) || after-before != 1 {
		t.Fatalf("first check: ready=%t err=%v probes=%d", route.Ready(), route.Error(), after-before)
	}
	if opened, closed := owner.counts(); opened != 1 || closed != 0 || len(requests.snapshot()) != 0 {
		t.Fatalf("sources=%d owner closes=%d selection requests=%d", opened, closed, len(requests.snapshot()))
	}
}

func TestCompatControlRearmsWhilePreviousReceiverReleasesInput(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		persistent, changed, cancelWait bool
	}{
		{name: "idle after first busy snapshot"},
		{name: "persistent busy", persistent: true},
		{name: "identity changed", changed: true},
		{name: "cancel during recheck", cancelWait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route, inspector, identity, owner, requests, source, sink := compatRouteTestFixtureForTarget(t,
				doubaoAudioRouteTarget(), nil, nil, nil, nil, func(deps *compatAudioRouteDependencies, _ *compatRouteTestInspector) {
					if tc.cancelWait {
						deps.idleTimeout, deps.idlePoll = 5*time.Second, time.Second
					}
					deps.prepareControl = func(context.Context, voicetools.Locator, int32) error { return nil }
				})
			defer func() {
				inspector.setRunning(false)
				identity.setError(nil)
				closeCompatRouteForTest(t, route)
			}()
			testutil.NoError(t, route.Start())
			waitXiaomiRoute(t, route.Ready)
			testutil.NoError(t, route.BeforeStart(context.Background()))
			first, err := route.Prepare(context.Background(), xiaomiRouteSessionToken(t, 7))
			testutil.NoError(t, err)
			inspector.setRunning(true)
			_, _, _, _, start := inspector.snapshot()
			closeXiaomiResources(t, first)
			waitXiaomiRoute(t, func() bool {
				_, _, _, _, n := inspector.snapshot()
				if tc.cancelWait {
					return n >= start+2 || route.Error() != nil
				}
				return n > start
			})
			if route.Ready() {
				t.Fatal("published resources while previous input still active")
			}
			if tc.cancelWait {
				testutil.NoError(t, route.Error(), "failed before recheck cancellation")
				// Cancel preparation while the receiver is still busy. The
				// selection lease is restored separately by the outer Close.
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				testutil.NoError(t, route.route.Close(ctx))
				if opened, closed := owner.counts(); opened != 2 || closed != 1 || source.closes() != 2 || sink.closes() != 2 || route.Ready() || len(requests.snapshot()) != 1 {
					t.Fatalf("cancel: sources=%d owner closes=%d source/sink closes=%d/%d ready=%t requests=%d",
						opened, closed, source.closes(), sink.closes(), route.Ready(), len(requests.snapshot()))
				}
				return
			}
			changed := errors.New("changed receiver identity")
			if tc.changed {
				identity.setError(changed)
			}
			if !tc.persistent {
				inspector.setRunning(false)
			}
			waitXiaomiRoute(t, func() bool { return route.Ready() || route.Error() != nil })
			var want error
			if tc.persistent {
				want = errCompatRouteTargetBusy
			}
			if tc.changed {
				want = changed
			}
			if !errors.Is(route.Error(), want) || route.Ready() != (want == nil) {
				t.Fatalf("ready=%t err=%v want=%v", route.Ready(), route.Error(), want)
			}
			if opened, closed := owner.counts(); opened != 2 || closed != 0 || len(requests.snapshot()) != 1 {
				t.Fatalf("sources=%d owner closes=%d selection requests=%d", opened, closed, len(requests.snapshot()))
			}
			if route.Ready() {
				testutil.NoError(t, route.BeforeStart(context.Background()))
				if len(requests.snapshot()) != 2 {
					t.Fatal("next press did not use the same route")
				}
			}
		})
	}
}

func TestPreparedControlBoundToReceiverAndFrozenRevision(t *testing.T) {
	plan := voiceAudioTestPlan(t, bridge.ActionTap, bridge.RequestToggle, bridge.RequestNone, "RightOption")
	rejected := errors.New("action no longer prepared")
	called := 0
	route, _, _, _, requests, _, _ := compatRouteTestFixtureForTarget(t, doubaoAudioRouteTarget(), nil, nil, nil, nil, func(d *compatAudioRouteDependencies, _ *compatRouteTestInspector) {
		d.prepareControl = func(context.Context, voicetools.Locator, int32) error { return nil }
		d.checkControl = func(got bridge.ActionPlan, revision uint64) error {
			called++
			if !sameActionPlan(got, plan) || revision != 9 {
				t.Fatalf("lost frozen plan or route revision: %v %d", got, revision)
			}
			return rejected
		}
	})
	c := newLiveAudioConnection(func(context.Context) (liveAudioRoute, error) { return route, nil })
	defer func() { testutil.NoError(t, c.Close(context.Background())) }()
	waitXiaomiRoute(t, c.Ready)
	s := new(shell)
	if err := s.checkPreparedControl(c, recognitionIdentity{tool: "voice-doubao", revision: 9}, plan); !errors.Is(err, rejected) || called != 1 || len(requests.snapshot()) != 0 {
		t.Fatalf("control gate: err=%v calls=%d requests=%d", err, called, len(requests.snapshot()))
	}
}
