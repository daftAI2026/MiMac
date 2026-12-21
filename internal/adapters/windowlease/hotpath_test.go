// [INPUT] Window events and synthetic focus.
// [OUTPUT] Candidate timing and lease checks.
// [POS] Window discovery tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package windowlease

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestDiscoveryTimingKeepsCandidateCountAndFixedRejectionClass(t *testing.T) {
	probe := newVisibilityTestProbe()
	baseline, err := CaptureBaseline(visibilityTestPID, func() error { return nil }, probe)
	testutil.NoError(t, err)
	probe.putWindow(visibilityTestWindowRecord(true), true)
	ctx, timing := WithTiming(context.Background(), time.Now())
	ctx = WithCandidateClassifier(ctx, func(Window) CandidateRejection { return CandidateRejectGeometry })
	lease, outcome, err := baseline.Suppress(ctx, func(Window) bool { return false }, 5*time.Millisecond, time.Millisecond, 0)
	if lease != nil || err != nil || outcome != OutcomeUnchanged {
		t.Fatalf("unmatched discovery = (lease %v, outcome %q, err %v)", lease != nil, outcome, err)
	}
	if timing.CandidateCount != 1 || !timing.Rejected(CandidateRejectGeometry) {
		t.Fatalf("candidate timing = count %d, geometry rejection %v; want 1/true", timing.CandidateCount, timing.Rejected(CandidateRejectGeometry))
	}
}

type stalledPollProbe struct {
	*visibilityTestProbe
	pollStarted chan struct{}
	resumePoll  chan struct{}
}

func (p *stalledPollProbe) WindowNumbersIncludingOffscreen(int32) (map[uint32]struct{}, error) {
	return nil, nil
}

func (p *stalledPollProbe) VisibleCandidates(int32, map[uint32]struct{}) ([]Window, error) {
	return []Window{visibilityTestWindowRecord(true)}, nil
}

func (p *stalledPollProbe) ClassifyVisibleCandidate(pid int32, windows []Window) ([]Window, error) {
	return p.Windows(pid, nil)
}

func (p *stalledPollProbe) Windows(pid int32, excluded map[uint32]struct{}) ([]Window, error) {
	close(p.pollStarted)
	<-p.resumePoll
	return p.visibilityTestProbe.Windows(pid, excluded)
}

func TestCreatedNoticeCanWriteWhilePollClassificationIsInFlight(t *testing.T) {
	p := &stalledPollProbe{newVisibilityTestProbe(), make(chan struct{}), make(chan struct{})}
	defer close(p.resumePoll)
	baseline, err := CaptureFocusProtectedBaseline(visibilityTestPID, func() error { return nil }, p)
	testutil.NoError(t, err)
	testutil.NoError(t, baseline.PrepareObservation())
	p.putWindow(visibilityTestWindowRecord(true), true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan *Lease)
	go func() {
		lease, _, _ := baseline.SuppressOnWindowCreated(ctx, visibilityTestEligible, visibilityTestEligible, time.Second, time.Hour)
		select {
		case result <- lease:
		case <-ctx.Done():
			if lease != nil {
				_ = lease.Restore(context.Background())
			}
		}
	}()
	select {
	case <-p.pollStarted:
	case <-time.After(time.Second):
		t.Fatal("poll did not start")
	}
	p.sendApplicationEvent(ApplicationEventWindowCreated)
	select {
	case lease := <-result:
		if lease == nil {
			t.Fatal("creation notice did not acquire the lease")
		}
		testutil.NoError(t, lease.Restore(context.Background()))
	case <-time.After(time.Second):
		t.Fatal("exact creation notice is waiting for the in-flight poll")
	}
}

type hotpathGuardProbe struct {
	*visibilityTestProbe
	steps []string
}

func (p *hotpathGuardProbe) WindowNumbersIncludingOffscreen(int32) (map[uint32]struct{}, error) {
	return nil, nil
}

func (p *hotpathGuardProbe) WindowForPrepaint(pid int32, element uintptr) (Window, int, bool, error) {
	window, count, found, err := p.visibilityTestProbe.WindowForPrepaint(pid, element)
	window.geometryReadAt = time.Now()
	return window, count, found, err
}

func (p *hotpathGuardProbe) ApplicationVisibility(pid int32, element uintptr) (ApplicationVisibility, error) {
	if element != 0 {
		p.steps = append(p.steps, "visibility")
	}
	return p.visibilityTestProbe.ApplicationVisibility(pid, element)
}

func (p *hotpathGuardProbe) Position(element uintptr) (Point, error) {
	p.steps = append(p.steps, "position")
	return p.visibilityTestProbe.Position(element)
}

func (p *hotpathGuardProbe) SetPosition(element uintptr, position Point) error {
	p.steps = append(p.steps, "set")
	return p.visibilityTestProbe.SetPosition(element, position)
}

func (p *hotpathGuardProbe) WatchWindow(pid int32, element uintptr) (WindowEventSource, error) {
	p.steps = append(p.steps, "watch")
	return p.visibilityTestProbe.WatchWindow(pid, element)
}

func TestFirstParkUsesOneVisibilityProofAndWatchesAfterReadback(t *testing.T) {
	p := &hotpathGuardProbe{visibilityTestProbe: newVisibilityTestProbe()}
	baseline, err := CaptureFocusProtectedBaseline(visibilityTestPID, func() error { return nil }, p)
	testutil.NoError(t, err)
	testutil.NoError(t, baseline.PrepareObservation())
	p.putWindow(visibilityTestWindowRecord(true), true)
	p.sendApplicationEvent(ApplicationEventWindowCreated)
	lease, outcome, err := baseline.SuppressWithWindowCreatedPrepaint(context.Background(), visibilityTestEligible,
		visibilityTestEligible, PollSchedule{Limit: time.Second, Interval: time.Hour}, 0)
	if err != nil || lease == nil {
		t.Fatalf("lease=%v outcome=%v err=%v", lease != nil, outcome, err)
	}
	defer lease.Restore(context.Background())
	want := []string{"visibility", "set", "position", "watch"}
	if len(p.steps) != len(want) {
		t.Fatalf("first park = %v, want %v", p.steps, want)
	}
	for i := range want {
		if p.steps[i] != want[i] {
			t.Fatalf("first park = %v, want %v", p.steps, want)
		}
	}
}

type showingRecorderProbe struct {
	*hotpathGuardProbe
	competingWindow bool
}

func (p *showingRecorderProbe) VisibleCandidates(pid int32, excluded map[uint32]struct{}) ([]Window, error) {
	rows, err := p.visibilityTestProbe.Windows(pid, excluded)
	releaseWindows(p, rows)
	for i := range rows {
		rows[i].Element = 0
	}
	if p.competingWindow && len(rows) == 1 {
		other := rows[0]
		other.ID++
		rows = append(rows, other)
	}
	return rows, err
}

func (p *showingRecorderProbe) ClassifyVisibleCandidate(int32, []Window) ([]Window, error) {
	return nil, ErrUnavailable // A second AX classification would miss the first frame.
}

func TestRecorderCanUseCreatedElementWhenItBecomesVisibleBeforeWrite(t *testing.T) {
	for _, competitor := range []bool{false, true} {
		name := "sole newly visible recorder"
		if competitor {
			name = "another window becomes visible"
		}
		t.Run(name, func(t *testing.T) {
			p := &showingRecorderProbe{&hotpathGuardProbe{visibilityTestProbe: newVisibilityTestProbe()}, competitor}
			baseline, err := CaptureFocusProtectedBaseline(visibilityTestPID, func() error { return nil }, p)
			testutil.NoError(t, err)
			testutil.NoError(t, baseline.PrepareObservation())
			p.putWindow(visibilityTestWindowRecord(false), true)
			p.windowOnScreenOnIDRead = true
			p.sendApplicationEvent(ApplicationEventWindowCreated)
			retryable := func(Window) bool { return false }
			ctx, timing := WithTiming(context.Background(), time.Now())
			lease, outcome, err := baseline.SuppressOnWindowCreatedWithRetry(ctx,
				visibilityTestEligible, visibilityTestEligible, retryable, time.Second, time.Hour)
			if competitor {
				if lease != nil || outcome != OutcomeAmbiguous || len(p.steps) != 0 || timing.VerifiedAfterShow {
					t.Fatalf("competing window: lease=%v outcome=%v err=%v writes=%v", lease != nil, outcome, err, p.steps)
				}
				return
			}
			if err != nil || lease == nil || outcome != OutcomeSuppressed || !timing.VerifiedAfterShow {
				t.Fatalf("exact recorder: lease=%v outcome=%v err=%v", lease != nil, outcome, err)
			}
			defer lease.Restore(context.Background())
			if len(p.steps) != 3 || p.steps[0] != "visibility" || p.steps[1] != "set" || p.steps[2] != "position" {
				t.Fatalf("first park = %v, want visibility proof, write and readback", p.steps)
			}
		})
	}
}

type reanchoredRecorderProbe struct {
	*visibilityTestProbe
	positionAtRegistration chan Point
}

func (p *reanchoredRecorderProbe) WindowNumbersIncludingOffscreen(int32) (map[uint32]struct{}, error) {
	return nil, nil
}

func (p *reanchoredRecorderProbe) WindowByIDWithAX(pid int32, id uint32, element uintptr) (Window, bool, error) {
	window, found, err := p.WindowByID(pid, id)
	return window, found && window.Element == element, err
}

func (p *reanchoredRecorderProbe) WatchWindow(pid int32, element uintptr) (WindowEventSource, error) {
	position, err := p.Position(element)
	if err != nil {
		return nil, err
	}
	p.positionAtRegistration <- position
	return p.visibilityTestProbe.WatchWindow(pid, element)
}

func TestPositionLeaseReparksAnEarlyReanchorBeforeRegisteringObserver(t *testing.T) {
	p := &reanchoredRecorderProbe{newVisibilityTestProbe(), make(chan Point, 1)}
	baseline, err := CaptureFocusProtectedBaseline(visibilityTestPID, func() error { return nil }, p)
	testutil.NoError(t, err)
	window := visibilityTestWindowRecord(true)
	p.putWindow(window, true)
	lease, _, err := baseline.SuppressOnWindowCreated(context.Background(), visibilityTestEligible,
		visibilityTestEligible, time.Second, time.Hour)
	if err != nil || lease == nil {
		t.Fatalf("initial park: lease=%v err=%v", lease != nil, err)
	}
	parked, err := p.Position(window.Element)
	if err != nil || parked == window.Position {
		t.Fatalf("initial position = %+v, err=%v", parked, err)
	}
	testutil.NoError(t, p.SetPosition(window.Element, window.Position))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- lease.MaintainLayout(ctx, make(chan struct{}), func(Window, Point, Point, Size, bool) ReparkDecision {
			return ReparkNow
		})
	}()
	select {
	case atRegistration := <-p.positionAtRegistration:
		if atRegistration != parked {
			t.Errorf("recorder visible at observer registration: %+v, want parked %+v", atRegistration, parked)
		}
	case <-time.After(time.Second):
		t.Error("window observer was not registered")
	}
	cancel()
	testutil.NoError(t, <-done)
}

type prepaintFocusTestProbe struct {
	*hotpathGuardProbe
	hidden bool
	front  int32
}

func (p *prepaintFocusTestProbe) PrepaintApplicationVisibility(int32) (ApplicationVisibility, error) {
	p.steps = append(p.steps, "prepaint visibility")
	return ApplicationVisibility{Hidden: p.hidden, FocusedPID: p.front}, nil
}

func (p *prepaintFocusTestProbe) ApplicationVisibility(pid int32, element uintptr) (ApplicationVisibility, error) {
	state, err := p.hotpathGuardProbe.ApplicationVisibility(pid, element)
	state.ContainsElement = false
	return state, err
}

func TestExactOffscreenNoticeCanParkBeforeApplicationWindowEnumeration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		notice bool
		shown  bool
		hidden bool
		front  int32
		move   bool
	}{
		{name: "exact offscreen notice", notice: true, front: 573, move: true},
		{name: "hidden owner", notice: true, hidden: true, front: 573},
		{name: "input method owns focus", notice: true, front: visibilityTestPID},
		{name: "notified window already visible", notice: true, shown: true, front: 573},
		{name: "polling does not have a creation notice", front: 573},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &prepaintFocusTestProbe{
				hotpathGuardProbe: &hotpathGuardProbe{visibilityTestProbe: newVisibilityTestProbe()},
				hidden:            tc.hidden,
				front:             tc.front,
			}
			b, err := CaptureFocusProtectedBaseline(visibilityTestPID, func() error { return nil }, p)
			testutil.NoError(t, err)
			window := visibilityTestWindowRecord(tc.shown)
			window.geometryReadAt = time.Now()
			p.putWindow(window, true)
			lease, outcome, err := b.moveWindow(context.Background(), window, false, tc.notice, time.Now())
			if lease != nil {
				defer lease.Restore(context.Background())
			}
			if tc.move {
				if err != nil || lease == nil || outcome != OutcomeSuppressed ||
					len(p.steps) == 0 || p.steps[0] != "prepaint visibility" {
					t.Fatalf("lease=%v outcome=%v err=%v calls=%v", lease != nil, outcome, err, p.steps)
				}
			} else if lease != nil || outcome != OutcomeUnchanged || err != ErrVisibilityConflict {
				t.Fatalf("lease=%v outcome=%v err=%v calls=%v", lease != nil, outcome, err, p.steps)
			}
		})
	}
}

func TestVisibilityAndPositionClaimsExcludeEachOtherUntilRestore(t *testing.T) {
	for _, prepaint := range []bool{false, true} {
		name := "visible"
		if prepaint {
			name = "prepaint"
		}
		t.Run(name, func(t *testing.T) {
			p := newVisibilityTestProbe()
			b := captureVisibilityTestBaseline(t, p)
			testutil.NoError(t, b.PrepareObservation())
			w := visibilityTestWindowRecord(!prepaint)
			p.putWindow(w, true)
			if prepaint {
				p.sendApplicationEvent(ApplicationEventWindowCreated)
			}
			lease, outcome, err := b.SuppressWithWindowCreatedPrepaint(context.Background(),
				visibilityTestEligible, visibilityTestEligible, time.Second, time.Hour)
			if err != nil || lease == nil {
				t.Fatalf("visibility lease: outcome=%v err=%v", outcome, err)
			}
			defer lease.Restore(context.Background())
			if claimWindow(w.OwnerPID, w.ID) {
				releaseWindow(w.OwnerPID, w.ID)
				t.Fatal("position lease could claim the hidden window")
			}
			testutil.NoError(t, lease.Restore(context.Background()))
			if !claimWindow(w.OwnerPID, w.ID) {
				t.Fatal("visibility restore kept the recorder claimed")
			}
			defer releaseWindow(w.OwnerPID, w.ID)
			if err := lease.Restore(context.Background()); err != nil || !hasActiveWindowLease(w.OwnerPID, w.ID) {
				t.Fatalf("late restore disturbed the new claim: %v", err)
			}
		})
	}
}

func TestEmptyAppConsumesQueuedRecorderBeforeVisibleScan(t *testing.T) {
	for _, visible := range []bool{false, true} {
		p := newVisibilityTestProbe()
		p.windowReadSignal = make(chan struct{}, 4)
		b := captureVisibilityTestBaseline(t, p)
		testutil.NoError(t, b.PrepareObservation())
		p.putWindow(visibilityTestWindowRecord(visible), true)
		p.sendApplicationEvent(ApplicationEventWindowCreated)
		lease, outcome, err := b.SuppressWithWindowCreatedPrepaint(context.Background(), visibilityTestEligible, visibilityTestEligible, time.Second, time.Hour)
		if err != nil || lease == nil {
			t.Fatalf("visible=%t: outcome=%s err=%v", visible, outcome, err)
		}
		testutil.NoError(t, lease.Restore(context.Background()))
		if reads := len(p.windowReadSignal); reads != 0 {
			t.Errorf("visible=%t: %d redundant scans before queued notice, outcome=%s", visible, reads, outcome)
		}
	}
}

// These costs advance synctest's virtual clock, never a real window or timer.
type timedRecorderProbe struct{ *hotpathGuardProbe }

func (p *timedRecorderProbe) WindowForPrepaint(pid int32, element uintptr) (Window, int, bool, error) {
	time.Sleep(2 * time.Millisecond)
	return p.hotpathGuardProbe.WindowForPrepaint(pid, element)
}

func (p *timedRecorderProbe) ApplicationVisibility(pid int32, element uintptr) (ApplicationVisibility, error) {
	if element != 0 {
		time.Sleep(3 * time.Millisecond)
	}
	return p.hotpathGuardProbe.ApplicationVisibility(pid, element)
}

func (p *timedRecorderProbe) SetPosition(element uintptr, position Point) error {
	time.Sleep(4 * time.Millisecond)
	return p.hotpathGuardProbe.SetPosition(element, position)
}

func (p *timedRecorderProbe) SetApplicationHidden(pid int32, hidden bool) error {
	time.Sleep(4 * time.Millisecond)
	return p.hotpathGuardProbe.SetApplicationHidden(pid, hidden)
}

func TestFirstWriteTimingTracksQueuedNoticeAcrossRecorderPaths(t *testing.T) {
	for _, path := range []string{"position", "empty app position", "hidden", "hidden on show", "hidden retry", "poll after rejected notice"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &timedRecorderProbe{&hotpathGuardProbe{visibilityTestProbe: newVisibilityTestProbe()}}
				check := func() error { return nil }
				start := time.Now()
				ctx, timing := WithTiming(context.Background(), start)
				window := visibilityTestWindowRecord(path == "hidden on show" || path == "poll after rejected notice")
				notify := func() {
					p.putWindow(window, true)
					element := window.Element
					if path == "poll after rejected notice" {
						element++
					}
					p.events.events <- ApplicationNotice{Event: ApplicationEventWindowCreated, Element: p.Retain(element), receivedAt: start.Add(-time.Millisecond)}
				}
				want := "hidden"
				if path == "position" {
					want = "position"
					b, err := CaptureFocusProtectedBaseline(visibilityTestPID, check, p)
					testutil.NoError(t, err)
					testutil.NoError(t, b.PrepareObservation())
					notify()
					lease, _, err := b.SuppressOnWindowCreatedWithRetry(ctx, visibilityTestEligible, visibilityTestEligible, func(Window) bool { return false }, time.Second, time.Hour)
					if err != nil || lease == nil {
						t.Fatalf("position: %v", err)
					}
					defer lease.Restore(ctx)
				} else {
					b, err := CaptureHiddenBaseline(visibilityTestPID, check, p)
					testutil.NoError(t, err)
					testutil.NoError(t, b.PrepareObservation())
					notify()
					p.showOnFirstHide = path == "hidden retry"
					if path == "empty app position" {
						want = "position"
					}
					compact := func(w Window) bool { return want == "hidden" && visibilityTestEligible(w) }
					hidden, parked, _, err := b.SuppressWithWindowCreatedPrepaintOrPark(ctx, compact, compact, visibilityTestEligible, time.Second, time.Hour)
					if err != nil || (hidden == nil) == (parked == nil) {
						t.Fatalf("empty baseline: %v", err)
					}
					defer hidden.Restore(ctx)
					defer parked.Restore(ctx)
				}
				if timing.Action != want || timing.ClassifyDoneUS != 2000 || timing.FocusBeginUS != 2000 || timing.FocusDoneUS != 5000 ||
					timing.SetBeginUS != 5000 || timing.SetDoneUS != 9000 || timing.ReadbackUS < 9000 {
					t.Fatalf("first write stages: %+v", timing)
				}
				if path == "poll after rejected notice" {
					if timing.ClassifyBeginUS != 2000 || timing.NoticeUS != -1 || timing.NoticeToSetUS != -1 {
						t.Fatalf("poll inherited a rejected notification: %+v", timing)
					}
				} else if timing.ClassifyBeginUS != 0 || timing.NoticeUS != -1000 || timing.NoticeToSetUS != 6000 || timing.DetectUS != -1000 {
					t.Fatalf("queued notice link: %+v", timing)
				}
			})
		})
	}
}
