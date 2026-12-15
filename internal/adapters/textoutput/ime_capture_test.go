package textoutput

import (
	"context"
	"errors"
	"testing"
	"time"
)

type imeLeaseNative struct {
	fakeNative
	now        time.Time
	editor     snapshot
	panelOpen  bool
	finalBinds int
	moveAtBind func(*snapshot)
}

func (n *imeLeaseNative) capture(_ context.Context, request captureRequest) (snapshot, error) {
	s := n.editor
	if request.pid != s.processID || n.panelOpen {
		return snapshot{}, ErrTargetChanged
	}
	if request.finalDelivery {
		n.finalBinds++
		if n.moveAtBind != nil {
			n.moveAtBind(&n.editor)
			s = n.editor
		}
		s.capturedAt = n.now
		s.verifyAX = true
	}
	return s, nil
}

func (n *imeLeaseNative) sameIMEFocus(a, b snapshot) bool {
	return n.sameSelection(a, b) && a.window == b.window && a.processStart == b.processStart
}

func (n *imeLeaseNative) checkFocus(s snapshot) error {
	if n.panelOpen || !n.sameIMEFocus(s, n.editor) ||
		(s.verifyAX && n.now.Sub(s.capturedAt) > 5*time.Second) {
		return ErrTargetChanged
	}
	return nil
}

func (n *imeLeaseNative) insert(s snapshot, text string) error {
	if err := n.checkFocus(s); err != nil {
		return err
	}
	n.insertCalls = append(n.insertCalls, text)
	return nil
}

func TestIMECaptureBindsFinalLeaseAfterLongPress(t *testing.T) {
	for _, tc := range []struct {
		name   string
		move   func(*snapshot)
		retire bool
	}{
		{name: "same editor"},
		{name: "process restarted", move: func(s *snapshot) { s.processStart++ }},
		{name: "field changed", move: func(s *snapshot) { s.element++ }},
		{name: "window changed", move: func(s *snapshot) { s.window++ }},
		{name: "selection changed", move: func(s *snapshot) { s.selection++ }},
		{name: "token retired during binding", retire: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &imeLeaseNative{
				now:    time.Now(),
				editor: snapshot{processID: 101, processStart: 45, element: 202, window: 203, selection: 303},
			}
			origin, err := captureIMEDictationFocus(n, 101)
			if err != nil {
				t.Fatal(err)
			}
			defer origin.Close()
			n.panelOpen = true
			n.now = n.now.Add(6 * time.Second)
			if n.finalBinds != 0 {
				t.Fatal("final delivery was bound during the press")
			}
			n.panelOpen = false
			live := true
			n.moveAtBind = func(s *snapshot) {
				if tc.move != nil {
					tc.move(s)
				}
				live = !tc.retire
			}
			_, err = origin.InsertFinal("定稿", false, func() bool { return live })
			if tc.move == nil && !tc.retire {
				if err != nil || len(n.insertCalls) != 1 || n.insertCalls[0] != "定稿" {
					t.Fatalf("fresh lease did not write once: %v, %v", err, n.insertCalls)
				}
			} else if !errors.Is(err, ErrTargetChanged) || len(n.insertCalls) != 0 {
				t.Fatalf("invalid target wrote text: %v, %v", err, n.insertCalls)
			}
			if _, err := origin.InsertFinal("again", false, nil); !errors.Is(err, ErrNoInsertionTarget) || n.finalBinds != 1 {
				t.Fatalf("writeback could bind again: binds=%d, err=%v", n.finalBinds, err)
			}
		})
	}
}

func (n *imeLeaseNative) paste(s snapshot, text string, _ bool, _ func() bool) (bool, error) {
	return true, n.insert(s, text)
}

func TestIMECaptureDeliversWithoutAXSelection(t *testing.T) {
	n := &imeLeaseNative{
		now:    time.Now(),
		editor: snapshot{processID: 101, processStart: 45, element: 202, window: 203, pasteText: true},
	}
	origin, err := captureIMEDictationFocus(n, 101)
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	handled, err := origin.InsertFinal("定稿", false, nil)
	if err != nil || !handled || len(n.insertCalls) != 1 || n.insertCalls[0] != "定稿" {
		t.Fatalf("window-only target: handled=%v, writes=%v, err=%v", handled, n.insertCalls, err)
	}
}
