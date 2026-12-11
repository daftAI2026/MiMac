package textoutput

import (
	"errors"
	"testing"
	"time"
)

type fieldIdentityFakeNative struct {
	fakeNative
	identity DictationFieldIdentity
}

func (n *fieldIdentityFakeNative) classifyField(snapshot) DictationFieldIdentity {
	return n.identity
}

func TestDictationTargetExposesCapturedPIDAndFieldIdentityWithoutMutation(t *testing.T) {
	for _, identity := range []DictationFieldIdentity{DictationFieldUnknown, DictationFieldSame, DictationFieldSwitched} {
		t.Run(map[DictationFieldIdentity]string{
			DictationFieldUnknown:  "unknown",
			DictationFieldSame:     "same",
			DictationFieldSwitched: "switched",
		}[identity], func(t *testing.T) {
			n := &fieldIdentityFakeNative{identity: identity}
			d := &DictationTarget{
				capturePID: 731,
				target:     &Target{native: n, snapshot: snapshot{processID: 731, element: 902}},
			}
			if got := d.CapturedProcessID(); got != 731 {
				t.Fatalf("captured PID = %d, want key-down PID 731", got)
			}
			if got := d.ClassifyCurrentField(); got != identity {
				t.Fatalf("identity = %d, want %d", got, identity)
			}
			if len(n.insertCalls) != 0 || n.closeCalls != 0 {
				t.Fatalf("classification wrote/closed editor: inserts=%d closes=%d", len(n.insertCalls), n.closeCalls)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			if got := d.ClassifyCurrentField(); got != DictationFieldUnknown {
				t.Fatalf("identity after Close = %d, want unknown", got)
			}
		})
	}
}

func TestDictationDoesNotWaitForOrRetargetAnEditor(t *testing.T) {
	for _, test := range []struct {
		name       string
		keyDownPID int32
		late       bool
		cancelled  bool
	}{
		{name: "editor did not answer before finish", keyDownPID: 101, late: true},
		{name: "user switched applications", keyDownPID: 202},
		{name: "late response to cancelled dictation", keyDownPID: 101, cancelled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := &DictationTarget{}
			n := &fakeNative{}
			target, err := captureWith(n)
			if err != nil {
				t.Fatal(err)
			}
			if test.cancelled {
				_ = d.Close()
			}
			if !test.late {
				d.attach(test.keyDownPID, target)
			}
			want := ErrNoInsertionTarget
			if test.cancelled {
				want = ErrAlreadySubmitted
			}
			if err := d.Insert("合成短句"); !errors.Is(err, want) {
				t.Fatal(err)
			}
			if test.late {
				d.attach(test.keyDownPID, target)
			}
			_ = d.Close()
			if n.closeCalls != 1 || len(n.insertCalls) != 0 {
				t.Fatal("late or unrelated editor retained or written")
			}
		})
	}
}

func TestDictationWritesOnceWhenOriginalEditorIsReady(t *testing.T) {
	d := &DictationTarget{}
	n := &fakeNative{}
	target, err := captureWith(n)
	if err != nil {
		t.Fatal(err)
	}
	d.attach(101, target)
	if err := d.Insert("合成短句"); err != nil {
		t.Fatal(err)
	}
	if err := d.Insert("合成短句"); !errors.Is(err, ErrAlreadySubmitted) {
		t.Fatal(err)
	}
	_ = d.Close()
	if n.closeCalls != 1 || len(n.insertCalls) != 1 {
		t.Fatal("expected one write and one release")
	}
}

func TestDictationKeepsFinalWhenOriginalSelectionMoves(t *testing.T) {
	d := &DictationTarget{}
	n := &fakeNative{}
	target, err := captureWith(n)
	if err != nil {
		t.Fatal(err)
	}
	d.attach(101, target)
	n.current.selection++
	if err := d.Insert("合成短句"); !errors.Is(err, ErrNoInsertionTarget) {
		t.Fatal(err)
	}
	if len(n.insertCalls) != 0 {
		t.Fatal("wrote to the changed selection")
	}
	_ = d.Close()
}

func TestFocusChangeAfterReplacementDoesNotOfferDuplicateText(t *testing.T) {
	d := &DictationTarget{}
	n := &fakeNative{insertErr: errors.Join(errReplacementAccepted, ErrTargetChanged)}
	target, err := captureWith(n)
	if err != nil {
		t.Fatal(err)
	}
	d.attach(101, target)
	defer d.Close()
	if err := d.Insert("合成短句"); err != nil || len(n.insertCalls) != 1 {
		t.Fatalf("accepted replacement: writes=%d err=%v", len(n.insertCalls), err)
	}
}

func TestInterruptedCompositionKeepsEditorAndRechecksSelection(t *testing.T) {
	n := &fakeNative{}
	initial, err := captureWith(n)
	if err != nil {
		t.Fatal(err)
	}
	d := &DictationTarget{target: initial}
	defer d.Close()
	current, err := d.CaptureCurrentSelection()
	if err != nil {
		t.Fatal(err)
	}
	if len(n.captureRequests) != 2 || n.captureRequests[1] != (captureRequest{}) {
		t.Fatalf("CaptureCurrentSelection request = %#v, want read-only zero request", n.captureRequests)
	}
	defer current.Close()
	if err := current.CheckFocus(); err != nil {
		t.Fatal(err)
	}
	n.current.selection++
	if err := current.CheckFocus(); !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("selection changed: %v", err)
	}
	if len(n.insertCalls) != 0 {
		t.Fatal("read-only focus validation inserted text")
	}
}

func TestInsertInDifferentCapturedFieldUsesSavedElementNotAThirdFocusRead(t *testing.T) {
	for _, test := range []struct {
		name          string
		candidatePID  int32
		candidateElem uintptr
		moveAfter     bool
		moveAwayBack  bool
		wantInsert    bool
	}{
		{name: "same original field", candidatePID: 731, candidateElem: 202},
		{name: "different element in same app", candidatePID: 731, candidateElem: 203, wantInsert: true},
		{name: "different app", candidatePID: 732, candidateElem: 203, wantInsert: true},
		{name: "same field after focus moved away and back", candidatePID: 731, candidateElem: 202, moveAwayBack: true},
		{name: "focus moves after final capture", candidatePID: 731, candidateElem: 203, moveAfter: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			originNative := &fakeNative{}
			originTarget, err := captureWith(originNative)
			if err != nil {
				t.Fatal(err)
			}
			originTarget.snapshot.processID = 731
			originNative.current = originTarget.snapshot
			defer originTarget.Close()
			origin := &DictationTarget{capturePID: 731, target: originTarget}

			candidateNative := &fakeNative{}
			candidateTarget, err := captureWith(candidateNative)
			if err != nil {
				t.Fatal(err)
			}
			defer candidateTarget.Close()
			candidateTarget.snapshot.processID = test.candidatePID
			candidateTarget.snapshot.element = test.candidateElem
			candidateNative.current = candidateTarget.snapshot
			candidate := &DictationTarget{capturePID: test.candidatePID, target: candidateTarget}

			if test.moveAwayBack {
				candidateNative.current.element = 999 // A third focus was seen between capture and delivery.
				candidateNative.current.element = test.candidateElem
			}
			if test.moveAfter {
				candidateNative.current.element++
			}
			err = InsertInDifferentCapturedField(origin, candidate, "整句恢复")
			if test.wantInsert && !test.moveAfter {
				if err != nil {
					t.Fatalf("InsertInDifferentCapturedField = %v, want one write", err)
				}
				if len(candidateNative.insertCalls) != 1 || candidateNative.insertCalls[0] != "整句恢复" {
					t.Fatalf("writes = %#v, want one full sentence", candidateNative.insertCalls)
				}
			} else {
				if !errors.Is(err, ErrNoInsertionTarget) {
					t.Fatalf("InsertInDifferentCapturedField = %v, want menu fallback", err)
				}
				if len(candidateNative.insertCalls) != 0 {
					t.Fatalf("unsafe target reached native Insert: %#v", candidateNative.insertCalls)
				}
			}
		})
	}
}

func TestInsertInSameFieldRequiresVerifiedEmptyValueAndOriginalSelection(t *testing.T) {
	newTarget := func(t *testing.T, n *fakeNative) *DictationTarget {
		t.Helper()
		target, err := captureFocusedDictationTargetWithEmptyFieldEvidence(n, 101, 250*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}

	t.Run("verified same empty editor inserts once", func(t *testing.T) {
		originNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		candidateNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		origin, candidate := newTarget(t, originNative), newTarget(t, candidateNative)
		defer origin.Close()
		defer candidate.Close()
		if err := InsertInSameVerifiedEmptyField(origin, candidate, "整句恢复"); err != nil {
			t.Fatal(err)
		}
		if len(candidateNative.insertCalls) != 1 || candidateNative.insertCalls[0] != "整句恢复" {
			t.Fatalf("same-field insert calls = %#v", candidateNative.insertCalls)
		}
	})

	t.Run("field changes after snapshot never sends the text", func(t *testing.T) {
		originNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		candidateNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		origin, candidate := newTarget(t, originNative), newTarget(t, candidateNative)
		defer origin.Close()
		defer candidate.Close()
		candidateNative.current.fieldEmpty = false // A final transcript arrived after the empty snapshot.
		if err := InsertInSameVerifiedEmptyField(origin, candidate, "整句恢复"); !errors.Is(err, ErrNoInsertionTarget) {
			t.Fatalf("late text write = %v, want ErrNoInsertionTarget", err)
		}
		if len(candidateNative.insertCalls) != 0 {
			t.Fatalf("late text reached native target: %#v", candidateNative.insertCalls)
		}
	})

	for _, test := range []struct {
		name               string
		originKnown        bool
		originEmpty        bool
		candidateKnown     bool
		candidateEmpty     bool
		candidateElement   uintptr
		candidateSelection uintptr
	}{
		{name: "unverified origin count", candidateKnown: true, candidateEmpty: true},
		{name: "origin was not empty", originKnown: true, candidateKnown: true, candidateEmpty: true},
		{name: "sentence already appeared", originKnown: true, originEmpty: true, candidateKnown: true, candidateEmpty: false},
		{name: "current count unavailable", originKnown: true, originEmpty: true},
		{name: "different editor", originKnown: true, originEmpty: true, candidateKnown: true, candidateEmpty: true, candidateElement: 303},
		{name: "selection moved", originKnown: true, originEmpty: true, candidateKnown: true, candidateEmpty: true, candidateSelection: 304},
	} {
		t.Run(test.name, func(t *testing.T) {
			originNative := &fakeNative{fieldEmpty: test.originEmpty, fieldEmptyKnown: test.originKnown}
			candidateNative := &fakeNative{fieldEmpty: test.candidateEmpty, fieldEmptyKnown: test.candidateKnown}
			origin, candidate := newTarget(t, originNative), newTarget(t, candidateNative)
			defer origin.Close()
			defer candidate.Close()
			if test.candidateElement != 0 {
				candidate.target.snapshot.element = test.candidateElement
				candidateNative.current.element = test.candidateElement
			}
			if test.candidateSelection != 0 {
				candidate.target.snapshot.selection = test.candidateSelection
				candidateNative.current.selection = test.candidateSelection
			}
			if err := InsertInSameVerifiedEmptyField(origin, candidate, "整句恢复"); !errors.Is(err, ErrNoInsertionTarget) {
				t.Fatalf("unsafe same-field insert = %v, want ErrNoInsertionTarget", err)
			}
			if len(candidateNative.insertCalls) != 0 {
				t.Fatalf("unsafe same-field insert reached native target: %#v", candidateNative.insertCalls)
			}
		})
	}
}

func TestInsertInDifferentEmptyFieldRequiresOriginStillEmpty(t *testing.T) {
	newTarget := func(t *testing.T, n *fakeNative, pid int32, element uintptr) *DictationTarget {
		t.Helper()
		target, err := captureFocusedDictationTargetWithEmptyFieldEvidence(n, 101, 250*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		target.target.snapshot.processID = pid
		target.target.snapshot.element = element
		n.current = target.target.snapshot
		return target
	}

	t.Run("different still-empty editor inserts once", func(t *testing.T) {
		originNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		candidateNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		origin := newTarget(t, originNative, 731, 902)
		candidate := newTarget(t, candidateNative, 731, 903)
		defer origin.Close()
		defer candidate.Close()
		if err := InsertInDifferentVerifiedEmptyField(origin, candidate, "整句恢复"); err != nil {
			t.Fatal(err)
		}
		if len(candidateNative.insertCalls) != 1 || candidateNative.insertCalls[0] != "整句恢复" {
			t.Fatalf("different-field insert calls = %#v", candidateNative.insertCalls)
		}
	})

	t.Run("different app still-empty editor inserts once", func(t *testing.T) {
		originNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		candidateNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		origin := newTarget(t, originNative, 731, 902)
		candidate := newTarget(t, candidateNative, 732, 903)
		defer origin.Close()
		defer candidate.Close()
		if err := InsertInDifferentVerifiedEmptyField(origin, candidate, "整句恢复"); err != nil {
			t.Fatal(err)
		}
		if len(candidateNative.insertCalls) != 1 || candidateNative.insertCalls[0] != "整句恢复" {
			t.Fatalf("different-app insert calls = %#v", candidateNative.insertCalls)
		}
	})

	for _, test := range []struct {
		name             string
		originInitially  bool
		originKnown      bool
		candidateEmpty   bool
		candidateKnown   bool
		candidatePID     int32
		candidateElement uintptr
		changeOrigin     bool
		changeCandidate  bool
		unknownOriginNow bool
	}{
		{name: "original frame received text", originInitially: true, originKnown: true, candidateEmpty: true, candidateKnown: true, candidateElement: 903, changeOrigin: true},
		{name: "both original and new editor have text", originInitially: true, originKnown: true, candidateEmpty: true, candidateKnown: true, candidateElement: 903, changeOrigin: true, changeCandidate: true},
		{name: "original count unavailable after focus moved", originInitially: true, originKnown: true, candidateEmpty: true, candidateKnown: true, candidateElement: 903, unknownOriginNow: true},
		{name: "new editor already has text", originInitially: true, originKnown: true, candidateKnown: true, candidateElement: 903},
		{name: "new editor count unavailable", originInitially: true, originKnown: true, candidateEmpty: true, candidateElement: 903},
		{name: "candidate receives text before write", originInitially: true, originKnown: true, candidateEmpty: true, candidateKnown: true, candidateElement: 903, changeCandidate: true},
		{name: "same editor uses same-field path", originInitially: true, originKnown: true, candidateEmpty: true, candidateKnown: true, candidateElement: 902},
	} {
		t.Run(test.name, func(t *testing.T) {
			originNative := &fakeNative{fieldEmpty: test.originInitially, fieldEmptyKnown: test.originKnown}
			candidateNative := &fakeNative{fieldEmpty: test.candidateEmpty, fieldEmptyKnown: test.candidateKnown}
			origin := newTarget(t, originNative, 731, 902)
			candidateElement := test.candidateElement
			if candidateElement == 0 {
				candidateElement = 903
			}
			candidatePID := test.candidatePID
			if candidatePID == 0 {
				candidatePID = 731
			}
			candidate := newTarget(t, candidateNative, candidatePID, candidateElement)
			defer origin.Close()
			defer candidate.Close()

			if test.changeOrigin {
				originNative.fieldEmpty = false
				originNative.current.fieldEmpty = false
			}
			if test.unknownOriginNow {
				originNative.fieldEmptyKnown = false
			}
			if test.changeCandidate {
				candidateNative.fieldEmpty = false
				candidateNative.current.fieldEmpty = false
			}
			if err := InsertInDifferentVerifiedEmptyField(origin, candidate, "整句恢复"); !errors.Is(err, ErrNoInsertionTarget) {
				t.Fatalf("unsafe different-field insert = %v, want ErrNoInsertionTarget", err)
			}
			if len(candidateNative.insertCalls) != 0 {
				t.Fatalf("unsafe different-field insert reached native target: %#v", candidateNative.insertCalls)
			}
		})
	}
}

func TestLateWeTypeRecoveryDoesNotDuplicateNormalFinalCommitAfterFieldSwitch(t *testing.T) {
	newTarget := func(t *testing.T, n *fakeNative, element uintptr) *DictationTarget {
		t.Helper()
		target, err := captureFocusedDictationTargetWithEmptyFieldEvidence(n, 101, 250*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		target.target.snapshot.element = element
		n.current.element = element
		return target
	}

	t.Run("WeType commits to the original field after focus switched", func(t *testing.T) {
		originNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		candidateNative := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
		origin, candidate := newTarget(t, originNative, 902), newTarget(t, candidateNative, 903)
		defer origin.Close()
		defer candidate.Close()

		// The normal WeType final insert arrives in A while focus is already in B.
		originNative.fieldEmpty = false
		originNative.current.fieldEmpty = false
		if err := InsertInDifferentVerifiedEmptyField(origin, candidate, "正常完整提交"); !errors.Is(err, ErrNoInsertionTarget) {
			t.Fatalf("late local result = %v, want existing final commit to win", err)
		}
		if len(candidateNative.insertCalls) != 0 {
			t.Fatalf("normal WeType completion was duplicated into B: %#v", candidateNative.insertCalls)
		}
	})
}

func TestEmptyFieldObservationRequestsOnlyExplicitEvidence(t *testing.T) {
	n := &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
	observed := beginDictationForProcessWithEvidence(n, 101, false, true)
	<-observed.captureReady
	defer observed.Close()
	if !observed.HasVerifiedEmptyField() {
		t.Fatal("completed empty field capture did not expose verified empty evidence")
	}
	if len(n.captureRequests) != 1 || n.captureRequests[0] != (captureRequest{pid: 101, captureEmptyField: true}) {
		t.Fatalf("empty-field observation request = %#v", n.captureRequests)
	}

	n = &fakeNative{fieldEmpty: true, fieldEmptyKnown: true}
	ordinary := beginDictationForProcess(n, 101, false)
	<-ordinary.captureReady
	defer ordinary.Close()
	if ordinary.HasVerifiedEmptyField() || len(n.captureRequests) != 1 || n.captureRequests[0].captureEmptyField {
		t.Fatal("ordinary observation unexpectedly queried or trusted field emptiness")
	}
}
