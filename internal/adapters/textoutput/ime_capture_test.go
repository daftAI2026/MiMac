// [INPUT] Synthetic editor and clipboard changes.
// [OUTPUT] Original evidence and late delivery lease regressions.
// [POS] Capture handoff tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textoutput

import (
	"context"
	"errors"
	"testing"
	"time"

	"mimac.local/mimac/internal/testutil"
)

type imeLeaseNative struct {
	fakeNative
	now        time.Time
	editor     snapshot
	panelOpen  bool
	finalBinds int
	moveAtBind func(*snapshot)
}

type imeOriginalEditorFixture struct {
	trackedRelayFixture
	focused bool
}

func (e *imeOriginalEditorFixture) stillFocused() bool { return e.focused }

type imeOriginalNativeFixture struct {
	imeLeaseNative
	original *imeOriginalEditorFixture
}

func (n *imeOriginalNativeFixture) captureIMEOriginalEditor(snapshot) relayEditor { return n.original }

func TestIMECaptureObservesOnlyAnchoredOriginalEditorCommits(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*imeOriginalEditorFixture)
		want string
	}{
		{name: "same field inserted once", want: "整句"},
		{name: "another field or app is focused", edit: func(e *imeOriginalEditorFixture) { e.focused = false }},
		{name: "user typed", edit: func(e *imeOriginalEditorFixture) { e.keys++ }},
		{name: "user clicked", edit: func(e *imeOriginalEditorFixture) { e.pointers++ }},
		{name: "preedit remains marked", edit: func(e *imeOriginalEditorFixture) { e.doc.composing = true }},
		{name: "unrelated editor change", edit: func(e *imeOriginalEditorFixture) { e.doc.value += "外部修改" }},
		{name: "opaque selection", edit: func(e *imeOriginalEditorFixture) { e.doc.unreadableSelection = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			editor := &imeOriginalEditorFixture{focused: true}
			editor.doc = relayDocument{value: "前😀换后", start: 3, length: 1}
			n := &imeOriginalNativeFixture{original: editor, imeLeaseNative: imeLeaseNative{
				editor: snapshot{processID: 101, processStart: 45, element: 202, window: 203, selection: 303, imeField: true},
			}}
			focus, err := captureIMEDictationFocus(n, 101)
			if err != nil || !focus.CanObserveOriginalCommit() {
				t.Fatalf("bind original: %v", err)
			}
			defer focus.Close()
			if !focus.OriginalUnchanged() {
				t.Fatal("missing unchanged baseline")
			}
			editor.doc = relayDocument{value: "前😀整句后", start: 5}
			if tc.edit != nil {
				tc.edit(editor)
			}
			if focus.OriginalUnchanged() {
				t.Fatal("changed editor certified unchanged")
			}
			if text := focus.ObserveOriginalCommit(); text != tc.want || editor.writes != 0 {
				t.Fatalf("readback=%q, writes=%d, want=%q", text, editor.writes, tc.want)
			}
		})
	}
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
			testutil.NoError(t, err)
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
	testutil.NoError(t, err)
	defer origin.Close()
	handled, err := origin.InsertFinal("定稿", false, nil)
	if err != nil || !handled || len(n.insertCalls) != 1 || n.insertCalls[0] != "定稿" {
		t.Fatalf("window-only target: handled=%v, writes=%v, err=%v", handled, n.insertCalls, err)
	}
}

func TestIMECaptureBindsLastNativeCommitBeforePanelCloses(t *testing.T) {
	for _, tc := range []struct {
		name                string
		move                func(*snapshot)
		rejected, delivered bool
	}{
		{name: "field B before commit", delivered: true},
		{name: "field C after commit", move: func(s *snapshot) { s.element++ }},
		{name: "selection changed after commit", move: func(s *snapshot) { s.selection++ }},
		{name: "PID reused before final segment", rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &imeLeaseNative{now: time.Now(), editor: snapshot{processID: 101, processStart: 45, element: 200, window: 201, selection: 202, imeField: true}}
			f, err := captureIMEDictationFocus(n, 101)
			testutil.NoError(t, err)
			defer f.Close()
			if err = f.BindCommitFocus(); err != nil {
				t.Fatal(err)
			}
			original := n.editor
			n.editor.element++
			if tc.rejected {
				n.editor.processStart++
			}
			err = f.BindCommitFocus()
			if (err != nil) != tc.rejected || n.finalBinds != 0 {
				t.Fatalf("bound transport early or invalid commit: %v", err)
			}
			if tc.rejected {
				n.editor = original
			}
			if tc.move != nil {
				tc.move(&n.editor)
			}
			_, err = f.InsertFinal("完整的原厂句子", false, nil)
			wantWrites := 0
			if tc.delivered {
				wantWrites = 1
			}
			if (err == nil) != tc.delivered || len(n.insertCalls) != wantWrites {
				t.Fatalf("err=%v writes=%d", err, len(n.insertCalls))
			}
			if _, err = f.InsertFinal("迟到", false, nil); !errors.Is(err, ErrNoInsertionTarget) {
				t.Fatal(err)
			}
		})
	}
}

func TestIMECaptureRejectsClipboardChangeDuringRebind(t *testing.T) {
	board := &pasteBoardFixture{count: 7}
	guard := newClipboardGuard(board, func() bool { return true }, func() bool { return false }, nil, nil).Recovery()
	n := &imeLeaseNative{editor: snapshot{processID: 101, processStart: 45, element: 202, window: 203, pasteText: true}, moveAtBind: func(*snapshot) { board.count++ }}
	f, err := captureIMEDictationFocus(n, 101)
	testutil.NoError(t, err)
	defer f.Close()
	if f.OriginalUnchanged() {
		t.Fatal("opaque editor certified unchanged")
	}
	_, err = f.InsertFinalWithClipboardGuard("槽稿", false, func() bool { return true }, guard)
	if !errors.Is(err, ErrClipboardChanged) || len(n.insertCalls) != 0 || len(board.log) != 0 || board.count != 8 {
		t.Fatalf("err=%v writes=%d board=%+v", err, len(n.insertCalls), board)
	}
}

func TestIMECaptureOriginalRequiresStableReadback(t *testing.T) {
	editor := &imeOriginalEditorFixture{focused: true}
	n := &imeOriginalNativeFixture{original: editor, imeLeaseNative: imeLeaseNative{editor: snapshot{processID: 101, processStart: 45, element: 202, window: 203, imeField: true}}}
	f, err := captureIMEDictationFocus(n, 101)
	testutil.NoError(t, err)
	defer f.Close()
	if !f.OriginalUnchanged() {
		t.Fatal("missing baseline")
	}
	for _, change := range []func(){
		func() { editor.focused = false }, func() { editor.doc.unreadableValue = true }, func() { editor.doc.composing = true },
		func() { editor.doc.start++ }, func() { editor.keys++ }, func() { editor.pointers++ },
	} {
		editor.focused, editor.doc, editor.keys, editor.pointers = true, relayDocument{}, 0, 0
		change()
		if f.OriginalUnchanged() {
			t.Fatal("uncertain readback allowed recovery")
		}
	}
}
