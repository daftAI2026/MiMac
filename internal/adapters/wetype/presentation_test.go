// [INPUT] Synthetic window metadata.
// [OUTPUT] Eligibility and rejection categories.
// [POS] Prompt classification tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package wetype

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mimac.local/mimac/internal/adapters/windowlease"
	"mimac.local/mimac/internal/testutil"
)

func TestWeTypeSuppressesOnlyTheSessionNewVoiceWindowAndRestoresIt(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	negative := testWeTypeWindow(34554, pid, 510, 32, true, []string{"AXButton", "AXImage", "AXStaticText"})
	negative.Position = windowlease.Point{X: 676, Y: 321}
	negative.Frame.Origin = negative.Position
	probe.windows[34554] = negative
	identityValid := true
	identityCheck := func() error {
		if !identityValid {
			return errors.New("process identity changed")
		}
		return nil
	}
	baseline, err := windowlease.CaptureBaseline(pid, identityCheck, probe)
	testutil.NoError(t, err)
	probe.windows[52574] = testWeTypeWindow(52574, pid, 200, 130, true, nil)
	wrapped := &RecordingBarBaseline{inner: baseline}
	lease, outcome, err := wrapped.Suppress(context.Background())
	if err != nil || outcome != windowlease.OutcomeSuppressed || lease == nil {
		t.Fatalf("Suppress() = (lease=%v, outcome=%q, err=%v), want a suppressed lease", lease != nil, outcome, err)
	}
	if got := probe.windows[52574].Position; got != (windowlease.Point{X: -1000000, Y: -1000000}) {
		t.Fatalf("parked position = %+v, want the shared offscreen position", got)
	}
	if probe.windows[34554].Position != (windowlease.Point{X: 676, Y: 321}) {
		t.Fatalf("preexisting candidate moved to %+v", probe.windows[34554].Position)
	}
	if err := lease.Restore(context.Background()); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if got := probe.windows[52574].Position; got != (windowlease.Point{X: 860, Y: 980}) {
		t.Fatalf("restored position = %+v, want original position", got)
	}
}

func TestWeTypePromptUsesPerWindowLeaseForEmptyApp(t *testing.T) {
	baseline := captureWeTypePromptBaseline(t, newRecordingProbe())
	if baseline.window == nil {
		t.Fatal("empty-app prompt did not capture a focus-protected per-window baseline")
	}
}

func TestWeTypeEmptyVisibleAppSelectsLeaseByInitialRecorderLayout(t *testing.T) {
	const pid = int32(4162)
	for _, tc := range []struct {
		name                         string
		size                         windowlease.Size
		children                     []string
		positionWrites, hiddenWrites int
	}{
		{name: "compact recorder", size: compactRecordingSize, hiddenWrites: 1},
		{name: "expanded recorder", size: expandedRecordingSize, positionWrites: 1},
		{name: "voice text", size: windowlease.Size{Width: 254, Height: 130}, positionWrites: 1},
		{name: "candidates", size: expandedRecordingSize, children: []string{"AXTable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := newRecordingProbe()
			baseline, err := windowlease.CaptureHiddenBaseline(pid, func() error { return nil }, probe)
			testutil.NoError(t, err)
			window := testWeTypeWindow(52574, pid, tc.size.Width, tc.size.Height, true, tc.children)
			probe.setWindow(window)
			lease, outcome, err := (&RecordingBarVisibilityBaseline{inner: baseline}).Suppress(context.Background())
			testutil.NoError(t, err)
			if got := probe.writeCount(); got != tc.positionWrites {
				t.Errorf("position writes = %d, want %d", got, tc.positionWrites)
			}
			if got := probe.visibilityWriteCount(); got != tc.hiddenWrites {
				t.Errorf("application visibility writes = %d, want %d", got, tc.hiddenWrites)
			}
			if tc.positionWrites+tc.hiddenWrites == 0 {
				if lease != nil || outcome != windowlease.OutcomeUnchanged {
					t.Fatalf("candidate returned lease=%T, outcome=%s", lease, outcome)
				}
				return
			}
			if lease == nil || outcome != windowlease.OutcomeSuppressed {
				t.Fatalf("recorder returned lease=%T, outcome=%s", lease, outcome)
			}
			testutil.NoError(t, lease.Restore(context.Background()))
			if probe.window(window.ID).Position != window.Position || probe.hidden ||
				probe.writeCount() != 2*tc.positionWrites || probe.visibilityWriteCount() != 2*tc.hiddenWrites {
				t.Fatalf("restore: position=%v hidden=%t writes=%d/%d", probe.window(window.ID).Position, probe.hidden, probe.writeCount(), probe.visibilityWriteCount())
			}
		})
	}
}

func TestWeTypeEmptyAppParksNewNonCompactPromptBeforeShow(t *testing.T) {
	const pid = int32(4162)
	for _, size := range []windowlease.Size{expandedRecordingSize, {Width: 254, Height: 130}} {
		probe := newRecordingProbe()
		baseline, err := windowlease.CaptureHiddenBaseline(pid, func() error { return nil }, probe)
		testutil.NoError(t, err)
		testutil.NoError(t, baseline.PrepareObservation())
		window := testWeTypeWindow(52575, pid, size.Width, size.Height, true, nil)
		window.OnScreen = false
		probe.setWindow(window)
		probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, window.Element)
		lease, outcome, err := (&RecordingBarVisibilityBaseline{inner: baseline}).Suppress(context.Background())
		if err != nil || lease == nil || outcome != windowlease.OutcomeSuppressed || probe.writeCount() != 1 || probe.visibilityWriteCount() != 0 {
			t.Errorf("size=%v lease=%T outcome=%v err=%v position=%d hidden=%d", size, lease, outcome, err, probe.writeCount(), probe.visibilityWriteCount())
		}
		if lease != nil {
			testutil.NoError(t, lease.Restore(context.Background()))
			if probe.window(window.ID).Position != window.Position || probe.writeCount() != 2 || probe.releaseCount(window.Element) != 2 {
				t.Errorf("prepaint restore: position=%v writes=%d releases=%d", probe.window(window.ID).Position, probe.writeCount(), probe.releaseCount(window.Element))
			}
		}
	}
}

func TestWeTypePromptReturnsNoLeaseWhenDiscoveryIsCancelled(t *testing.T) {
	baseline := captureWeTypePromptBaseline(t, newRecordingProbe())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lease, outcome, err := baseline.Suppress(ctx)
	if lease != nil || outcome != windowlease.OutcomeCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled discovery returned lease=%t outcome=%v err=%v", lease != nil, outcome, err)
	}
}

func TestWeTypePromptParksOnlyTheNewRecorderAndRestoresIt(t *testing.T) {
	for _, origin := range []windowlease.Point{{X: -640, Y: -360}, {}, {X: 676, Y: 321}, {X: 2400.5, Y: -950.25}} {
		checkWeTypeRecorderOrigin(t, origin)
	}
}

func checkWeTypeRecorderOrigin(t *testing.T, origin windowlease.Point) {
	t.Helper()
	const pid = int32(4162)
	probe := newRecordingProbe()
	candidate := testWeTypeWindow(34554, pid, 510, 32, true, []string{"AXButton", "AXImage", "AXStaticText"})
	candidate.Position = windowlease.Point{X: 676, Y: 321}
	candidate.Frame.Origin = candidate.Position
	probe.setWindow(candidate)

	baseline := captureWeTypePromptBaseline(t, probe)
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatalf("PrepareObservation() error = %v", err)
	}
	recorder := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	recorder.OnScreen = false
	recorder.Position = origin
	recorder.Frame.Origin = recorder.Position
	probe.setWindow(recorder)
	probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, recorder.Element)

	suppression, outcome, err := baseline.Suppress(context.Background())
	lease, ok := suppression.(*RecordingBarSuppression)
	if err != nil || outcome != windowlease.OutcomeSuppressed || !ok {
		t.Fatalf("Suppress() = (lease=%T, outcome=%q, err=%v), want the exact new recorder parked", suppression, outcome, err)
	}
	if got := probe.window(recorder.ID).Position; got != (windowlease.Point{X: -1000000, Y: -1000000}) {
		t.Fatalf("recording AXPosition = %+v, want its off-screen park", got)
	}
	if got := probe.window(candidate.ID).Position; got != candidate.Position {
		t.Fatalf("candidate AXPosition = %+v, want unchanged %+v", got, candidate.Position)
	}
	if got := probe.visibilityWriteCount(); got != 0 {
		t.Fatalf("app-wide AXHidden writes = %d, want zero", got)
	}
	if err := lease.Lease.Restore(context.Background()); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if got := probe.window(recorder.ID).Position; got != recorder.Position {
		t.Fatalf("recording AXPosition after restore = %+v, want original %+v", got, recorder.Position)
	}
	if got := probe.window(candidate.ID).Position; got != candidate.Position {
		t.Fatalf("candidate AXPosition after restore = %+v, want unchanged %+v", got, candidate.Position)
	}
	if got := probe.visibilityWriteCount(); got != 0 {
		t.Fatalf("app-wide AXHidden writes after restore = %d, want zero", got)
	}
}

func TestWeTypePromptRestoreDoesNotOverrideUserMove(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	baseline := captureWeTypePromptBaseline(t, probe)
	recorder := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	probe.setWindow(recorder)
	suppression, outcome, err := baseline.Suppress(context.Background())
	lease, ok := suppression.(*RecordingBarSuppression)
	if err != nil || outcome != windowlease.OutcomeSuppressed || !ok {
		t.Fatalf("Suppress() = (lease=%T, outcome=%q, err=%v), want the exact recorder parked", suppression, outcome, err)
	}

	userPosition := windowlease.Point{X: 744, Y: 408}
	moved := probe.window(recorder.ID)
	moved.Position = userPosition
	moved.Frame.Origin = userPosition
	probe.setWindow(moved)
	if err := lease.Lease.Restore(context.Background()); !errors.Is(err, windowlease.ErrMovedByUser) {
		t.Fatalf("Restore() after user move = %v, want ErrMovedByUser", err)
	}
	if got := probe.window(recorder.ID).Position; got != userPosition {
		t.Fatalf("recording AXPosition after user move = %+v, want preserved %+v", got, userPosition)
	}
	if got := probe.visibilityWriteCount(); got != 0 {
		t.Fatalf("app-wide AXHidden writes = %d, want zero", got)
	}
}

func TestWeTypeFastNextPressPrepaintsOnlyNewWindowWhileOldRecorderRemains(t *testing.T) {
	for _, tc := range []struct {
		name string
		size windowlease.Size
	}{
		{"compact", compactRecordingSize},
		{"expanded", expandedRecordingSize},
		{"voice text", windowlease.Size{Width: 254, Height: 130}},
	} {
		t.Run(tc.name, func(t *testing.T) { testNewWeTypePromptBeforeDisplay(t, tc.size) })
	}
}

func testNewWeTypePromptBeforeDisplay(t *testing.T, size windowlease.Size) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	old := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	probe.setWindow(old)
	baseline := captureWeTypePromptBaseline(t, probe)
	if baseline.window == nil {
		t.Fatal("busy-app prompt did not capture a focus-protected per-window baseline")
	}
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatalf("PrepareObservation() error = %v", err)
	}
	newWindow := testWeTypeWindow(52575, pid, size.Width, size.Height, true, nil)
	newWindow.OnScreen = false
	newWindow.Position = windowlease.Point{X: -640, Y: -360}
	newWindow.Frame.Origin = newWindow.Position
	probe.setWindow(newWindow)
	probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, newWindow.Element)
	suppression, outcome, err := baseline.Suppress(context.Background())
	lease, ok := suppression.(*RecordingBarSuppression)
	if err != nil || outcome != windowlease.OutcomeSuppressed || !ok {
		t.Fatalf("Suppress() = (lease=%T, outcome=%q, err=%v), want the new recorder parked", suppression, outcome, err)
	}
	if got := probe.window(old.ID).Position; got != old.Position {
		t.Fatalf("old recorder position = %+v, want unchanged %+v", got, old.Position)
	}
	if got := probe.window(newWindow.ID).Position; got != (windowlease.Point{X: -1000000, Y: -1000000}) {
		t.Fatalf("new recorder position = %+v, want its private off-screen park", got)
	}
	if probe.visibilityWriteCount() != 0 {
		t.Fatalf("AXHidden writes = %d, want zero on busy-window fallback", probe.visibilityWriteCount())
	}
	if got := probe.releaseCount(newWindow.Element); got != 1 {
		t.Fatalf("new AX event element releases before lease cleanup = %d, want callback reference released once", got)
	}
	if err := lease.Lease.Restore(context.Background()); err != nil {
		t.Fatalf("Restore() cleanup error = %v", err)
	}
	if got := probe.releaseCount(newWindow.Element); got != 2 {
		t.Fatalf("new AX event element releases after lease cleanup = %d, want callback plus lease references released", got)
	}
}

func TestWeTypePromptDoesNotPrepaintAnExistingOffscreenWindow(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	old := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	old.OnScreen = false
	old.Position = windowlease.Point{X: -640, Y: -360}
	old.Frame.Origin = old.Position
	probe.setWindow(old)
	baseline := captureWeTypePromptBaseline(t, probe)
	if baseline.window == nil {
		t.Fatal("off-screen old window did not select a per-window baseline")
	}
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatalf("PrepareObservation() error = %v", err)
	}
	probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, old.Element)
	_, outcome, err := baseline.window.inner.SuppressWithWindowCreatedPrepaint(context.Background(),
		wechatRecordingWindow, wechatPrepaintRecordingWindow, windowlease.PollSchedule{Limit: 100 * time.Millisecond, Interval: 5 * time.Millisecond}, 0)
	if err != nil || outcome != windowlease.OutcomeUnchanged {
		t.Fatalf("SuppressWithWindowCreatedPrepaint() = (%q, %v), want unchanged", outcome, err)
	}
	if got := probe.writeCount(); got != 0 {
		t.Fatalf("AX position writes = %d, want zero for an existing CG window ID", got)
	}
	if got := probe.window(old.ID).Position; got != old.Position {
		t.Fatalf("old recorder position = %+v, want unchanged %+v", got, old.Position)
	}
}

func TestWeTypePromptReusesRecorderAfterOrderOutAndRestore(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	candidate := testWeTypeWindow(34554, pid, 510, 32, true, []string{"AXButton", "AXImage", "AXStaticText"})
	probe.setWindow(candidate)
	recorder := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	for _, session := range []string{"first", "reused"} {
		t.Run(session, func(t *testing.T) {
			baseline := captureWeTypePromptBaseline(t, probe)
			probe.setWindow(recorder)
			lease, outcome, err := baseline.Suppress(context.Background())
			if err != nil || outcome != windowlease.OutcomeSuppressed || lease == nil {
				t.Fatalf("Suppress() = (lease=%t, outcome=%q, err=%v), want the onscreen recorder parked", lease != nil, outcome, err)
			}
			if got := probe.window(recorder.ID).Position; got != (windowlease.Point{X: -1000000, Y: -1000000}) {
				t.Fatalf("recorder position = %+v, want parked", got)
			}
			orderedOut := probe.window(recorder.ID)
			orderedOut.OnScreen = false
			probe.setWindow(orderedOut)
			if err := lease.RestoreAfterDismissal(context.Background()); err != nil {
				t.Fatalf("RestoreAfterDismissal() = %v", err)
			}
			if got := probe.window(recorder.ID); got.OnScreen || got.Position != recorder.Position {
				t.Fatalf("recorder after restore = (onscreen=%t, position=%+v), want ordered out at %+v", got.OnScreen, got.Position, recorder.Position)
			}
			if got := probe.window(candidate.ID).Position; got != candidate.Position {
				t.Fatalf("candidate position = %+v, want unchanged %+v", got, candidate.Position)
			}
		})
	}
	if got := probe.visibilityWriteCount(); got != 0 {
		t.Fatalf("AXHidden writes = %d, want zero", got)
	}
}

func TestWeTypeMaintainedLeaseRequiresStableOrderOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := newRecordingProbe()
		baseline := captureWeTypePromptBaseline(t, probe)
		original := testWeTypeWindow(52574, 4162, 200, 130, true, nil)
		probe.setWindow(original)
		lease, _, err := baseline.Suppress(context.Background())
		if err != nil || lease == nil {
			t.Fatalf("Suppress() = (%v, %v), want lease", lease, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		end, done := make(chan struct{}), make(chan error, 1)
		go func() { done <- lease.Maintain(ctx, end) }()
		close(end)
		synctest.Wait()
		time.Sleep(240 * time.Millisecond)
		parked := probe.window(original.ID)
		parked.OnScreen = false
		probe.setWindow(parked)
		time.Sleep(20 * time.Millisecond)
		parked.OnScreen = true
		probe.setWindow(parked)
		time.Sleep(250 * time.Millisecond)
		if got := probe.writeCount(); got != 1 {
			t.Errorf("brief order-out caused %d position writes, want only the initial park", got)
		}
		parked.OnScreen = false
		probe.setWindow(parked)
		time.Sleep(time.Second)
		select {
		case err := <-done:
			testutil.NoError(t, err)
		default:
			t.Fatal("stable order-out did not retire the lease")
		}
		if got := probe.window(original.ID); probe.writeCount() != 1 || got.OnScreen || got.Position != parked.Position {
			t.Fatalf("stable order-out disturbed the hidden recorder: %+v", got)
		}
	})
}

func TestWeTypeKeepsReanchorCoveredWhenSessionEndsDuringLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pid = int32(4162)
		probe := newRecordingProbe()
		baseline := captureWeTypePromptBaseline(t, probe)
		initial := testWeTypeWindow(52574, pid, 200, 130, true, nil)
		probe.setWindow(initial)
		lease, _, err := baseline.Suppress(context.Background())
		if err != nil || lease == nil {
			t.Fatalf("Suppress() = (%v, %v), want lease", lease, err)
		}
		end, done := make(chan struct{}), make(chan error, 1)
		// The bound snapshot pauses after it read a frame at a new caret.
		probe.querySignal = make(chan struct{})
		go func() { done <- lease.Maintain(context.Background(), end) }()
		reopened := probe.window(initial.ID)
		parked := reopened.Position
		reopened.Position = windowlease.Point{X: -900, Y: 500}
		reopened.Frame.Origin = reopened.Position
		probe.setWindow(reopened)
		probe.sendEvent(windowlease.WindowEventMoved)
		synctest.Wait()
		close(end)
		<-probe.querySignal
		synctest.Wait()
		if got := probe.window(initial.ID).Position; got != parked || probe.writeCount() != 2 {
			t.Errorf("completion reanchor escaped to %+v; writes = %d", got, probe.writeCount())
		}
		probe.sendEvent(windowlease.WindowEventDestroyed)
		testutil.NoError(t, <-done)
	})
}

func TestWeTypeDismissalRevalidatesAtPositionWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := &reopeningRecordingProbe{recordingProbe: newRecordingProbe()}
		baseline, err := captureRecordingBarPromptBaselineWithProbe(4162, func() error { return nil }, probe)
		testutil.NoError(t, err)
		recorder := testWeTypeWindow(52574, 4162, 200, 130, true, nil)
		probe.setWindow(recorder)
		lease, _, err := baseline.window.suppressWithPrepaint(context.Background())
		if err != nil || lease == nil {
			t.Fatalf("Suppress() = (%v, %v), want lease", lease, err)
		}
		parked := probe.window(recorder.ID)
		parked.OnScreen = false
		probe.setWindow(parked)
		// Simulate order-front during the AX geometry read, after CG
		// confirmed the previous off-screen observation.
		probe.reopen = recorder.ID
		done := make(chan error, 1)
		go func() { done <- lease.RestoreAfterDismissal(context.Background()) }()
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		if got := probe.window(recorder.ID); !got.OnScreen || probe.writeCount() != 1 || lease.IsReleased() {
			t.Errorf("order-front lost the parked lease: onscreen=%t writes=%d released=%t", got.OnScreen, probe.writeCount(), lease.IsReleased())
		}
		probe.setWindow(parked)
		testutil.NoError(t, <-done)
		if got := probe.window(recorder.ID).Position; got != recorder.Position {
			t.Fatalf("restore after later dismissal = %+v, want %+v", got, recorder.Position)
		}
	})
}

type reopeningRecordingProbe struct {
	*recordingProbe
	reopen uint32
}

func (p *reopeningRecordingProbe) Position(element uintptr) (windowlease.Point, error) {
	if p.reopen != 0 {
		w := p.window(p.reopen)
		w.OnScreen = true
		p.setWindow(w)
		p.reopen = 0
	}
	return p.recordingProbe.Position(element)
}

func TestWeTypePromptDiscoversLateReusedRecorderWithoutCreationNotice(t *testing.T) {
	for _, name := range []string{"reused recorder", "ordinary candidate"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const pid = int32(4162)
				start := time.Now()
				probe := &timedRecordingProbe{recordingProbe: newRecordingProbe(), start: start}
				window := testWeTypeWindow(52574, pid, 200, 130, true, nil)
				window.OnScreen = false
				if name == "ordinary candidate" {
					window.ChildRoles = []string{"AXStaticText"}
				}
				probe.setWindow(window)
				baseline, err := captureRecordingBarPromptBaselineWithProbe(pid, func() error { return nil }, probe)
				testutil.NoError(t, err)
				testutil.NoError(t, baseline.PrepareObservation())
				defer baseline.CloseObservation()
				window.OnScreen = true
				time.AfterFunc(650*time.Millisecond, func() { probe.setWindow(window) })
				ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
				defer cancel()
				lease, outcome, err := baseline.Suppress(ctx)
				wantFallback := 3
				if name == "ordinary candidate" {
					wantFallback = 9
					if lease != nil || outcome != windowlease.OutcomeCancelled || !errors.Is(err, context.DeadlineExceeded) || probe.writeCount() != 0 {
						t.Fatalf("candidate: lease=%t outcome=%q err=%v writes=%d", lease != nil, outcome, err, probe.writeCount())
					}
					if got := probe.window(window.ID).Position; got != window.Position {
						t.Fatalf("candidate position = %+v, want %+v", got, window.Position)
					}
				} else {
					if lease == nil || outcome != windowlease.OutcomeSuppressed || err != nil || probe.writeCount() != 1 {
						t.Fatalf("650ms reused recorder: lease=%t outcome=%q err=%v writes=%d", lease != nil, outcome, err, probe.writeCount())
					}
					t.Logf("650ms reused recorder parked at %v", time.Since(start))
					testutil.NoError(t, lease.Restore(context.Background()))
				}
				var fast, fallback int
				for index, sample := range probe.samples {
					switch {
					case sample <= 600*time.Millisecond:
						if index > 0 && sample-probe.samples[index-1] != 4*time.Millisecond {
							t.Fatalf("fast sample at %v did not follow 4ms cadence", sample)
						}
						fast++
					case sample < 800*time.Millisecond:
						if sample-probe.samples[index-1] != 20*time.Millisecond {
							t.Fatalf("fallback sample at %v did not follow 20ms cadence", sample)
						}
						fallback++
					default:
						t.Fatalf("polling continued at %v", sample)
					}
				}
				if fast != 151 || fallback != wantFallback {
					t.Fatalf("samples: fast=%d fallback=%d, want 151 fast and %d fallback", fast, fallback, wantFallback)
				}
				t.Logf("fast polls=%d, fallback polls=%d, position writes=%d", fast, fallback, probe.writeCount())
			})
		})
	}
}

type timedRecordingProbe struct {
	*recordingProbe
	start   time.Time
	samples []time.Duration
}

func (p *timedRecordingProbe) Windows(pid int32, excluded map[uint32]struct{}) ([]windowlease.Window, error) {
	p.samples = append(p.samples, time.Since(p.start))
	return p.recordingProbe.Windows(pid, excluded)
}

func TestWeTypePromptParkOnFirstExactVisibleSample(t *testing.T) {
	const pid = int32(4162)
	for _, candidate := range []bool{false, true} {
		name := "reused recorder"
		if candidate {
			name = "ordinary candidate"
		}
		t.Run(name, func(t *testing.T) {
			probe := &singleSampleRecordingProbe{recordingProbe: newRecordingProbe()}
			window := testWeTypeWindow(52574, pid, 200, 130, true, nil)
			if candidate {
				window.ChildRoles = []string{"AXStaticText"}
			}
			window.OnScreen = false
			probe.setWindow(window)
			baseline, err := captureRecordingBarPromptBaselineWithProbe(pid, func() error { return nil }, probe)
			testutil.NoError(t, err)
			window.OnScreen = true
			probe.setWindow(window)
			lease, outcome, err := baseline.Suppress(context.Background())
			if candidate {
				if lease != nil || outcome != windowlease.OutcomeUnchanged || err != nil || probe.writeCount() != 0 {
					t.Fatalf("candidate was not left alone: lease=%t outcome=%q err=%v writes=%d", lease != nil, outcome, err, probe.writeCount())
				}
				return
			}
			if lease == nil || outcome != windowlease.OutcomeSuppressed || err != nil || probe.samples != 1 {
				t.Fatalf("first exact visible sample: lease=%t outcome=%q err=%v samples=%d", lease != nil, outcome, err, probe.samples)
			}
			testutil.NoError(t, lease.Restore(context.Background()))
		})
	}
}

type singleSampleRecordingProbe struct {
	*recordingProbe
	samples int
}

func (p *singleSampleRecordingProbe) Windows(pid int32, excluded map[uint32]struct{}) ([]windowlease.Window, error) {
	p.samples++
	if p.samples > 1 {
		return nil, nil
	}
	return p.recordingProbe.Windows(pid, excluded)
}

func TestWeTypePromptExcludesActiveLeaseAcquiredBeforeOrAfterBaseline(t *testing.T) {
	const pid = int32(4162)
	for _, test := range []struct {
		name                   string
		captureBeforeAcquiring bool
		prepaint               bool
	}{
		{name: "active at capture"},
		{name: "acquired after capture", captureBeforeAcquiring: true},
		{name: "queued creation for active lease", captureBeforeAcquiring: true, prepaint: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe := newRecordingProbe()
			first := captureWeTypePromptBaseline(t, probe)
			var next *RecordingBarPromptBaseline
			if test.captureBeforeAcquiring {
				next = captureWeTypePromptBaseline(t, probe)
			}
			old := testWeTypeWindow(52574, pid, 200, 130, true, nil)
			probe.setWindow(old)
			lease, _, err := first.Suppress(context.Background())
			if err != nil || lease == nil {
				t.Fatalf("first Suppress() = (lease=%t, err=%v), want an active lease", lease != nil, err)
			}
			t.Cleanup(func() { _ = lease.Restore(context.Background()) })
			parked := probe.window(old.ID)
			parked.OnScreen = false
			probe.setWindow(parked)
			if next == nil {
				next = captureWeTypePromptBaseline(t, probe)
			}

			// A previous recorder may reflow back to its original onscreen
			// geometry before its owning lease handles the layout event.
			recorder := testWeTypeWindow(52575, pid, 200, 130, true, nil)
			if test.prepaint {
				testutil.NoError(t, next.PrepareObservation())
				old.OnScreen = false
				recorder.OnScreen = false
				recorder.Position = windowlease.Point{X: -640, Y: -360}
				recorder.Frame.Origin = recorder.Position
			}
			probe.setWindow(old)
			probe.setWindow(recorder)
			if test.prepaint {
				probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, old.Element)
				probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, recorder.Element)
			}
			nextLease, outcome, err := next.Suppress(context.Background())
			if err != nil || outcome != windowlease.OutcomeSuppressed || nextLease == nil {
				t.Fatalf("next Suppress() = (lease=%t, outcome=%q, err=%v), want the distinct recorder parked", nextLease != nil, outcome, err)
			}
			t.Cleanup(func() { _ = nextLease.Restore(context.Background()) })
			if got := probe.window(old.ID).Position; got != old.Position {
				t.Fatalf("old recorder position = %+v, want unchanged %+v", got, old.Position)
			}
		})
	}
}

func TestWeTypeHiddenBusyFallbackWaitsUntilVisibleBeforePositionWrite(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	probe.hidden = true
	old := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	old.OnScreen = false
	old.Position = windowlease.Point{X: -1000000, Y: -1000000}
	old.Frame.Origin = old.Position
	probe.setWindow(old)
	baseline := captureWeTypePromptBaseline(t, probe)
	if baseline.window == nil {
		t.Fatal("hidden busy app did not receive a focus-protected observation baseline")
	}
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatalf("PrepareObservation() error = %v", err)
	}
	newWindow := testWeTypeWindow(52575, pid, 200, 130, true, nil)
	newWindow.OnScreen = false
	newWindow.Position = windowlease.Point{X: -640, Y: -360}
	newWindow.Frame.Origin = newWindow.Position
	probe.setWindow(newWindow)
	probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, newWindow.Element)
	go func() {
		time.Sleep(35 * time.Millisecond)
		probe.setHidden(false)
		window := probe.window(newWindow.ID)
		window.OnScreen = true
		probe.setWindow(window)
		probe.sendApplicationEvent(windowlease.ApplicationEventShown, 0)
	}()
	suppression, outcome, err := baseline.Suppress(context.Background())
	lease, ok := suppression.(*RecordingBarSuppression)
	if err != nil || outcome != windowlease.OutcomeSuppressed || !ok {
		t.Fatalf("Suppress() = (lease=%T, outcome=%q, err=%v), want the new recorder parked only after show", suppression, outcome, err)
	}
	if probe.visibilityWriteCount() != 0 {
		t.Fatalf("AXHidden writes = %d, want zero while the prior owner is restoring", probe.visibilityWriteCount())
	}
	if got := probe.window(old.ID).Position; got != old.Position {
		t.Fatalf("old parked recorder position = %+v, want unchanged %+v", got, old.Position)
	}
	if err := lease.Lease.Restore(context.Background()); err != nil {
		t.Fatalf("Restore() cleanup error = %v", err)
	}
}

func TestWeTypeBusyFallbackRejectsInputMethodFocusBeforeAnyPositionWrite(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	probe.setWindow(testWeTypeWindow(52574, pid, 200, 130, true, nil))
	baseline := captureWeTypePromptBaseline(t, probe)
	if baseline.window == nil {
		t.Fatal("visible old recorder did not receive a per-window baseline")
	}
	if err := baseline.PrepareObservation(); err != nil {
		t.Fatalf("PrepareObservation() error = %v", err)
	}
	window := testWeTypeWindow(52575, pid, 200, 130, true, nil)
	window.OnScreen = false
	window.Position = windowlease.Point{X: -640, Y: -360}
	window.Frame.Origin = window.Position
	probe.setWindow(window)
	probe.setFocusedPID(pid)
	probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, window.Element)
	_, outcome, err := baseline.Suppress(context.Background())
	if outcome != windowlease.OutcomeUnchanged || !errors.Is(err, windowlease.ErrVisibilityConflict) {
		t.Fatalf("Suppress() = (%q, %v), want focus conflict", outcome, err)
	}
	if got := probe.writeCount(); got != 0 {
		t.Fatalf("AX position writes = %d, want zero after focus changed", got)
	}
}

func TestWeTypePromptAcquiresAfterExternalFocusSwitch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    windowlease.Size
		visible bool
	}{
		{name: "first offscreen recorder", size: windowlease.Size{Width: 200, Height: 130}},
		{name: "already expanded visible recorder", size: windowlease.Size{Width: 350, Height: 180}, visible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pid = int32(4162)
			probe := newRecordingProbe()
			baseline := captureWeTypePromptBaseline(t, probe)
			testutil.NoError(t, baseline.PrepareObservation())
			// No lease could have been obtained before the focus switched.
			probe.setFocusedPID(9002)
			window := testWeTypeWindow(52575, pid, tc.size.Width, tc.size.Height, true, nil)
			window.OnScreen = tc.visible
			probe.setWindow(window)
			probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, window.Element)
			suppression, outcome, err := baseline.Suppress(context.Background())
			if err != nil || outcome != windowlease.OutcomeSuppressed || suppression == nil {
				t.Fatalf("Suppress = (%v, %s, %v), want identified recorder parked", suppression != nil, outcome, err)
			}
			if probe.writeCount() != 1 || probe.visibilityWriteCount() != 0 {
				t.Fatalf("position writes=%d, application visibility writes=%d", probe.writeCount(), probe.visibilityWriteCount())
			}
			testutil.NoError(t, suppression.Restore(context.Background()))
		})
	}
}

func TestWeTypePromptFallbackIsUnavailableWhenTargetOwnsFocus(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	probe.setWindow(testWeTypeWindow(52574, pid, 200, 130, true, nil))
	probe.setFocusedPID(pid)
	baseline, err := captureRecordingBarPromptBaselineWithProbe(pid, func() error { return nil }, probe)
	if !errors.Is(err, windowlease.ErrVisibilityConflict) || baseline != nil {
		t.Fatalf("capture busy fallback = (baseline=%v, err=%v), want focus conflict and no baseline", baseline != nil, err)
	}
}

func captureWeTypePromptBaseline(t *testing.T, probe *recordingProbe) *RecordingBarPromptBaseline {
	t.Helper()
	baseline, err := captureRecordingBarPromptBaselineWithProbe(4162, func() error { return nil }, probe)
	if err != nil {
		t.Fatalf("captureRecordingBarPromptBaselineWithProbe() error = %v", err)
	}
	return baseline
}

func TestWeTypeClassifierRequiresExactObservedMetadata(t *testing.T) {
	base := testWeTypeWindow(52574, 4162, 200, 130, true, nil)
	tests := []struct {
		name   string
		mutate func(*windowlease.Window)
	}{
		{name: "known empty shape", mutate: func(*windowlease.Window) {}},
		{name: "empty children not established", mutate: func(w *windowlease.Window) { w.ChildrenKnown = false }},
		{name: "nonempty child list", mutate: func(w *windowlease.Window) { w.ChildRoles = []string{"AXStaticText"} }},
		{name: "identifier unavailable", mutate: func(w *windowlease.Window) { w.IdentifierKnown = false }},
		{name: "identifier present", mutate: func(w *windowlease.Window) { w.IdentifierEmpty = false }},
		{name: "description unavailable", mutate: func(w *windowlease.Window) { w.DescriptionKnown = false }},
		{name: "description present", mutate: func(w *windowlease.Window) { w.DescriptionEmpty = false }},
		{name: "different size", mutate: func(w *windowlease.Window) { w.Frame.Size.Width = 201 }},
		{name: "missing window number", mutate: func(w *windowlease.Window) { w.ID = 0 }},
		{name: "non-finite position", mutate: func(w *windowlease.Window) {
			w.Position.X = math.Inf(1)
			w.Frame.Origin = w.Position
		}},
		{name: "different layer", mutate: func(w *windowlease.Window) { w.Layer++ }},
		{name: "different role", mutate: func(w *windowlease.Window) { w.Role = "AXGroup" }},
		{name: "ambiguous AX match", mutate: func(w *windowlease.Window) { w.AXMatchCount = 2 }},
		{name: "position not writable", mutate: func(w *windowlease.Window) { w.PositionSettable = false }},
		{name: "CG and AX position differ", mutate: func(w *windowlease.Window) { w.Position.X++ }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			window := base
			window.ChildRoles = append([]string(nil), base.ChildRoles...)
			test.mutate(&window)
			eligible := wechatRecordingWindow(window)
			want := test.name == "known empty shape"
			if eligible != want {
				t.Fatalf("wechatRecordingWindow() = %v, want %v", eligible, want)
			}
		})
	}
}

func TestCandidateRejectionUsesFixedCategories(t *testing.T) {
	frame := windowlease.Rect{Origin: windowlease.Point{X: 860, Y: 980}, Size: windowlease.Size{Width: 200, Height: 130}}
	base := windowlease.Window{
		ID: 52574, OwnerPID: 4162, Layer: 2147483629, Frame: frame, OnScreen: true,
		Role: "AXWindow", Subrole: "AXSystemDialog", IdentifierKnown: true, IdentifierEmpty: true,
		DescriptionKnown: true, DescriptionEmpty: true, Element: 52574, Position: frame.Origin,
		Size: frame.Size, AXMatchCount: 1, PositionSettable: true, ChildrenKnown: true,
	}
	tests := []struct {
		name   string
		mutate func(*windowlease.Window)
		want   windowlease.CandidateRejection
	}{
		{name: "geometry", mutate: func(w *windowlease.Window) { w.Frame.Size.Width++ }, want: windowlease.CandidateRejectGeometry},
		{name: "layer", mutate: func(w *windowlease.Window) { w.Layer++ }, want: windowlease.CandidateRejectLayer},
		{name: "children", mutate: func(w *windowlease.Window) { w.ChildRoles = []string{"AXStaticText"} }, want: windowlease.CandidateRejectChildren},
		{name: "identity", mutate: func(w *windowlease.Window) { w.Role = "AXGroup" }, want: windowlease.CandidateRejectIdentity},
		{name: "capability", mutate: func(w *windowlease.Window) { w.PositionSettable = false }, want: windowlease.CandidateRejectCapability},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			window := base
			test.mutate(&window)
			if got := recordingBarWindowRejection(window); got != test.want {
				t.Fatalf("rejection = %q, want %q", got, test.want)
			}
		})
	}
}

func TestWeTypePrepaintClassifierOnlyAcceptsExactOffscreenRecorder(t *testing.T) {
	base := testWeTypeWindow(52574, 4162, 200, 130, true, nil)
	base.OnScreen = false
	tests := []struct {
		name   string
		mutate func(*windowlease.Window)
		want   bool
	}{
		{name: "exact offscreen recorder", want: true},
		{name: "expanded candidate", mutate: func(w *windowlease.Window) {
			w.Frame.Size = expandedRecordingSize
			w.Size = w.Frame.Size
			w.ChildRoles = []string{"AXTable"}
		}},
		{name: "inconsistent voice text geometry", mutate: func(w *windowlease.Window) {
			w.Size = windowlease.Size{Width: 254, Height: 130}
		}},
		{name: "unbound completion layout", mutate: func(w *windowlease.Window) {
			w.Frame.Size = windowlease.Size{Width: 243, Height: 130}
			w.Size = w.Frame.Size
		}},
		{name: "already onscreen", mutate: func(w *windowlease.Window) { w.OnScreen = true }},
		{name: "candidate dimensions", mutate: func(w *windowlease.Window) {
			w.Frame.Size = windowlease.Size{Width: 510, Height: 32}
			w.Size = w.Frame.Size
		}},
		{name: "candidate has children", mutate: func(w *windowlease.Window) { w.ChildRoles = []string{"AXButton"} }},
		{name: "unavailable identifier", mutate: func(w *windowlease.Window) { w.IdentifierKnown = false }},
		{name: "unavailable children", mutate: func(w *windowlease.Window) { w.ChildrenKnown = false }},
		{name: "wrong role", mutate: func(w *windowlease.Window) { w.Role = "AXGroup" }},
		{name: "wrong layer", mutate: func(w *windowlease.Window) { w.Layer++ }},
		{name: "nonwritable position", mutate: func(w *windowlease.Window) { w.PositionSettable = false }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			window := base
			window.ChildRoles = append([]string(nil), base.ChildRoles...)
			if test.mutate != nil {
				test.mutate(&window)
			}
			if got := wechatPrepaintPromptWindow(window); got != test.want {
				t.Fatalf("wechatPrepaintPromptWindow() = %v, want %v", got, test.want)
			}
			if got := wechatPrepaintRecordingWindow(window); got != test.want {
				t.Fatalf("wechatPrepaintRecordingWindow() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestWeTypeIdentityChangePreventsAnyWindowWrite(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	identityValid := true
	check := func() error {
		if !identityValid {
			return errors.New("process identity changed")
		}
		return nil
	}
	baseline, err := windowlease.CaptureBaseline(pid, check, probe)
	testutil.NoError(t, err)
	probe.windows[52574] = testWeTypeWindow(52574, pid, 200, 130, true, nil)
	identityValid = false
	_, outcome, err := (&RecordingBarBaseline{inner: baseline}).Suppress(context.Background())
	if outcome != windowlease.OutcomeUnavailable || !errors.Is(err, windowlease.ErrIdentityChanged) {
		t.Fatalf("Suppress() = (%q, %v), want identity failure", outcome, err)
	}
	if probe.writes != 0 {
		t.Fatalf("AX position writes = %d, want zero", probe.writes)
	}
}

func TestWeTypeClickLayoutReparks(t *testing.T) {
	original := windowlease.Point{X: 860, Y: 980}
	parked := windowlease.Point{X: -1000000, Y: -1000000}
	initialSize := windowlease.Size{Width: 200, Height: 130}
	for _, tc := range []struct {
		name     string
		position windowlease.Point
		size     windowlease.Size
	}{
		{"same center and bottom", windowlease.Point{X: 785, Y: 930}, windowlease.Size{Width: 350, Height: 180}},
		{"repositioned on another display", windowlease.Point{X: -900, Y: 500}, initialSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := testWeTypeWindow(52, 4162, tc.size.Width, tc.size.Height, true, nil)
			window.Position, window.Frame.Origin = tc.position, tc.position
			got := weTypeLayoutDecision(window, original, parked, initialSize, true)
			if got != windowlease.ReparkNow {
				t.Fatalf("layout decision = %v (ReparkDisable = %v), want ReparkNow", got, windowlease.ReparkDisable)
			}
		})
	}
}

func TestWeTypeOffscreenReparkWaitsForKnownCenteredLayout(t *testing.T) {
	original := windowlease.Point{X: 860, Y: 980}
	parked := windowlease.Point{X: -1000000, Y: -1000000}
	initialSize := windowlease.Size{Width: 200, Height: 130}
	for _, tc := range []struct {
		name     string
		position windowlease.Point
		size     windowlease.Size
	}{
		{"known size at a different center", windowlease.Point{X: 800, Y: 980}, windowlease.Size{Width: 254, Height: 130}},
		{"centered unknown size", windowlease.Point{X: 837, Y: 980}, windowlease.Size{Width: 246, Height: 130}},
		{"already parked", parked, windowlease.Size{Width: 254, Height: 130}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := testWeTypeWindow(52, 4162, 200, 130, true, nil)
			window.OnScreen = false
			window.Frame.Origin = parked
			window.Position, window.Size = tc.position, tc.size
			if got := weTypeLayoutDecision(window, original, parked, initialSize, false); got != windowlease.ReparkWait {
				t.Fatalf("offscreen layout decision = %v, want ReparkWait", got)
			}
		})
	}
}

func TestWeTypeClickReparksRepeatedlyAndReleasesAfterOrderOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pid = int32(4162)
		probe := newRecordingProbe()
		candidate := testWeTypeWindow(52575, pid, 200, 130, true, nil)
		probe.setWindow(candidate)
		baseline := captureWeTypePromptBaseline(t, probe)
		initial := testWeTypeWindow(52574, pid, 200, 130, true, nil)
		probe.setWindow(initial)
		suppression, outcome, err := baseline.Suppress(context.Background())
		lease, ok := suppression.(*RecordingBarSuppression)
		if err != nil || outcome != windowlease.OutcomeSuppressed || !ok {
			t.Fatalf("Suppress = (%T, %s, %v)", suppression, outcome, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		end, done := make(chan struct{}), make(chan error, 1)
		go func() { done <- lease.Maintain(ctx, end) }()
		synctest.Wait()
		parked := probe.window(initial.ID).Position
		for i, position := range []windowlease.Point{
			{X: 785, Y: 930}, {X: -900, Y: 500}, {X: 450, Y: 760},
		} {
			window := probe.window(initial.ID)
			if i == 2 {
				// The retained panel can leave the CG list before re-showing.
				probe.removeWindow(initial.ID)
				time.Sleep(500 * time.Millisecond)
				synctest.Wait()
			}
			window.Position, window.Frame.Origin = position, position
			window.Size = windowlease.Size{Width: 350, Height: 180}
			window.Frame.Size = window.Size
			probe.setWindow(window)
			if i < 2 {
				probe.sendEvent(windowlease.WindowEventMoved)
			} else {
				// A re-show need not generate an AX move or resize.
				time.Sleep(500 * time.Millisecond)
			}
			synctest.Wait()
			if got := probe.window(initial.ID).Position; got != parked {
				t.Errorf("click %d left recorder at %+v, want %+v", i+1, got, parked)
			}
		}
		close(end)
		window := probe.window(initial.ID)
		window.OnScreen = false
		probe.setWindow(window)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		select {
		case err := <-done:
			testutil.NoError(t, err)
		default:
			t.Fatal("maintenance did not retire after order-out")
		}
		if got := probe.window(initial.ID).Position; got != parked || probe.writeCount() != 4 {
			t.Fatalf("final position=%+v writes=%d, want %+v and four writes", got, probe.writeCount(), parked)
		}
		if got := probe.window(candidate.ID).Position; got != candidate.Position {
			t.Fatalf("candidate moved to %+v from %+v", got, candidate.Position)
		}
	})
}

func TestWeTypeReparksResizeDuringCaptureAndAfterKeyUp(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	baseline, err := windowlease.CaptureBaseline(pid, func() error { return nil }, probe)
	testutil.NoError(t, err)
	probe.setWindow(testWeTypeWindow(52574, pid, 200, 130, true, nil))
	probe.writeSignal = make(chan int, 4)
	probe.querySignal = make(chan struct{}, 8)
	lease, outcome, err := (&RecordingBarBaseline{inner: baseline}).Suppress(context.Background())
	if err != nil || outcome != windowlease.OutcomeSuppressed || lease == nil || probe.eventSource() == nil {
		t.Fatalf("Suppress() = (lease=%v, outcome=%q, events=%v, err=%v), want a lease with observer ready before park", lease != nil, outcome, probe.eventSource() != nil, err)
	}
	if got := <-probe.writeSignal; got != 1 {
		t.Fatalf("initial AX write = %d, want park", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ended := make(chan struct{})
	maintained := make(chan error, 1)
	go func() { maintained <- lease.Maintain(ctx, ended) }()

	// The known target reflows from 200 to 254 points, preserving center, Y,
	// and height. AX leads CG: the AX geometry is on screen while CG still has
	// the old parked 200-point frame. A native resize event must repark now.
	window := probe.window(52574)
	window.OnScreen = false
	window.Position = windowlease.Point{X: 833, Y: 980}
	window.Size = windowlease.Size{Width: 254, Height: 130}
	probe.setWindow(window)
	probe.sendEvent(windowlease.WindowEventResized)
	waitProbeQuery(t, probe.querySignal)
	if got := waitWrite(t, probe.writeSignal); got != 2 {
		t.Fatalf("AX-leading resize writes = %d, want one repark after initial park", got)
	}

	// CG catches up while AX remains parked. This second resize event must not
	// duplicate the write.
	window = probe.window(52574)
	window.OnScreen = true
	window.Frame.Origin = windowlease.Point{X: 833, Y: 980}
	window.Frame.Size = windowlease.Size{Width: 254, Height: 130}
	probe.setWindow(window)
	probe.sendEvent(windowlease.WindowEventResized)
	waitProbeQuery(t, probe.querySignal)

	// End capture, then model WeType's later return to the original 200-point
	// shape before its hide/destroy notification.
	close(ended)
	window = probe.window(52574)
	window.Position = windowlease.Point{X: 860, Y: 980}
	window.Size = windowlease.Size{Width: 200, Height: 130}
	window.Frame.Origin = window.Position
	window.Frame.Size = window.Size
	probe.setWindow(window)
	probe.sendEvent(windowlease.WindowEventMoved)
	waitProbeQuery(t, probe.querySignal)
	if got := waitWrite(t, probe.writeSignal); got != 3 {
		t.Fatalf("return-to-original writes = %d, want one repark after key-up", got)
	}
	probe.sendEvent(windowlease.WindowEventDestroyed)
	testutil.NoError(t, waitMaintenance(t, maintained), "maintained lease returned error")
	if got := probe.writeCount(); got != 3 {
		t.Fatalf("AX writes = %d, want initial park plus two geometry re-parks", got)
	}
	if !lease.IsReleased() {
		t.Fatal("destroyed event did not retire the window lease")
	}
}

func TestWeTypeReparkUsesOneBoundSnapshotWithoutRepeatedIdentityChecks(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	var identityChecks atomic.Int32
	baseline, err := windowlease.CaptureBaseline(pid, func() error {
		identityChecks.Add(1)
		return nil
	}, probe)
	testutil.NoError(t, err)
	probe.setWindow(testWeTypeWindow(52574, pid, 200, 130, true, nil))
	probe.writeSignal = make(chan int, 2)
	probe.querySignal = make(chan struct{}, 2)
	lease, _, err := (&RecordingBarBaseline{inner: baseline}).Suppress(context.Background())
	if err != nil || lease == nil {
		t.Fatalf("Suppress() = (%v, %v), want lease", lease != nil, err)
	}
	if got := waitWrite(t, probe.writeSignal); got != 1 {
		t.Fatalf("initial AX write = %d, want park", got)
	}
	metricsBefore := probe.metrics()
	identityBefore := identityChecks.Load()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	maintained := make(chan error, 1)
	go func() { maintained <- lease.Maintain(ctx, nil) }()

	window := probe.window(52574)
	window.Position = windowlease.Point{X: 833, Y: 980}
	window.Size = windowlease.Size{Width: 254, Height: 130}
	probe.setWindow(window)
	probe.sendEvent(windowlease.WindowEventResized)
	waitProbeQuery(t, probe.querySignal)
	if got := waitWrite(t, probe.writeSignal); got != 2 {
		t.Fatalf("repark AX write = %d, want one repark", got)
	}
	probe.sendEvent(windowlease.WindowEventDestroyed)
	testutil.NoError(t, waitMaintenance(t, maintained), "maintained lease returned error")
	metricsAfter := probe.metrics()
	if got := metricsAfter.boundSnapshots - metricsBefore.boundSnapshots; got != 1 {
		t.Fatalf("bound AX/CG snapshots = %d, want one", got)
	}
	if got := metricsAfter.elementPIDReads - metricsBefore.elementPIDReads; got != 1 {
		t.Fatalf("retained-element PID reads = %d, want one", got)
	}
	if got := metricsAfter.positionReads - metricsBefore.positionReads; got != 2 {
		t.Fatalf("AXPosition reads = %d, want one snapshot plus write confirmation", got)
	}
	if got := metricsAfter.sizeReads - metricsBefore.sizeReads; got != 1 {
		t.Fatalf("AXSize reads = %d, want one snapshot", got)
	}
	if got := identityChecks.Load() - identityBefore; got != 0 {
		t.Fatalf("process-file identity checks in repark hot path = %d, want zero", got)
	}
}

func TestWeTypeDoesNotReparkUserMoveAndDoesNotReenableLater(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	baseline := captureWeTypePromptBaseline(t, probe)
	probe.setWindow(testWeTypeWindow(52574, pid, 200, 130, true, nil))
	suppression, outcome, err := baseline.Suppress(context.Background())
	lease, ok := suppression.(*RecordingBarSuppression)
	if err != nil || outcome != windowlease.OutcomeSuppressed || !ok {
		t.Fatalf("Suppress() = (lease=%T, outcome=%q, err=%v), want prompt window lease", suppression, outcome, err)
	}
	probe.querySignal = make(chan struct{}, 4)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	maintained := make(chan error, 1)
	go func() { maintained <- lease.Maintain(ctx, make(chan struct{})) }()

	window := probe.window(52574)
	window.Position = windowlease.Point{X: 100, Y: 200}
	window.Size = windowlease.Size{Width: 400, Height: 200}
	window.Frame = windowlease.Rect{Origin: window.Position, Size: window.Size}
	probe.setWindow(window)
	probe.sendEvent(windowlease.WindowEventMoved)
	waitProbeQuery(t, probe.querySignal)

	// Even if the same element later returns to an approved center, the first
	// unrelated geometry disabled this lease's repark policy.
	window = probe.window(52574)
	window.Position = windowlease.Point{X: 860, Y: 980}
	window.Size = compactRecordingSize
	window.Frame = windowlease.Rect{Origin: window.Position, Size: window.Size}
	probe.setWindow(window)
	probe.sendEvent(windowlease.WindowEventMoved)
	probe.sendEvent(windowlease.WindowEventDestroyed)
	testutil.NoError(t, waitMaintenance(t, maintained), "maintained lease returned error")
	if got := probe.writeCount(); got != 1 {
		t.Fatalf("AX writes = %d, want only the initial park after an unrecognized move", got)
	}
	if got := probe.visibilityWriteCount(); got != 0 {
		t.Fatalf("app-wide AXHidden writes = %d, want zero", got)
	}
}

func TestWeTypeCancelledMaintenanceKeepsParkedPositionAndRetiresObserver(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	baseline, err := windowlease.CaptureBaseline(pid, func() error { return nil }, probe)
	testutil.NoError(t, err)
	probe.setWindow(testWeTypeWindow(52574, pid, 200, 130, true, nil))
	lease, _, err := (&RecordingBarBaseline{inner: baseline}).Suppress(context.Background())
	if err != nil || lease == nil {
		t.Fatalf("Suppress() = (%v, %v), want lease", lease != nil, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	maintained := make(chan error, 1)
	go func() { maintained <- lease.Maintain(ctx, make(chan struct{})) }()
	cancel()
	if err := waitMaintenance(t, maintained); err != nil {
		t.Fatalf("cancel cleanup error = %v", err)
	}
	if got := probe.window(52574).Position; got != (windowlease.Point{X: -1000000, Y: -1000000}) || probe.writeCount() != 1 {
		t.Fatalf("cancel changed position to %+v, writes=%d", got, probe.writeCount())
	}
	if !lease.IsReleased() {
		t.Fatal("cancel did not retire the event source")
	}
}

func TestWeTypeNextSessionCanCaptureReusedWindowNumberAndExplicitRestore(t *testing.T) {
	const pid = int32(4162)
	probe := newRecordingProbe()
	identity := func() error { return nil }
	firstBaseline, err := windowlease.CaptureBaseline(pid, identity, probe)
	testutil.NoError(t, err)
	probe.windows[52574] = testWeTypeWindow(52574, pid, 200, 130, true, nil)
	firstLease, _, err := (&RecordingBarBaseline{inner: firstBaseline}).Suppress(context.Background())
	if err != nil || firstLease == nil {
		t.Fatalf("first Suppress() = (%v, %v), want lease", firstLease != nil, err)
	}
	window := probe.windows[52574]
	window.OnScreen = false
	probe.windows[52574] = window
	if err := firstLease.WaitForOrderOut(context.Background()); err != nil {
		t.Fatalf("first session cleanup error = %v", err)
	}

	// The old window is no longer in the visible baseline. A later session may
	// legitimately receive the same CGWindowID and must get an independent lease.
	secondBaseline, err := windowlease.CaptureBaseline(pid, identity, probe)
	testutil.NoError(t, err)
	window = testWeTypeWindow(52574, pid, 200, 130, true, nil)
	probe.windows[52574] = window
	secondLease, outcome, err := (&RecordingBarBaseline{inner: secondBaseline}).Suppress(context.Background())
	if err != nil || outcome != windowlease.OutcomeSuppressed || secondLease == nil {
		t.Fatalf("second Suppress() = (%v, %q, %v), want a fresh lease", secondLease != nil, outcome, err)
	}
	if err := secondLease.Restore(context.Background()); err != nil {
		t.Fatalf("explicit restore error = %v", err)
	}
	if got := probe.windows[52574].Position; got != (windowlease.Point{X: 860, Y: 980}) {
		t.Fatalf("explicit restore position = %+v, want original point", got)
	}
}

func testWeTypeWindow(id uint32, pid int32, width, height float64, childrenKnown bool, childRoles []string) windowlease.Window {
	frame := windowlease.Rect{Origin: windowlease.Point{X: 860, Y: 980}, Size: windowlease.Size{Width: width, Height: height}}
	return windowlease.Window{
		ID: id, OwnerPID: pid, Layer: recordingWindowLayer, Frame: frame, OnScreen: true,
		Role: "AXWindow", Subrole: "AXSystemDialog", IdentifierKnown: true, IdentifierEmpty: true,
		DescriptionKnown: true, DescriptionEmpty: true, Element: uintptr(id), Position: frame.Origin,
		Size: frame.Size, AXMatchCount: 1, PositionSettable: true,
		ChildrenKnown: childrenKnown, ChildRoles: childRoles,
	}
}

type recordingProbe struct {
	mu               sync.Mutex
	windows          map[uint32]windowlease.Window
	hidden           bool
	focusedPID       int32
	visibilityWrites int
	appEvents        *recordingApplicationEventSource
	releaseCounts    map[uintptr]int
	writes           int
	boundSnapshots   int
	elementPIDReads  int
	positionReads    int
	sizeReads        int
	events           *recordingEventSource
	writeSignal      chan int
	querySignal      chan struct{}
}

func newRecordingProbe() *recordingProbe {
	return &recordingProbe{windows: make(map[uint32]windowlease.Window), focusedPID: 9001, releaseCounts: make(map[uintptr]int)}
}

func (p *recordingProbe) WindowNumbers(pid int32) (map[uint32]struct{}, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make(map[uint32]struct{})
	for id, window := range p.windows {
		if window.OwnerPID == pid && window.OnScreen {
			ids[id] = struct{}{}
		}
	}
	return ids, nil
}

func (p *recordingProbe) WindowNumbersIncludingOffscreen(pid int32) (map[uint32]struct{}, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := make(map[uint32]struct{})
	for id, window := range p.windows {
		if window.OwnerPID == pid {
			ids[id] = struct{}{}
		}
	}
	return ids, nil
}

func (p *recordingProbe) Windows(pid int32, newerThan map[uint32]struct{}) ([]windowlease.Window, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var result []windowlease.Window
	for id, window := range p.windows {
		if window.OwnerPID != pid || !window.OnScreen {
			continue
		}
		if _, exists := newerThan[id]; !exists {
			result = append(result, window)
		}
	}
	return result, nil
}

func (p *recordingProbe) WindowByID(pid int32, id uint32) (windowlease.Window, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	window, ok := p.windows[id]
	return window, ok && window.OwnerPID == pid, nil
}

func (p *recordingProbe) WindowForPrepaint(pid int32, element uintptr) (windowlease.Window, int, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	onScreenCount := 0
	for _, window := range p.windows {
		if window.OwnerPID == pid && window.OnScreen {
			onScreenCount++
		}
	}
	for _, window := range p.windows {
		if window.OwnerPID == pid && window.Element == element {
			return window, onScreenCount, window.AXMatchCount == 1, nil
		}
	}
	return windowlease.Window{}, onScreenCount, false, nil
}

func (p *recordingProbe) WindowByIDWithAX(pid int32, id uint32, element uintptr) (windowlease.Window, bool, error) {
	p.mu.Lock()
	p.boundSnapshots++
	p.elementPIDReads++
	p.positionReads++
	p.sizeReads++
	window, ok := p.windows[id]
	querySignal := p.querySignal
	p.mu.Unlock()
	if querySignal != nil {
		querySignal <- struct{}{}
	}
	return window, ok && window.OwnerPID == pid && window.Element == element, nil
}

func (p *recordingProbe) SetPosition(element uintptr, point windowlease.Point) error {
	p.mu.Lock()
	p.writes++
	writes := p.writes
	writeSignal := p.writeSignal
	for id, window := range p.windows {
		if window.Element == element {
			window.Position = point
			window.Frame.Origin = point
			p.windows[id] = window
			p.mu.Unlock()
			if writeSignal != nil {
				writeSignal <- writes
			}
			return nil
		}
	}
	p.mu.Unlock()
	return windowlease.ErrWindowChanged
}

func (p *recordingProbe) Position(element uintptr) (windowlease.Point, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.positionReads++
	for _, window := range p.windows {
		if window.Element == element {
			return window.Position, nil
		}
	}
	return windowlease.Point{}, windowlease.ErrWindowChanged
}

func (p *recordingProbe) Size(element uintptr) (windowlease.Size, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sizeReads++
	for _, window := range p.windows {
		if window.Element == element {
			return window.Size, nil
		}
	}
	return windowlease.Size{}, windowlease.ErrWindowChanged
}

func (p *recordingProbe) ElementPID(element uintptr) (int32, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.elementPIDReads++
	for _, window := range p.windows {
		if window.Element == element {
			return window.OwnerPID, nil
		}
	}
	return 0, windowlease.ErrWindowChanged
}

func (p *recordingProbe) Retain(element uintptr) uintptr { return element }
func (p *recordingProbe) Release(element uintptr) {
	p.mu.Lock()
	p.releaseCounts[element]++
	p.mu.Unlock()
}

func (p *recordingProbe) ApplicationVisibility(pid int32, element uintptr) (windowlease.ApplicationVisibility, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := windowlease.ApplicationVisibility{Hidden: p.hidden, FocusedPID: p.focusedPID}
	for _, window := range p.windows {
		if window.OwnerPID != pid {
			continue
		}
		state.WindowCount++
		if element != 0 && window.Element == element {
			state.ContainsElement = true
		}
	}
	return state, nil
}

func (p *recordingProbe) SetApplicationHidden(_ int32, hidden bool) error {
	p.mu.Lock()
	p.visibilityWrites++
	p.hidden = hidden
	p.mu.Unlock()
	return nil
}

func (p *recordingProbe) WatchApplication(_ int32) (windowlease.ApplicationEventSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	source := &recordingApplicationEventSource{events: make(chan windowlease.ApplicationNotice, 8), probe: p}
	p.appEvents = source
	return source, nil
}

func (p *recordingProbe) sendApplicationEvent(event windowlease.ApplicationEvent, element uintptr) {
	p.mu.Lock()
	source := p.appEvents
	p.mu.Unlock()
	if source == nil {
		panic("test application event source is not ready")
	}
	if element != 0 {
		p.Retain(element)
	}
	source.events <- windowlease.ApplicationNotice{Event: event, Element: element}
}

func (p *recordingProbe) WatchWindow(pid int32, element uintptr) (windowlease.WindowEventSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, window := range p.windows {
		if window.OwnerPID == pid && window.Element == element {
			p.events = &recordingEventSource{events: make(chan windowlease.WindowEvent, 8)}
			return p.events, nil
		}
	}
	return nil, windowlease.ErrWindowChanged
}

func (p *recordingProbe) setWindow(window windowlease.Window) {
	p.mu.Lock()
	p.windows[window.ID] = window
	p.mu.Unlock()
}

func (p *recordingProbe) setHidden(hidden bool) {
	p.mu.Lock()
	p.hidden = hidden
	p.mu.Unlock()
}

func (p *recordingProbe) setFocusedPID(pid int32) {
	p.mu.Lock()
	p.focusedPID = pid
	p.mu.Unlock()
}

func (p *recordingProbe) removeWindow(id uint32) {
	p.mu.Lock()
	delete(p.windows, id)
	p.mu.Unlock()
}

func (p *recordingProbe) window(id uint32) windowlease.Window {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.windows[id]
}

func (p *recordingProbe) writeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writes
}

func (p *recordingProbe) visibilityWriteCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.visibilityWrites
}

func (p *recordingProbe) releaseCount(element uintptr) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.releaseCounts[element]
}

type recordingProbeMetrics struct {
	boundSnapshots  int
	elementPIDReads int
	positionReads   int
	sizeReads       int
}

func (p *recordingProbe) metrics() recordingProbeMetrics {
	p.mu.Lock()
	defer p.mu.Unlock()
	return recordingProbeMetrics{
		boundSnapshots:  p.boundSnapshots,
		elementPIDReads: p.elementPIDReads,
		positionReads:   p.positionReads,
		sizeReads:       p.sizeReads,
	}
}

func (p *recordingProbe) eventSource() *recordingEventSource {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.events
}

func (p *recordingProbe) sendEvent(event windowlease.WindowEvent) {
	p.mu.Lock()
	source := p.events
	p.mu.Unlock()
	if source == nil {
		panic("test event source is not ready")
	}
	source.events <- event
}

type recordingEventSource struct {
	events chan windowlease.WindowEvent
	once   sync.Once
}

type recordingApplicationEventSource struct {
	events chan windowlease.ApplicationNotice
	probe  *recordingProbe
	once   sync.Once
}

func (s *recordingApplicationEventSource) Events() <-chan windowlease.ApplicationNotice {
	return s.events
}
func (s *recordingApplicationEventSource) Close() {
	s.once.Do(func() {
		close(s.events)
		for notice := range s.events {
			if notice.Element != 0 {
				s.probe.Release(notice.Element)
			}
		}
	})
}

func (s *recordingEventSource) Events() <-chan windowlease.WindowEvent { return s.events }
func (s *recordingEventSource) Close() {
	s.once.Do(func() { close(s.events) })
}

var _ windowlease.Probe = (*recordingProbe)(nil)
var _ windowlease.ApplicationVisibilityProbe = (*recordingProbe)(nil)
var _ interface {
	WindowNumbersIncludingOffscreen(int32) (map[uint32]struct{}, error)
	WindowForPrepaint(int32, uintptr) (windowlease.Window, int, bool, error)
} = (*recordingProbe)(nil)
var _ interface {
	WindowByIDWithAX(int32, uint32, uintptr) (windowlease.Window, bool, error)
} = (*recordingProbe)(nil)

func waitWrite(t *testing.T, writes <-chan int) int {
	t.Helper()
	select {
	case write := <-writes:
		return write
	case <-time.After(time.Second):
		t.Fatal("window lease did not complete expected AX write")
		return 0
	}
}

func waitMaintenance(t *testing.T, maintained <-chan error) error {
	t.Helper()
	select {
	case err := <-maintained:
		return err
	case <-time.After(time.Second):
		t.Fatal("WeType lease maintenance did not finish")
		return context.DeadlineExceeded
	}
}

func waitProbeQuery(t *testing.T, queries <-chan struct{}) {
	t.Helper()
	select {
	case <-queries:
	case <-time.After(time.Second):
		t.Fatal("WeType lease did not inspect the bound window after AX event")
	}
}

func TestExpandedRecorderAtBottomCentreAfterEditorClick(t *testing.T) {
	base := windowlease.Rect{Origin: windowlease.Point{X: 860, Y: 980}, Size: windowlease.Size{Width: 200, Height: 130}}
	w := testWeTypeWindow(52574, 33, 350, 180, true, nil)
	w.Frame.Origin = windowlease.Point{X: 785, Y: 930}
	w.Position = w.Frame.Origin
	if !sameRecordingPanelLayout(base, w) {
		t.Fatal("observed 350 x 180 in-place expansion was rejected")
	}
	for _, width := range []float64{200, 254} {
		same := testWeTypeWindow(52574, 33, width, 130, true, nil)
		same.Frame.Origin = windowlease.Point{X: 960 - width/2, Y: 980}
		same.Position = same.Frame.Origin
		if !sameRecordingPanelLayout(base, same) {
			t.Fatalf("same panel width %v was rejected", width)
		}
	}
	w.Frame.Origin.X += 1
	w.Position = w.Frame.Origin
	if sameRecordingPanelLayout(base, w) {
		t.Fatal("unrelated window position accepted")
	}
	w.Frame.Origin.X -= 1
	w.Position = w.Frame.Origin
	w.ChildRoles = []string{"AXTable"}
	if sameRecordingPanelLayout(base, w) {
		t.Fatal("input candidates accepted")
	}
}

func TestCompactRecorderAcceptsHalfPointCompletionReanchor(t *testing.T) {
	original := windowlease.Rect{Origin: windowlease.Point{X: 860, Y: 980}, Size: windowlease.Size{Width: 200, Height: 130}}
	completion := testWeTypeWindow(52574, 33, 243, 130, true, nil)
	completion.Frame.Origin = windowlease.Point{X: 839, Y: 980}
	completion.Position = completion.Frame.Origin // 0.5 point center drift from whole-point origin rounding.
	if !sameRecordingPanelLayout(original, completion) {
		t.Fatal("known completion reanchor at a rounded half-point center was rejected")
	}
	completion.Frame.Origin.X = 840
	completion.Position = completion.Frame.Origin
	if sameRecordingPanelLayout(original, completion) {
		t.Fatal("1.5-point center drift was accepted")
	}

	completion.Frame.Origin = windowlease.Point{X: 838, Y: 980}
	completion.Position = completion.Frame.Origin
	if !sameRecordingPanelLayout(original, completion) {
		t.Fatal("negative half-point drift was rejected")
	}
	completion.Frame.Origin.Y++
	completion.Position = completion.Frame.Origin
	if sameRecordingPanelLayout(original, completion) {
		t.Fatal("shifted bottom edge was accepted")
	}
	even := testWeTypeWindow(52574, 33, 254, 130, true, nil)
	even.Frame.Origin = windowlease.Point{X: 833.5, Y: 980}
	even.Position = even.Frame.Origin
	if sameRecordingPanelLayout(original, even) {
		t.Fatal("rounding exception applied to an even-width frame")
	}

	candidate := testWeTypeWindow(52574, 33, 243, 130, true, []string{"AXTable"})
	candidate.Frame.Origin = windowlease.Point{X: 839, Y: 980}
	candidate.Position = candidate.Frame.Origin
	if sameRecordingPanelLayout(original, candidate) {
		t.Fatal("ordinary candidate was accepted as the bound recorder")
	}
}

type expandingAtRegistrationProbe struct{ *recordingProbe }

func (p expandingAtRegistrationProbe) WatchWindow(pid int32, element uintptr) (windowlease.WindowEventSource, error) {
	w := p.window(uint32(element))
	w.Position = windowlease.Point{X: 785, Y: 930}
	w.Size = windowlease.Size{Width: 350, Height: 180}
	// AX has published the expansion while CG still describes the parked
	// frame. No resize event was delivered during observer registration.
	p.setWindow(w)
	return p.recordingProbe.WatchWindow(pid, element)
}

func TestPromptRepairsAnExpansionDuringObserverRegistration(t *testing.T) {
	const pid, id = int32(4162), uint32(52574)
	probe := expandingAtRegistrationProbe{newRecordingProbe()}
	baseline, err := captureRecordingBarPromptBaselineWithProbe(pid, func() error { return nil }, probe)
	testutil.NoError(t, err)
	testutil.NoError(t, baseline.PrepareObservation())
	window := testWeTypeWindow(id, pid, 200, 130, true, nil)
	probe.setWindow(window)
	probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, window.Element)
	lease, outcome, err := baseline.Suppress(context.Background())
	if err != nil || lease == nil || outcome != windowlease.OutcomeSuppressed {
		t.Fatalf("Suppress = (%v, %q, %v), want initial confirmed park", lease != nil, outcome, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	probe.writeSignal = make(chan int, 2)
	go func() { done <- lease.Maintain(ctx, make(chan struct{})) }()
	select {
	case writes := <-probe.writeSignal:
		if writes != 2 || probe.window(id).Position.X != -1000000 {
			t.Fatalf("gap recovery wrote %d positions, window=%+v", writes, probe.window(id))
		}
	case <-ctx.Done():
		t.Fatal("maintenance waited for a resize event or a CG poll")
	}
	testutil.NoError(t, waitMaintenance(t, done))
}

func TestPromptTailKeepsRecorderParkedUntilDismissal(t *testing.T) {
	for _, scenario := range []string{"completion reanchor", "temporary order out", "cancel during tail"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				probe := newRecordingProbe()
				baseline := captureWeTypePromptBaseline(t, probe)
				window := testWeTypeWindow(52574, 4162, 200, 130, true, nil)
				probe.setWindow(window)
				lease, _, err := baseline.Suppress(context.Background())
				if err != nil || lease == nil {
					t.Fatalf("Suppress() = (%v, %v), want lease", lease, err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				ended, done := make(chan struct{}), make(chan error, 1)
				go func() { done <- lease.Maintain(ctx, ended) }()
				synctest.Wait()
				parked := probe.window(window.ID)
				close(ended)
				synctest.Wait()

				if scenario == "cancel during tail" {
					cancel()
					testutil.NoError(t, <-done)
					if got := probe.window(window.ID); got.Position != parked.Position || probe.writeCount() != 1 {
						t.Fatalf("cancelling disturbed the parked window: position=%+v writes=%d", got.Position, probe.writeCount())
					}
					return
				}
				if scenario == "temporary order out" {
					hidden := parked
					hidden.OnScreen = false
					probe.setWindow(hidden)
					// Multiple CG observations can occur during a transient hide.
					time.Sleep(550 * time.Millisecond)
					if got := probe.window(window.ID); got.Position != parked.Position || probe.writeCount() != 1 {
						t.Fatalf("transient hide caused a visible-coordinate write: position=%+v writes=%d", got.Position, probe.writeCount())
					}
				}

				// Simulate the same window laying out its completion prompt
				// at a different screen anchor after session end.
				tail := window
				tail.Position = windowlease.Point{X: 450, Y: 760}
				tail.Size = windowlease.Size{Width: 254, Height: 130}
				tail.Frame = windowlease.Rect{Origin: tail.Position, Size: tail.Size}
				probe.setWindow(tail)
				probe.sendEvent(windowlease.WindowEventResized)
				synctest.Wait()
				if got := probe.window(window.ID); got.Position != parked.Position || probe.writeCount() != 2 {
					t.Errorf("completion layout escaped the park: position=%+v writes=%d", got.Position, probe.writeCount())
				}
				hidden := probe.window(window.ID)
				hidden.OnScreen = false
				probe.setWindow(hidden)
				time.Sleep(1500 * time.Millisecond)
				select {
				case err := <-done:
					testutil.NoError(t, err)
				default:
					t.Fatal("sustained order out did not retire the worker")
				}
				if got := probe.window(window.ID); got.Position != parked.Position || probe.writeCount() != 2 {
					t.Errorf("dismissal disturbed the parked window: position=%+v writes=%d", got.Position, probe.writeCount())
				}
			})
		})
	}
}

func TestWeTypeBoundCompletionAllowsWholePointCenterRounding(t *testing.T) {
	original := windowlease.Point{X: 785, Y: 930}
	originalSize := windowlease.Size{Width: 350, Height: 180}
	parked := windowlease.Point{X: -1000000, Y: -1000000}
	for _, active := range []bool{true, false} {
		window := testWeTypeWindow(52574, 4162, 243, 130, true, nil)
		window.Position = windowlease.Point{X: 839, Y: 980}
		window.Frame.Origin = window.Position
		if got := weTypeLayoutDecision(window, original, parked, originalSize, active); got != windowlease.ReparkNow {
			t.Errorf("active=%t: half-point center difference returned %v, want repark", active, got)
		}
		window.Position.X = 840
		window.Frame.Origin = window.Position
		if got := weTypeLayoutDecision(window, original, parked, originalSize, active); got == windowlease.ReparkNow {
			t.Errorf("active=%t: 1.5-point movement should not be treated as center rounding", active)
		}
		// The completion text can update AX before CG leaves the old parked frame.
		window.OnScreen = false
		window.Frame = windowlease.Rect{Origin: parked, Size: originalSize}
		window.Position.X = 839
		if got := weTypeLayoutDecision(window, original, parked, originalSize, active); got != windowlease.ReparkNow {
			t.Errorf("active=%t: centered completion ahead of CG returned %v, want repark", active, got)
		}
		window.Position.X = 840
		if got := weTypeLayoutDecision(window, original, parked, originalSize, active); got != windowlease.ReparkWait {
			t.Errorf("active=%t: off-center completion ahead of CG returned %v, want wait", active, got)
		}
	}
}

func TestWeTypeBoundCompletionStraddlesDisplayOrigin(t *testing.T) {
	original := windowlease.Point{X: 785, Y: 930}
	parked := windowlease.Point{X: -1000000, Y: -1000000}
	for _, active := range []bool{true, false} {
		for _, tc := range []struct {
			name     string
			position windowlease.Point
			width    float64
			want     bool
		}{
			{"retained completion", windowlease.Point{X: -131, Y: 0}, 243, true},
			{"different height anchor", windowlease.Point{X: -131, Y: 1}, 243, false},
			{"not across origin", windowlease.Point{X: -244, Y: 0}, 243, false},
			{"unknown size", windowlease.Point{X: -131, Y: 0}, 244, false},
		} {
			w := testWeTypeWindow(24359, 4162, tc.width, 130, true, nil)
			w.Position, w.Frame.Origin = tc.position, tc.position
			decision := weTypeLayoutDecision(w, original, parked, expandedRecordingSize, active)
			if (decision == windowlease.ReparkNow) != tc.want {
				t.Errorf("%s active=%t decision=%v", tc.name, active, decision)
			}
			if wechatPromptLayout(w) {
				t.Error("unbound completion must not start a lease")
			}
			w.OnScreen = false
			w.Frame = windowlease.Rect{Origin: parked, Size: expandedRecordingSize}
			decision = weTypeLayoutDecision(w, original, parked, expandedRecordingSize, active)
			if (decision == windowlease.ReparkNow) != tc.want {
				t.Errorf("%s before paint active=%t decision=%v", tc.name, active, decision)
			}
		}
	}
}

// The compositor can show a newly created recorder during the queued
// AXWindowCreated lookup, before any visible scan.
type recorderShownAtNotice struct {
	*recordingProbe
	scans        int
	secondWindow bool
}

func (p *recorderShownAtNotice) Windows(pid int32, excluded map[uint32]struct{}) ([]windowlease.Window, error) {
	p.scans++
	return p.recordingProbe.Windows(pid, excluded)
}

func (p *recorderShownAtNotice) WindowForPrepaint(pid int32, element uintptr) (windowlease.Window, int, bool, error) {
	w, _, found, err := p.recordingProbe.WindowForPrepaint(pid, element)
	if !found || err != nil {
		return w, 0, found, err
	}
	w.OnScreen = true
	p.setWindow(w)
	if p.secondWindow {
		p.setWindow(testWeTypeWindow(52576, pid, 510, 32, true, []string{"AXTable"}))
	}
	return p.recordingProbe.WindowForPrepaint(pid, element)
}

func TestWeTypeEmptyAppUsesSoleVisibleCreationWithoutRescanning(t *testing.T) {
	const pid = int32(4162)
	for _, tc := range []struct {
		size         windowlease.Size
		secondWindow bool
	}{
		{expandedRecordingSize, false},
		{windowlease.Size{Width: 254, Height: 130}, false},
		{expandedRecordingSize, true},
	} {
		probe := &recorderShownAtNotice{recordingProbe: newRecordingProbe(), secondWindow: tc.secondWindow}
		baseline, err := windowlease.CaptureHiddenBaseline(pid, func() error { return nil }, probe)
		testutil.NoError(t, err)
		testutil.NoError(t, baseline.PrepareObservation())
		window := testWeTypeWindow(52575, pid, tc.size.Width, tc.size.Height, true, nil)
		window.OnScreen = false
		probe.setWindow(window)
		probe.sendApplicationEvent(windowlease.ApplicationEventWindowCreated, window.Element)
		before := probe.scans
		lease, outcome, err := (&RecordingBarVisibilityBaseline{inner: baseline}).Suppress(context.Background())
		if tc.secondWindow {
			if !errors.Is(err, windowlease.ErrAmbiguous) || lease != nil || outcome != windowlease.OutcomeAmbiguous || probe.writeCount() != 0 || probe.visibilityWriteCount() != 0 {
				t.Fatalf("second visible window: lease=%T outcome=%v err=%v writes=%d", lease, outcome, err, probe.writeCount())
			}
			continue
		}
		if err != nil || lease == nil || outcome != windowlease.OutcomeSuppressed || probe.writeCount() != 1 || probe.visibilityWriteCount() != 0 || probe.scans-before != 0 {
			t.Errorf("size=%v lease=%T outcome=%v err=%v scans=%d writes=%d hidden=%d", tc.size, lease, outcome, err, probe.scans-before, probe.writeCount(), probe.visibilityWriteCount())
		}
		if lease != nil {
			testutil.NoError(t, lease.Restore(context.Background()))
		}
	}
}

func TestWeTypeCompletionAnimationKeepsBoundLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := newRecordingProbe()
		baseline := captureWeTypePromptBaseline(t, probe)
		window := testWeTypeWindow(28386, 4162, 350, 180, true, nil)
		window.Position = windowlease.Point{X: 785, Y: 930}
		window.Frame.Origin = window.Position
		probe.setWindow(window)
		lease, _, err := baseline.Suppress(context.Background())
		if err != nil || lease == nil {
			t.Fatalf("Suppress = %v, %v", lease, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- lease.Maintain(ctx, make(chan struct{})) }()
		synctest.Wait()
		parked := probe.window(window.ID).Position
		for _, frame := range []struct{ x, y, width float64 }{
			{-963462, -963456, 347}, {-554156, -554096, 303}, {-131, 0, 243},
		} {
			window.Position = windowlease.Point{X: frame.x, Y: frame.y}
			window.Size = windowlease.Size{Width: frame.width, Height: 130}
			window.Frame = windowlease.Rect{Origin: window.Position, Size: window.Size}
			probe.setWindow(window)
			probe.sendEvent(windowlease.WindowEventMoved)
			synctest.Wait()
			if frame.y != 0 && probe.writeCount() != 1 {
				t.Fatal("wrote to an intermediate animation frame")
			}
		}
		if got := probe.window(window.ID); got.Position != parked || probe.writeCount() != 2 {
			t.Errorf("completion escaped at %v after %d writes", got.Position, probe.writeCount())
		}
		cancel()
		testutil.NoError(t, <-done)
	})
}

func TestWeTypeCompletionAtOriginPrecedesCompositor(t *testing.T) {
	original := windowlease.Point{X: 785, Y: 930}
	parked := windowlease.Point{X: -1000000, Y: -1000000}
	w := testWeTypeWindow(28543, 4162, 243, 130, true, nil)
	w.Position = windowlease.Point{X: -131, Y: 0}
	for _, tc := range []struct {
		name        string
		x, y, width float64
		want        windowlease.ReparkDecision
	}{
		{"centered status", 839, 980, 243, windowlease.ReparkNow},
		{"last animation frame", -1353, -1221, 244, windowlease.ReparkNow},
		{"unrelated anchor", 840, 980, 243, windowlease.ReparkWait},
		{"different path", -1530, -1221, 244, windowlease.ReparkWait},
		{"unknown width", 839, 980, 242, windowlease.ReparkWait},
	} {
		w.Frame = windowlease.Rect{Origin: windowlease.Point{X: tc.x, Y: tc.y}, Size: windowlease.Size{Width: tc.width, Height: 130}}
		for _, active := range []bool{true, false} {
			if got := weTypeLayoutDecision(w, original, parked, expandedRecordingSize, active); got != tc.want {
				t.Errorf("%s active=%t decision=%v, want %v", tc.name, active, got, tc.want)
			}
		}
	}
}

func TestWeTypeQueuedResizeReparksOnlyBoundCompletionAheadOfCompositor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		event      windowlease.WindowEvent
		replace    bool
		wantWrites int
	}{
		{"queued resize", windowlease.WindowEventResized, false, 2},
		{"queued move", windowlease.WindowEventMoved, false, 2},
		{"no notification", 0, false, 1},
		{"replaced AX element", windowlease.WindowEventResized, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				probe := newRecordingProbe()
				baseline := captureWeTypePromptBaseline(t, probe)
				window := testWeTypeWindow(52574, 4162, 350, 180, true, nil)
				probe.setWindow(window)
				lease, _, err := baseline.Suppress(context.Background())
				if err != nil || lease == nil {
					t.Fatalf("initial park: lease=%T err=%v", lease, err)
				}
				// AX has already announced the final layout when the session
				// worker starts. CG still has the parked frame.
				w := probe.window(window.ID)
				w.OnScreen = false
				w.Position, w.Size = windowlease.Point{X: -131}, completionRecordingSize
				if tc.replace {
					w.Element++
				}
				probe.setWindow(w)
				if tc.event != 0 {
					probe.sendEvent(tc.event)
				}
				end := make(chan struct{})
				close(end)
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- lease.Maintain(ctx, end) }()
				synctest.Wait()
				cancel()
				testutil.NoError(t, <-done)
				if got := probe.writeCount(); got != tc.wantWrites {
					t.Fatalf("position writes = %d, want %d", got, tc.wantWrites)
				}
			})
		})
	}
}

func TestWeTypeEmptyBaselineDoesNotHideRecorderOwnedByAnotherSession(t *testing.T) {
	const pid = 4162
	probe := newRecordingProbe()
	first := captureWeTypePromptBaseline(t, probe)
	second, err := windowlease.CaptureHiddenBaseline(pid, func() error { return nil }, probe)
	testutil.NoError(t, err)
	window := testWeTypeWindow(52574, pid, 200, 130, true, nil)
	probe.setWindow(window)
	owner, _, err := first.Suppress(context.Background())
	if err != nil || owner == nil {
		t.Fatalf("first session: lease=%T err=%v", owner, err)
	}
	// A previous session can claim and re-anchor the recorder after
	// the next press has already captured an empty baseline.
	probe.setWindow(window)
	lease, outcome, err := (&RecordingBarVisibilityBaseline{inner: second}).Suppress(context.Background())
	if lease != nil {
		_ = lease.Restore(context.Background())
	}
	if lease != nil || outcome != windowlease.OutcomeUnchanged || probe.visibilityWriteCount() != 0 || probe.writeCount() != 1 {
		t.Errorf("second session: lease=%T outcome=%v err=%v position=%d hidden=%d", lease, outcome, err, probe.writeCount(), probe.visibilityWriteCount())
	}
	if err := owner.Restore(context.Background()); !errors.Is(err, windowlease.ErrMovedByUser) {
		t.Fatalf("restore after reanchor = %v", err)
	}
}

func TestWeTypeAppVisibilityRejectsUnrecognizedPanelGeometry(t *testing.T) {
	original := testWeTypeWindow(52574, 4162, 200, 130, true, nil)
	for _, size := range []windowlease.Size{{Width: 720, Height: 360}, {Width: 245, Height: 130}} {
		w := testWeTypeWindow(original.ID, original.OwnerPID, size.Width, size.Height, true, nil)
		w.Position = windowlease.Point{X: 960 - size.Width/2, Y: 1110 - size.Height}
		w.Frame.Origin = w.Position
		if sameRecordingPanelLayout(original.Frame, w) {
			t.Errorf("unrecognized panel %+v could hide the whole application", size)
		}
	}
}
