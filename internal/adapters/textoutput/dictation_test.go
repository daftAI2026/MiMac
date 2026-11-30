package textoutput

import (
	"errors"
	"testing"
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
