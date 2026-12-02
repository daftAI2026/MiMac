package windowlease

import (
	"context"
	"testing"
	"time"
)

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
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatal(err)
	}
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
		if err := lease.Restore(context.Background()); err != nil {
			t.Fatal(err)
		}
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
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatal(err)
	}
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
