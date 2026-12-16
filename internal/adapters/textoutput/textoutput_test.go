package textoutput

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

func TestDeliveryRejectionCodesExcludeRawAXData(t *testing.T) {
	err := rejectDelivery(ErrNotEditable, "capture", "container", "missing_selection")
	if stage, role, reason := DeliveryRejectionCodes(err); stage != "capture" ||
		role != "container" || reason != "missing_selection" || !errors.Is(err, ErrNotEditable) {
		t.Fatalf("unexpected codes: %q %q %q, %v", stage, role, reason, err)
	}
	raw := rejectDelivery(errors.New("private field"), "private app", "raw element", "raw attributes")
	if stage, role, reason := DeliveryRejectionCodes(raw); stage != "unknown" || role != "unknown" || reason != "unknown" {
		t.Fatalf("rejection codes exposed unrecognized data: %q %q %q", stage, role, reason)
	}
}

func TestDirectFinalCaptureAcceptsTextOperationMarkerWithoutNumericRange(t *testing.T) {
	n := &snapshotNative{fakeNative{current: snapshot{processID: 12, element: 3, marker: 7, directFinal: true}}}
	target, err := captureRequestWithContext(context.Background(), n, captureRequest{pid: 12, directFinal: true})
	testutil.NoError(t, err)
	testutil.NoError(t, target.Close())
	old, err := captureRequestWithContext(context.Background(), n, captureRequest{pid: 12, ownedText: true})
	if old != nil || !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("owned relay target unexpectedly accepted missing range: %v, %v", old, err)
	}
}

type snapshotNative struct{ fakeNative }

func (n *snapshotNative) capture(context.Context, captureRequest) (snapshot, error) {
	return n.current, nil
}

type fakeNative struct {
	current         snapshot
	secure          bool
	noneditable     bool
	captureRequests []captureRequest
	insertErr       error
	insertCalls     []string
	closeCalls      int
	fieldEmpty      bool
	fieldEmptyKnown bool
}

func (n *fakeNative) capture(ctx context.Context, request captureRequest) (snapshot, error) {
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	n.captureRequests = append(n.captureRequests, request)
	if n.secure {
		return snapshot{}, ErrSecureInput
	}
	if n.noneditable {
		return snapshot{}, ErrNotEditable
	}
	n.current = snapshot{
		processID: 101, element: 202, selection: 303, axTimeout: request.axTimeout,
		fieldEmpty: n.fieldEmpty, fieldEmptyKnown: request.captureEmptyField && n.fieldEmptyKnown,
		requireEmptyField: request.captureEmptyField,
	}
	return n.current, nil
}

func (n *fakeNative) checkFocus(expected snapshot) error {
	if n.current != expected {
		return ErrTargetChanged
	}
	return nil
}
func (n *fakeNative) sameField(a, b snapshot) bool {
	return a.processID == b.processID && a.element == b.element
}
func (n *fakeNative) sameSelection(a, b snapshot) bool {
	return a.processID == b.processID && a.element == b.element && a.selection == b.selection
}
func (n *fakeNative) verifiedStillEmpty(expected snapshot) bool {
	return expected.requireEmptyField && expected.fieldEmptyKnown && expected.fieldEmpty && n.fieldEmptyKnown && n.fieldEmpty
}
func (n *fakeNative) insert(expected snapshot, text string) error {
	if n.current != expected {
		return ErrTargetChanged
	}
	n.insertCalls = append(n.insertCalls, text)
	return n.insertErr
}

func (n *fakeNative) close(snapshot) error {
	n.closeCalls++
	return nil
}

func TestCaptureFreezesAndSubmitsOnce(t *testing.T) {
	n := &fakeNative{}
	target, err := captureWith(n)
	testutil.NoError(t, err)

	testutil.NoError(t, target.Insert("hello 世界"))
	if len(n.insertCalls) != 1 || n.insertCalls[0] != "hello 世界" {
		t.Fatalf("insert calls = %#v", n.insertCalls)
	}
	if err := target.Insert("again"); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatalf("second Insert error = %v, want ErrAlreadySubmitted", err)
	}
	if len(n.insertCalls) != 1 {
		t.Fatalf("second Insert reached native interface: %#v", n.insertCalls)
	}
}

func TestCaptureRequestBindsPIDAndPassesPrepareIntent(t *testing.T) {
	n := &fakeNative{}
	target, err := captureRequestWithContext(context.Background(), n, captureRequest{pid: 101, prepareEditor: true})
	if err != nil || target == nil {
		t.Fatalf("prepare request = (%v, %v), want captured target", target, err)
	}
	if n.captureRequests[0] != (captureRequest{pid: 101, prepareEditor: true}) {
		t.Fatalf("native capture request = %+v, want bound prepare request", n.captureRequests[0])
	}
	_ = target.Close()

	n = &fakeNative{}
	if target, err := captureRequestWithContext(context.Background(), n, captureRequest{pid: 202}); target != nil || !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("wrong-PID request = (%v, %v), want (nil, ErrTargetChanged)", target, err)
	}
	if n.closeCalls != 1 {
		t.Fatalf("mismatched captured target close calls = %d, want 1", n.closeCalls)
	}
}

func TestFocusedCaptureBindsPIDElementAndSelectionSynchronously(t *testing.T) {
	n := &fakeNative{}
	target, err := captureFocusedDictationTargetWith(n, 101, 250*time.Millisecond)
	if err != nil || target == nil {
		t.Fatalf("focused capture = (%v, %v), want frozen target", target, err)
	}
	if len(n.captureRequests) != 1 || n.captureRequests[0] != (captureRequest{pid: 101, axTimeout: 250 * time.Millisecond}) {
		t.Fatalf("focused request = %#v, want bounded, non-preparing PID 101 capture", n.captureRequests)
	}
	if target.CapturedProcessID() != 101 {
		t.Fatalf("focused PID = %d, want 101", target.CapturedProcessID())
	}
	n.current.element++ // Same app, different field after the release snapshot.
	if err := target.Insert("must stay out of the later field"); !errors.Is(err, ErrNoInsertionTarget) {
		t.Fatalf("Insert after same-process focus change = %v, want ErrNoInsertionTarget", err)
	}
	if len(n.insertCalls) != 0 {
		t.Fatalf("same-process field change reached native Insert: %#v", n.insertCalls)
	}
	_ = target.Close()
}

func TestFocusedCaptureDoesNotWaitBehindPressWarmupProbe(t *testing.T) {
	if !editorProbe.TryLock() {
		t.Fatal("test could not reserve the press warmup probe")
	}
	defer editorProbe.Unlock()
	target, err := captureFocusedDictationTargetWith(&fakeNative{}, 101, 250*time.Millisecond)
	if err != nil || target == nil {
		t.Fatalf("focused capture during press warmup = (%v, %v), want independent capture", target, err)
	}
	_ = target.Close()
}

type requestRecordingNative struct {
	fakeNative
	requests chan captureRequest
}

func (n *requestRecordingNative) capture(ctx context.Context, request captureRequest) (snapshot, error) {
	captured, err := n.fakeNative.capture(ctx, request)
	if err == nil {
		n.requests <- request
	}
	return captured, err
}

func TestDictationAndObservationCaptureIntentsStaySeparate(t *testing.T) {
	for _, test := range []struct {
		name          string
		prepareEditor bool
	}{
		{name: "Apple and Hex BeginDictation", prepareEditor: true},
		{name: "Doubao ObserveDictationSelection"},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := &requestRecordingNative{requests: make(chan captureRequest, 1)}
			var captureOwner interface{ Close() error }
			if test.prepareEditor {
				captureOwner = beginDictationForProcess(n, 101, true)
			} else {
				captureOwner = observeDictationSelectionForProcess(n, 101)
			}
			select {
			case request := <-n.requests:
				if request != (captureRequest{pid: 101, prepareEditor: test.prepareEditor}) {
					t.Fatalf("native request = %+v, want PID 101 prepareEditor=%t", request, test.prepareEditor)
				}
			case <-time.After(time.Second):
				t.Fatal("dictation capture worker did not reach native adapter")
			}
			_ = captureOwner.Close()
			waitForEditorProbeRelease(t)
		})
	}
}

func TestGenericCaptureUsesReadOnlyRequest(t *testing.T) {
	n := &fakeNative{}
	target, err := captureWith(n)
	if err != nil || target == nil {
		t.Fatalf("generic Capture = (%v, %v), want captured target", target, err)
	}
	if len(n.captureRequests) != 1 || n.captureRequests[0] != (captureRequest{}) {
		t.Fatalf("generic Capture request = %#v, want read-only zero request", n.captureRequests)
	}
	_ = target.Close()
}

type cancelCaptureFakeNative struct {
	fakeNative
	started    chan struct{}
	canceled   chan struct{}
	startOnce  sync.Once
	cancelOnce sync.Once
}

func (n *cancelCaptureFakeNative) capture(ctx context.Context, request captureRequest) (snapshot, error) {
	n.startOnce.Do(func() { close(n.started) })
	<-ctx.Done()
	n.cancelOnce.Do(func() { close(n.canceled) })
	return snapshot{}, ctx.Err()
}

func TestDictationCloseCancelsPendingBoundedCapture(t *testing.T) {
	n := &cancelCaptureFakeNative{started: make(chan struct{}), canceled: make(chan struct{})}
	d := beginDictationForProcess(n, 101, true)
	select {
	case <-n.started:
	case <-time.After(time.Second):
		t.Fatal("capture worker did not start")
	}
	testutil.NoError(t, d.Close())
	select {
	case <-n.canceled:
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel the pending capture worker")
	}
	if err := d.Insert("must not be written after cancellation"); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatalf("Insert after Close = %v, want ErrAlreadySubmitted", err)
	}
	waitForEditorProbeRelease(t)
	if len(n.insertCalls) != 0 {
		t.Fatalf("canceled capture reached native Insert: %#v", n.insertCalls)
	}
}

func waitForEditorProbeRelease(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !editorProbe.TryLock() {
		if time.Now().After(deadline) {
			t.Fatal("capture worker did not release its probe lease")
		}
		time.Sleep(time.Millisecond)
	}
	editorProbe.Unlock()
}

func TestInsertRejectsChangedTargetAndConsumesAttempt(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*snapshot)
	}{
		{name: "process", change: func(s *snapshot) { s.processID++ }},
		{name: "focused element", change: func(s *snapshot) { s.element++ }},
		{name: "selection", change: func(s *snapshot) { s.selection++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := &fakeNative{}
			target, err := captureWith(n)
			testutil.NoError(t, err)
			test.change(&n.current)

			if err := target.Insert("must stay out of the new focus"); !errors.Is(err, ErrTargetChanged) {
				t.Fatalf("Insert error = %v, want ErrTargetChanged", err)
			}
			if len(n.insertCalls) != 0 {
				t.Fatalf("changed target reached output call: %#v", n.insertCalls)
			}
			if err := target.Insert("retry"); !errors.Is(err, ErrAlreadySubmitted) {
				t.Fatalf("retry error = %v, want ErrAlreadySubmitted", err)
			}
		})
	}
}

func TestCaptureRejectsSecureAndNoneditableTargets(t *testing.T) {
	for _, test := range []struct {
		name        string
		secure      bool
		noneditable bool
		err         error
	}{
		{name: "secure", secure: true, err: ErrSecureInput},
		{name: "noneditable", noneditable: true, err: ErrNotEditable},
	} {
		t.Run(test.name, func(t *testing.T) {
			n := &fakeNative{secure: test.secure, noneditable: test.noneditable}
			if target, err := captureWith(n); target != nil || !errors.Is(err, test.err) {
				t.Fatalf("Capture = (%v, %v), want (nil, %v)", target, err, test.err)
			}
		})
	}
}

func TestCloseReleasesOnceAndPreventsInsert(t *testing.T) {
	n := &fakeNative{}
	target, err := captureWith(n)
	testutil.NoError(t, err)
	testutil.NoError(t, target.Close())
	testutil.NoError(t, target.Close())
	if n.closeCalls != 1 {
		t.Fatalf("close calls = %d, want 1", n.closeCalls)
	}
	if err := target.Insert("closed"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Insert after Close error = %v, want ErrClosed", err)
	}
	if len(n.insertCalls) != 0 {
		t.Fatalf("closed target reached output call: %#v", n.insertCalls)
	}
}

func TestEmptyRecognitionDoesNotSubmit(t *testing.T) {
	n := &fakeNative{}
	target, err := captureWith(n)
	testutil.NoError(t, err)
	testutil.NoError(t, target.Insert(""))
	if len(n.insertCalls) != 0 {
		t.Fatalf("empty recognition reached output call: %#v", n.insertCalls)
	}
	testutil.NoError(t, target.Insert("final"))
	if len(n.insertCalls) != 1 {
		t.Fatalf("non-empty final output calls = %#v", n.insertCalls)
	}
}

func TestInsertValidatesTextAndNativeFailureIsOneShot(t *testing.T) {
	n := &fakeNative{}
	target, err := captureWith(n)
	testutil.NoError(t, err)
	if err := target.Insert("bad\x00text"); !errors.Is(err, ErrNUL) {
		t.Fatalf("NUL Insert error = %v, want ErrNUL", err)
	}
	if err := target.Insert(string([]byte{0xff})); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("invalid UTF-8 Insert error = %v, want ErrInvalidUTF8", err)
	}
	if err := target.Insert(strings.Repeat("x", MaxTextBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized Insert error = %v, want ErrTooLarge", err)
	}
	if len(n.insertCalls) != 0 {
		t.Fatalf("invalid text reached output call: %#v", n.insertCalls)
	}

	n.insertErr = errors.New("AX request failed")
	if err := target.Insert("one attempt"); err == nil {
		t.Fatal("Insert error = nil, want native request failure")
	}
	if err := target.Insert("must not retry"); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatalf("second Insert error = %v, want ErrAlreadySubmitted", err)
	}
	if len(n.insertCalls) != 1 {
		t.Fatalf("native call count = %d, want 1", len(n.insertCalls))
	}
}

type retryReleaseNative struct {
	fakeNative
	failures int
}

func (n *retryReleaseNative) close(state snapshot) error {
	n.closeCalls++
	if state.element == 0 {
		return ErrInvalidTarget
	}
	if n.closeCalls <= n.failures {
		return ErrPermissionDenied
	}
	return nil
}

func TestCloseFailureRetainsOnlyReleaseRights(t *testing.T) {
	for failures := range 5 {
		n := &retryReleaseNative{failures: failures}
		target, err := captureWith(n)
		testutil.NoError(t, err)
		d := &DictationTarget{target: target}
		for attempt := range failures + 3 {
			if err := d.Close(); errors.Is(err, ErrPermissionDenied) != (attempt < failures) {
				t.Fatalf("failures=%d attempt=%d err=%v", failures, attempt, err)
			}
			if !errors.Is(target.Insert("late"), ErrClosed) || !errors.Is(target.CheckFocus(), ErrClosed) ||
				!errors.Is(d.Insert("late"), ErrAlreadySubmitted) {
				t.Fatal("failed close reopened delivery")
			}
		}
		if n.closeCalls != failures+1 || d.target != nil || target.snapshot.element != 0 {
			t.Fatalf("failures=%d attempts=%d", failures, n.closeCalls)
		}
	}
}
